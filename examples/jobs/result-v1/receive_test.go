package resultv1_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	resultv1 "github.com/crelua/agent-runner/examples/jobs/result-v1"
)

func TestReceiveSuccessWithSeparateTruncatedLogs(t *testing.T) {
	for _, cli := range []string{"claude", "codex"} {
		t.Run(cli, func(t *testing.T) {
			r := newRun(t, cli, "code-review")
			logFile := filepath.Join(t.TempDir(), "mixed.log")
			log := strings.Repeat("stdout: token\nstderr: warning\n", 40_000)
			if len(log) <= 1_048_576 {
				t.Fatal("混合ログは 1 MiB 超が必要")
			}
			if err := os.WriteFile(logFile, []byte(log), 0o600); err != nil {
				t.Fatal(err)
			}
			// 公開照会と同じく workDir を含まない。標準出力・標準エラーは結果と別のログにある。
			status := object{"id": "job-1", "type": cli + "-sub-code-review", "state": "succeeded",
				"exitCode": 0, "truncated": true, "logRef": logFile, "cancelRequested": false}
			r.status = resultv1.JobStatus{}
			if err := json.Unmarshal([]byte(encode(t, status)), &r.status); err != nil {
				t.Fatal(err)
			}
			var result any = resultFor("code-review", "PASS")
			if cli == "claude" {
				result = envelope(result)
			}
			r.write(t, encode(t, result))

			got := r.accept(t, "PASS")
			if got.Stage != "code-review" || got.TargetSHA != sha || got.RunID != "run-1" ||
				got.Report != "今回の技術報告" || got.Version != 1 {
				t.Fatalf("受領内容 = %+v", got)
			}
		})
	}
}

func TestReceiveRejectsExecutionMismatch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*run)
	}{
		{"missing assignment", func(r *run) { r.reservation.Assignment = resultv1.Assignment{} }},
		{"observed HEAD mismatch", func(r *run) { r.reservation.ObservedHEAD = strings.Repeat("f", 40) }},
		{"missing submission", func(r *run) { r.submission = resultv1.Submission{} }},
		{"workDir mismatch", func(r *run) { r.submission.WorkDir = "issue-141" }},
		{"submission type mismatch", func(r *run) { r.submission.JobType = "claude-sub-code-review" }},
		{"submission key mismatch", func(r *run) { r.submission.IdempotencyKey = "submission-2" }},
		{"submission reservation mismatch", func(r *run) { r.submission.ReservationID = "run-2" }},
		{"job ID mismatch", func(r *run) { r.status.ID = "job-2" }},
		{"job type mismatch", func(r *run) { r.status.Type = "claude-sub-code-review" }},
		{"pending", func(r *run) { r.status.State = "pending" }},
		{"running", func(r *run) { r.status.State = "running" }},
		{"failed", func(r *run) { r.status.State = "failed" }},
		{"timed out", func(r *run) { r.status.State = "timed_out" }},
		{"canceled terminal", func(r *run) { r.status.State = "canceled" }},
		{"no exit code", func(r *run) { r.status.ExitCode = nil }},
		{"nonzero exit", func(r *run) { *r.status.ExitCode = 1 }},
		{"caller canceled", func(r *run) { r.reservation.Canceled = true }},
		{"status cancellation", func(r *run) { r.status.CancelRequested = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRun(t, "codex", "code-review")
			r.write(t, encode(t, resultFor("code-review", "PASS")))
			tc.change(r)
			r.reject(t)
		})
	}
}

func TestReceiveChecksTerminalBeforeSlot(t *testing.T) {
	r := newRun(t, "codex", "code-review")
	r.status.State = "running"
	r.snapshot = resultv1.Snapshot{}

	got, err := r.receive()
	if got != nil || err == nil || !strings.Contains(err.Error(), "成功終端") {
		t.Fatalf("受領 = %+v, 最初の拒否理由 = %v", got, err)
	}
}

func TestReceiveRejectsUntrustedSlot(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*resultv1.Snapshot)
	}{
		{"unknown owner", func(s *resultv1.Snapshot) { s.ReservationID = "" }},
		{"old slot", func(s *resultv1.Snapshot) { s.ReservationID = "run-2" }},
		{"preexisting output or preparation unknown", func(s *resultv1.Snapshot) { s.PreparedEmpty = false }},
		{"remaining writer or unsealed", func(s *resultv1.Snapshot) { s.Sealed = false }},
		{"relative slot", func(s *resultv1.Snapshot) { s.Dir = "output" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRun(t, "codex", "code-review")
			r.write(t, encode(t, resultFor("code-review", "PASS")))
			tc.change(&r.snapshot)
			r.reject(t)
		})
	}
}

func TestReceiveRejectsLinksAndNonregularFiles(t *testing.T) {
	for _, kind := range []string{"symlink", "hard link", "directory", "symlinked slot", "missing"} {
		t.Run(kind, func(t *testing.T) {
			r := newRun(t, "codex", "code-review")
			source := newRun(t, "codex", "code-review")
			source.write(t, encode(t, resultFor("code-review", "PASS")))
			from := filepath.Join(source.snapshot.Dir, "result.json")
			to := filepath.Join(r.snapshot.Dir, "result.json")
			var err error
			switch kind {
			case "symlink":
				err = os.Symlink(from, to)
			case "hard link":
				err = os.Link(from, to)
			case "directory":
				err = os.Mkdir(to, 0o700)
			case "symlinked slot":
				r.snapshot.Dir = filepath.Join(r.snapshot.Dir, "linked")
				err = os.Symlink(source.snapshot.Dir, r.snapshot.Dir)
			}
			if err != nil {
				t.Fatal(err)
			}

			r.reject(t)
		})
	}
}

func TestReceiveResultSizeLimit(t *testing.T) {
	for _, cli := range []string{"claude", "codex"} {
		t.Run(cli, func(t *testing.T) {
			r := newRun(t, cli, "code-review")
			result := resultFor("code-review", "PASS")
			var output any = result
			if cli == "claude" {
				output = envelope(result)
			}
			result["report"] = "a"
			result["report"] = strings.Repeat("a", 1+1_048_576-len(encode(t, output)))
			exactlyOneMiB := encode(t, output)
			if len(exactlyOneMiB) != 1_048_576 {
				t.Fatal("境界値の入力サイズが不正")
			}

			r.write(t, exactlyOneMiB)
			r.accept(t, "PASS")
			r.write(t, exactlyOneMiB+" ")
			r.reject(t)
			r.write(t, "")
			r.reject(t)
		})
	}
}
