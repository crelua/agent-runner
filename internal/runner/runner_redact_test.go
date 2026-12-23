package runner

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestExecuteRedactsAcrossStdoutAndStderr(t *testing.T) {
	f := newFixture(t)
	inv := f.redactInvocation(t, "redact", "split")

	result := Execute(testContext(t), inv, "1", f.dataDir)

	requireSuccess(t, result)
	if got := string(f.log(t, result)); got != "ready:[REDACTED]:done" || result.Truncated {
		t.Fatalf("ログ = %q, truncated = %v", got, result.Truncated)
	}
}

func TestExecuteFinishesRedactionOnExit(t *testing.T) {
	for _, tc := range []struct {
		mode, code string
		exit       int
	}{
		{"success", "", 0},
		{"nonzero", "nonzero_exit", 23},
		{"block", "timeout", -1},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			f := newFixture(t)
			inv := f.redactInvocation(t, "redact", tc.mode)
			if tc.code == "timeout" {
				inv.Timeout = 2 * time.Second
			}

			result := Execute(testContext(t), inv, "1", f.dataDir)

			exit := -1
			if result.ExitCode != nil {
				exit = *result.ExitCode
			}
			if !result.Started || result.ErrorCode != tc.code || exit != tc.exit || result.Cause != "" {
				t.Fatalf("起動結果 = %+v, exit = %d", result, exit)
			}
			requireRedactedTail(t, f, result)
		})
	}
}

func TestExecuteFinishesRedactionOnCancellation(t *testing.T) {
	f := newFixture(t)
	inv := f.redactInvocation(t, "redact", "block")
	ctx, cancel := context.WithCancel(testContext(t))
	t.Cleanup(cancel)
	var output *testOutput
	opener := wrapLog(t, &output, func(w io.Writer, p []byte) (int, error) {
		n, err := w.Write(p)
		if bytes.HasPrefix(p, []byte("ready:")) {
			cancel()
		}
		return n, err
	}, nil)

	result := execute(ctx, inv, "1", f.dataDir, opener)

	if !result.Started || result.ErrorCode != "canceled" || result.ExitCode != nil || result.Cause != "" || !output.closed {
		t.Fatalf("起動結果 = %+v", result)
	}
	requireRedactedTail(t, f, result)
}

func TestRunCommandFinishesRedactionOnWaitDelay(t *testing.T) {
	f := newFixture(t)
	inv := f.redactInvocation(t, "redact", "grandchild")
	ctx, cancel := context.WithCancel(testContext(t))
	t.Cleanup(cancel)
	cmd := newCommand(ctx, inv)
	cmd.ExtraFiles = []*os.File{redactionLifetimePipe(t)}
	var saved bytes.Buffer
	output := &cappedLog{dst: &saved, cancel: cancel}

	result, cause := runCommand(ctx, cmd, output, newRedactValues(cmd.Env, inv.EnvRedact))

	if !result.Started || result.ErrorCode != "log_io" || result.ExitCode == nil || *result.ExitCode != 0 ||
		!errors.Is(cause, exec.ErrWaitDelay) || output.err != nil {
		t.Fatalf("起動結果 = %+v, cause = %v, write error = %v", result, cause, output.err)
	}
	if got := saved.String(); got != "ready:synth:[REDACTED]" {
		t.Fatalf("ログ = %q", got)
	}
}

func TestExecuteRedactionWriteFailures(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		failAt     int
	}{
		{"during_copy", "block", 1},
		{"during_finish", "success", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			inv := f.redactInvocation(t, "redact", tc.mode)
			var output *testOutput
			calls := 0
			opener := wrapLog(t, &output, func(w io.Writer, p []byte) (int, error) {
				calls++
				if calls >= tc.failAt {
					return 0, errors.New("synthetic disk error: synthetic=key")
				}
				return w.Write(p)
			}, nil)

			result := execute(testContext(t), inv, "1", f.dataDir, opener)

			if !result.Started || result.ErrorCode != "log_io" || !output.closed || calls != tc.failAt {
				t.Fatalf("起動結果 = %+v, 書込み回数 = %d", result, calls)
			}
			if tc.name == "during_finish" && (result.ExitCode == nil || *result.ExitCode != 0) {
				t.Fatalf("終了コード = %v", result.ExitCode)
			}
			if result.Cause != "write job log: synthetic disk error: [REDACTED]" {
				t.Fatalf("cause = %q", result.Cause)
			}
		})
	}
}

func TestExecuteDrainsOutputAfterRedactedLogLimit(t *testing.T) {
	const limit = 1 << 20
	f := newFixture(t)
	inv := f.redactInvocation(t, "output", "4194304")

	result := Execute(testContext(t), inv, "1", f.dataDir)

	requireSuccess(t, result)
	log := f.log(t, result)
	if !result.Truncated || len(log) != limit || bytes.Count(log, []byte("x")) != limit {
		t.Fatalf("ログ長 = %d, truncated = %v", len(log), result.Truncated)
	}
}
