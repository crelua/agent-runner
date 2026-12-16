package worker_test

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/crelua/agent-runner/internal/queue"
)

func TestRunExecutesJobsSeriallyInIDOrder(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	e := newExecutor()
	ids := []string{enqueue(t, f, s, "0", "."), enqueue(t, f, s, "3", "work"), enqueue(t, f, s, "0", ".")}
	start(t, newWorker(t, f, s, e))

	for i, id := range ids {
		c := e.next(t)
		if c.id != id {
			t.Fatalf("%d 件目に起動したジョブ = %q, want %q", i+1, c.id, id)
		}
		// 実行中は次のジョブを claim していない（ワーカーは子の回収を待っている）。
		if got := s.claimCount(); got != i+1 {
			t.Fatalf("ジョブ %s の実行中の claim 回数 = %d, want %d", id, got, i+1)
		}
		c.succeed()
		s.awaitFinished(t, id)
	}

	want := []string{"claim:1", "finish:1", "claim:2", "finish:2", "claim:3", "finish:3"}
	if got := s.recorded(); !slices.Equal(got, want) {
		t.Fatalf("操作の順序 = %v, want %v", got, want)
	}
	if got := e.peak.Load(); got != 1 {
		t.Fatalf("同時実行数の最大 = %d, want 1", got)
	}
	for _, id := range ids {
		job := getJob(t, s, id)
		assertState(t, job, queue.Succeeded, nil)
		if job.ExitCode == nil || *job.ExitCode != 0 || job.LogRef == nil || *job.LogRef != "logs/"+id+".log" {
			t.Fatalf("ジョブ %s の結果 = exit %v log %v", id, deref(job.ExitCode), deref(job.LogRef))
		}
	}
}

func TestRunPassesPreparedInvocation(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	e := newExecutor()
	id := enqueue(t, f, s, "3", "work")
	start(t, newWorker(t, f, s, e))

	c := e.next(t)
	c.succeed()
	s.awaitFinished(t, id)

	if c.inv.Executable != f.executable || !slices.Equal(c.inv.Args, []string{"3"}) {
		t.Fatalf("起動情報 = %q %q", c.inv.Executable, c.inv.Args)
	}
	if c.inv.WorkDir != "work" || c.inv.Dir != filepath.Join(f.baseDir, "work") {
		t.Fatalf("作業ディレクトリ = %q (%q)", c.inv.WorkDir, c.inv.Dir)
	}
}

func TestRunWakesFromEmptyQueueOnNotify(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	e := newExecutor()
	w := newWorker(t, f, s, e, withPoll(longPoll))
	start(t, w)
	s.awaitAttempt(t)

	id := enqueue(t, f, s, "0", ".")
	w.Wake()

	c := e.next(t)
	if c.id != id {
		t.Fatalf("起動したジョブ = %q, want %q", c.id, id)
	}
	c.succeed()
	s.awaitFinished(t, id)
}

func TestRunProgressesFromEmptyQueueWithoutNotify(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	e := newExecutor()
	start(t, newWorker(t, f, s, e, withPoll(10*time.Millisecond)))
	s.awaitAttempt(t)

	// 起床通知を送らない（通知の欠落を再現する）。
	id := enqueue(t, f, s, "0", ".")

	c := e.next(t)
	if c.id != id {
		t.Fatalf("起動したジョブ = %q, want %q", c.id, id)
	}
	c.succeed()
	s.awaitFinished(t, id)
}

func TestRunCanBeCalledOnlyOnce(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	w := newWorker(t, f, s, newExecutor())
	start(t, w)
	s.awaitAttempt(t)

	if err := w.Run(t.Context()); err == nil {
		t.Fatal("2 回目の Run がエラーにならない")
	}
}
