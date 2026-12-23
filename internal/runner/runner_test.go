package runner

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"
)

func TestExecuteLiteralInvocation(t *testing.T) {
	f := newFixture(t)
	mustMkdir(t, filepath.Join(f.baseDir, "nested"))
	text := "空白 ; $(touch unwanted) `echo bad` * {{mode}}\n"
	inv := f.prepare(t, map[string]any{
		"executable": f.exe, "baseDir": f.baseDir,
		"args":          []string{"runner-test-child", "observe", "{{mode}}", "fixed space"},
		"stdinTemplate": "input: {{text}}",
		"parameters":    map[string]any{"mode": []string{"a ; * $(echo x)"}, "text": nil},
		"envAllow":      []string{}, "timeoutSeconds": 10,
	}, map[string]string{"mode": "a ; * $(echo x)", "text": text}, "nested")

	result := Execute(testContext(t), inv, "1", f.dataDir)

	got := f.observation(t, result)
	wantArgs := []string{f.exe, "runner-test-child", "observe", "a ; * $(echo x)", "fixed space"}
	if !slices.Equal(got.Args, wantArgs) || got.Stdin != "input: "+text || got.Dir != filepath.Join(f.baseDir, "nested") {
		t.Fatalf("child observation = %+v", got)
	}
	requireEnv(t, got.Env, nil)
	if _, err := os.Stat(filepath.Join(got.Dir, "unwanted")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected shell side effect: %v", err)
	}
}

func TestExecuteNoStdinIsEOF(t *testing.T) {
	f := newFixture(t)
	inv := f.invocation(t, "observe")
	inv.Stdin = "must not be sent"

	got := f.observation(t, Execute(testContext(t), inv, "1", f.dataDir))

	if got.Stdin != "" {
		t.Fatalf("stdin = %q", got.Stdin)
	}
}

func TestExecuteEnvironmentAllowlist(t *testing.T) {
	t.Setenv("PATH", "/nonsecret/path")
	t.Setenv("HOME", "/nonsecret/home")
	t.Setenv("PWD", "/must/not/inherit")
	t.Setenv("RUNNER_TEST_EMPTY", "")
	t.Setenv("RUNNER_TEST_VISIBLE", "public")
	t.Setenv("AGENT_RUNNER_TOKEN", "dummy-token-marker")
	t.Setenv("LD_PRELOAD", "dummy-loader-marker")
	t.Setenv("DYLD_INSERT_LIBRARIES", "dummy-loader-marker")
	t.Setenv("NODE_OPTIONS", "dummy-loader-marker")
	unsetEnv(t, "RUNNER_TEST_UNSET")
	cases := []struct {
		name  string
		allow []string
		want  []string
	}{
		{name: "nil"},
		{name: "empty", allow: []string{}},
		{name: "subset", allow: []string{"RUNNER_TEST_VISIBLE", "RUNNER_TEST_EMPTY", "RUNNER_TEST_UNSET"},
			want: []string{"RUNNER_TEST_VISIBLE=public", "RUNNER_TEST_EMPTY="}},
		{name: "path_only", allow: []string{"PATH"}, want: []string{"PATH=/nonsecret/path"}},
		{name: "home_only", allow: []string{"HOME"}, want: []string{"HOME=/nonsecret/home"}},
		{name: "path_home", allow: []string{"PATH", "HOME"}, want: []string{"PATH=/nonsecret/path", "HOME=/nonsecret/home"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			inv := f.invocation(t, "observe")
			inv.EnvAllow = tc.allow

			result := Execute(testContext(t), inv, "1", f.dataDir)

			requireEnv(t, f.observation(t, result).Env, tc.want)
			for _, marker := range []string{"dummy-token-marker", "dummy-loader-marker"} {
				if bytes.Contains(f.log(t, result), []byte(marker)) {
					t.Fatalf("forbidden marker in job log: %s", marker)
				}
			}
		})
	}
}

func TestExecuteExplicitInterpreterPath(t *testing.T) {
	f := newFixture(t)
	inv := f.interpreter(t, []string{"PATH", "HOME"})

	got := f.observation(t, Execute(testContext(t), inv, "1", f.dataDir))

	requireEnv(t, got.Env, []string{"PATH=" + filepath.Join(f.baseDir, "bin"), "HOME=" + f.baseDir})
	if len(got.Args) != 2 || got.Args[1] != inv.Executable {
		t.Fatalf("interpreter argv = %q", got.Args)
	}
}

func TestExecuteDoesNotSupplyImplicitInterpreterPath(t *testing.T) {
	f := newFixture(t)
	inv := f.interpreter(t, []string{"HOME"})

	result := Execute(testContext(t), inv, "1", f.dataDir)

	if !result.Started || result.ErrorCode != "nonzero_exit" || result.ExitCode == nil || *result.ExitCode == 0 {
		t.Fatalf("parent PATH was implicitly inherited: %+v", result)
	}
}

func TestExecuteExitCode(t *testing.T) {
	for _, code := range []int{0, 23} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			f := newFixture(t)
			inv := f.invocation(t, "exit", strconv.Itoa(code))

			result := Execute(testContext(t), inv, "1", f.dataDir)

			wantError := ""
			if code != 0 {
				wantError = "nonzero_exit"
			}
			if !result.Started || result.ExitCode == nil || *result.ExitCode != code || result.ErrorCode != wantError || result.Cause != "" {
				t.Fatalf("result = %+v", result)
			}
			if len(f.log(t, result)) != 0 || result.Truncated {
				t.Fatal("unexpected output")
			}
		})
	}
}

func TestExecuteStartFailure(t *testing.T) {
	for _, tc := range []struct {
		name       string
		removeDir  bool
		replaceExe bool
		want       error
	}{
		{name: "missing_executable", want: syscall.ENOENT},
		{name: "non_executable", replaceExe: true, want: syscall.EACCES},
		{name: "missing_work_directory", removeDir: true, want: syscall.ENOENT},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			inv := f.invocationWithMarkers(t)
			path := f.exe
			if tc.removeDir {
				path = inv.Dir
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if tc.replaceExe {
				if err := os.WriteFile(f.exe, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}

			result := Execute(testContext(t), inv, "1", f.dataDir)

			if result.Started || result.ExitCode != nil || result.ErrorCode != "start_failed" {
				t.Fatalf("result = %+v", result)
			}
			requireNoMarkers(t, result.Cause)
			// OS によって作業ディレクトリの障害を chdir または fork/exec として返す。
			hasPath := strings.Contains(result.Cause, path) || strings.Contains(result.Cause, f.exe)
			if !strings.Contains(result.Cause, "start command:") || !strings.Contains(result.Cause, tc.want.Error()) || !hasPath {
				t.Fatalf("cause = %q, want start failure containing %q and an affected path", result.Cause, tc.want)
			}
			if len(f.log(t, result)) != 0 {
				t.Fatal("unexpected output")
			}
		})
	}
}

func TestExecuteSignalHasNoExitCode(t *testing.T) {
	f := newFixture(t)

	result := Execute(testContext(t), f.invocation(t, "signal"), "1", f.dataDir)

	if !result.Started || result.ExitCode != nil || result.ErrorCode != "nonzero_exit" || result.Cause != "" {
		t.Fatalf("result = %+v", result)
	}
}

func TestExecuteCombinedOutputLimit(t *testing.T) {
	for _, size := range []int{1048575, 1048576, 1048577, 3 * 1048576} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			f := newFixture(t)
			inv := f.invocation(t, "output", strconv.Itoa(size))

			result := Execute(testContext(t), inv, "1", f.dataDir)

			requireSuccess(t, result)
			want := append(bytes.Repeat([]byte("x"), size/2), bytes.Repeat([]byte("y"), size-size/2)...)
			want = want[:min(size, 1048576)]
			if !bytes.Equal(f.log(t, result), want) || result.Truncated != (size > 1048576) {
				t.Fatalf("output limit mismatch: result = %+v", result)
			}
		})
	}
}

func TestExecuteTimeout(t *testing.T) {
	f := newFixture(t)
	inv := f.invocation(t, "block")
	inv.Timeout = time.Second

	result := Execute(testContext(t), inv, "1", f.dataDir)

	if !result.Started || result.ExitCode != nil || result.ErrorCode != "timeout" || result.Cause != "" || string(f.log(t, result)) != "ready" {
		t.Fatalf("result = %+v", result)
	}
}

func TestExecuteCancellationAfterOutput(t *testing.T) {
	f := newFixture(t)
	inv := f.invocation(t, "block")
	// 子がstdinを読まず、書込側も詰まる状態で取消する。
	inv.HasStdin = true
	inv.Stdin = strings.Repeat("x", 2*1048576)
	ctx, cancel := context.WithCancel(testContext(t))
	t.Cleanup(cancel)
	var output *testOutput
	opener := wrapLog(t, &output, func(w io.Writer, p []byte) (int, error) {
		n, err := w.Write(p)
		cancel()
		return n, err
	}, nil)

	result := execute(ctx, inv, "1", f.dataDir, opener)

	if !result.Started || result.ExitCode != nil || result.ErrorCode != "canceled" || result.Cause != "" || !output.closed {
		t.Fatalf("result = %+v, closed = %v", result, output.closed)
	}
	if string(f.log(t, result)) != "ready" {
		t.Fatal("child was not running before cancellation")
	}
}

func TestExecuteLogWriteFailure(t *testing.T) {
	for _, writeErr := range []error{errors.New("simulated disk failure"), nil} {
		t.Run(strconv.FormatBool(writeErr == nil), func(t *testing.T) {
			f := newFixture(t)
			inv := f.invocation(t, "block")
			var output *testOutput
			opener := wrapLog(t, &output, func(w io.Writer, p []byte) (int, error) {
				n, err := w.Write(p[:2])
				if err != nil {
					return n, err
				}
				return n, writeErr
			}, nil)

			result := execute(testContext(t), inv, "1", f.dataDir, opener)

			if !result.Started || result.ExitCode != nil || result.ErrorCode != "log_io" || !output.closed {
				t.Fatalf("result = %+v, closed = %v", result, output.closed)
			}
			want := io.ErrShortWrite
			if writeErr != nil {
				want = writeErr
			}
			if result.Cause != "write job log: "+want.Error() {
				t.Fatalf("cause = %q, want write failure %q", result.Cause, want)
			}
			if string(f.log(t, result)) != "re" {
				t.Fatal("partial output not preserved")
			}
		})
	}
}

func TestExecuteLogCloseFailure(t *testing.T) {
	f := newFixture(t)
	inv := f.invocationWithMarkers(t)
	var output *testOutput
	opener := wrapLog(t, &output, func(w io.Writer, p []byte) (int, error) {
		return w.Write(p)
	}, errors.New("simulated close failure"))

	result := execute(testContext(t), inv, "1", f.dataDir, opener)

	if result.ErrorCode != "log_io" || result.ExitCode == nil || *result.ExitCode != 0 || !output.closed {
		t.Fatalf("result = %+v", result)
	}
	log := f.log(t, result)
	for _, marker := range diagnosticMarkers {
		if !bytes.Contains(log, []byte(marker)) {
			t.Fatalf("test marker %q did not reach the child output", marker)
		}
	}
	requireNoMarkers(t, result.Cause)
	if result.Cause != "close job log: simulated close failure" {
		t.Fatalf("cause = %q", result.Cause)
	}
}

func TestExecuteStartAndCloseFailures(t *testing.T) {
	f := newFixture(t)
	inv := f.invocationWithMarkers(t)
	if err := os.Remove(f.exe); err != nil {
		t.Fatal(err)
	}
	var output *testOutput
	opener := wrapLog(t, &output, func(w io.Writer, p []byte) (int, error) {
		return w.Write(p)
	}, errors.New("simulated close failure"))

	result := execute(testContext(t), inv, "1", f.dataDir, opener)

	if result.Started || result.ExitCode != nil || result.ErrorCode != "log_io" || !output.closed {
		t.Fatalf("result = %+v, closed = %v", result, output.closed)
	}
	if !strings.Contains(result.Cause, "start command:") || !strings.Contains(result.Cause, syscall.ENOENT.Error()) ||
		!strings.Contains(result.Cause, "close job log: simulated close failure") {
		t.Fatalf("cause = %q, want both failures", result.Cause)
	}
	requireNoMarkers(t, result.Cause)
}

func TestExecuteWriteAndCloseFailures(t *testing.T) {
	f := newFixture(t)
	var output *testOutput
	opener := wrapLog(t, &output, func(io.Writer, []byte) (int, error) {
		return 0, errors.New("simulated disk failure")
	}, errors.New("simulated close failure"))

	result := execute(testContext(t), f.invocation(t, "block"), "1", f.dataDir, opener)

	if !result.Started || result.ErrorCode != "log_io" || !output.closed {
		t.Fatalf("result = %+v, closed = %v", result, output.closed)
	}
	if result.Cause != "write job log: simulated disk failure\nclose job log: simulated close failure" {
		t.Fatalf("cause = %q, want both failures", result.Cause)
	}
}

func TestRunCommandPipeFailure(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(testContext(t))
	t.Cleanup(cancel)
	cmd := newCommand(ctx, f.invocation(t, "exit", "0"))
	cmd.Stdin = iotest.ErrReader(io.ErrUnexpectedEOF)
	output := &cappedLog{dst: io.Discard, cancel: cancel}

	result, cause := runCommand(ctx, cmd, output, nil)

	if !result.Started || result.ErrorCode != "log_io" || result.ExitCode == nil || *result.ExitCode != 0 || output.err != nil {
		t.Fatalf("result = %+v, log write error = %v", result, output.err)
	}
	if !errors.Is(cause, io.ErrUnexpectedEOF) || !strings.Contains(cause.Error(), "wait for command:") {
		t.Fatalf("cause = %q, want the pipe failure returned by Wait", cause)
	}
}

func TestExecuteAlreadyCanceled(t *testing.T) {
	f := newFixture(t)
	inv := f.invocation(t, "observe")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	result := Execute(ctx, inv, "1", f.dataDir)

	if result.Started || result.ExitCode != nil || result.ErrorCode != "canceled" || result.Cause != "" {
		t.Fatalf("result = %+v", result)
	}
}

func TestExecuteCancellationBeforeStartClosesLog(t *testing.T) {
	f := newFixture(t)
	inv := f.invocation(t, "observe")
	ctx, cancel := context.WithCancel(testContext(t))
	t.Cleanup(cancel)
	var output *testOutput
	open := wrapLog(t, &output, func(w io.Writer, p []byte) (int, error) {
		return w.Write(p)
	}, nil)
	opener := func(dir, id string) (io.WriteCloser, string, error) {
		file, ref, err := open(dir, id)
		cancel()
		return file, ref, err
	}

	result := execute(ctx, inv, "1", f.dataDir, opener)

	if result.Started || result.ExitCode != nil || result.ErrorCode != "canceled" || result.Cause != "" || !output.closed {
		t.Fatalf("result = %+v, closed = %v", result, output.closed)
	}
	if len(f.log(t, result)) != 0 {
		t.Fatal("unexpected output")
	}
}

func TestRunCommandReapsDirectChild(t *testing.T) {
	for _, kind := range []string{"success", "nonzero_exit", "canceled", "timeout", "log_io"} {
		t.Run(kind, func(t *testing.T) {
			f := newFixture(t)
			timeout := 10 * time.Second
			if kind == "timeout" {
				timeout = time.Second
			}
			ctx, cancel := context.WithTimeout(testContext(t), timeout)
			t.Cleanup(cancel)
			args := []string{"block"}
			switch kind {
			case "success":
				args = []string{"exit", "0"}
			case "nonzero_exit":
				args = []string{"exit", "23"}
			}
			cmd := newCommand(ctx, f.invocation(t, args...))
			t.Cleanup(func() {
				cancel()
				if cmd.Process != nil && cmd.ProcessState == nil {
					_ = cmd.Wait()
				}
			})
			output := &cappedLog{dst: actionWriter{kind: kind, cancel: cancel}, cancel: cancel}

			result, _ := runCommand(ctx, cmd, output, nil)

			want := kind
			if kind == "success" {
				want = ""
			}
			if !result.Started || result.ErrorCode != want || cmd.ProcessState == nil {
				t.Fatalf("result = %+v, state = %v", result, cmd.ProcessState)
			}
			if _, err := cmd.Process.Wait(); !errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.ECHILD) {
				t.Fatalf("direct child was not already reaped: %v", err)
			}
		})
	}
}
