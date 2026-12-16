package worker_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/crelua/agent-runner/internal/queue"
)

func TestRunRecordsRealChildResults(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	ok, failed := enqueue(t, f, s, "0", "."), enqueue(t, f, s, "3", "work")
	start(t, newWorker(t, f, s, nil))

	s.awaitFinished(t, ok)
	s.awaitFinished(t, failed)

	tests := []struct {
		id        string
		state     queue.State
		errorCode *string
		exitCode  int
		output    string
	}{
		{id: ok, state: queue.Succeeded, exitCode: 0, output: "out-0"},
		{id: failed, state: queue.Failed, errorCode: ptr("nonzero_exit"), exitCode: 3, output: "out-3"},
	}
	for _, tt := range tests {
		job := getJob(t, s, tt.id)
		assertState(t, job, tt.state, tt.errorCode)
		if job.ExitCode == nil || *job.ExitCode != tt.exitCode || job.LogRef == nil || *job.LogRef != "logs/"+tt.id+".log" {
			t.Fatalf("ジョブ %s の結果 = exit %v log %v", tt.id, deref(job.ExitCode), deref(job.LogRef))
		}
		data, err := os.ReadFile(filepath.Join(f.dataDir, "logs", tt.id+".log"))
		if err != nil || string(data) != tt.output {
			t.Fatalf("ジョブ %s のログ = %q, %v", tt.id, data, err)
		}
	}
}

func TestCancelStopsRealChild(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	id := enqueue(t, f, s, "sleep", ".")
	w := newWorker(t, f, s, nil)
	start(t, w)
	awaitLog(t, filepath.Join(f.dataDir, "logs", id+".log"), "ready")

	if _, disposition, err := w.Cancel(t.Context(), id); err != nil || disposition != queue.CancelRequested {
		t.Fatalf("Cancel = %v, %v", disposition, err)
	}

	s.awaitFinished(t, id)
	job := getJob(t, s, id)
	assertState(t, job, queue.Canceled, nil)
	if job.LogRef == nil || *job.LogRef != "logs/"+id+".log" {
		t.Fatalf("確定したジョブ = %+v", job)
	}
}

// awaitLog は子が開始を出力するまで待つ。出力の到達を同期点とし、取消が実行中の子に届くことを保証する。
func awaitLog(t *testing.T, path, want string) {
	t.Helper()
	deadline := time.Now().Add(waitFor)
	for {
		if data, err := os.ReadFile(path); err == nil && string(data) == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("子の開始出力を待ちきれない")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
