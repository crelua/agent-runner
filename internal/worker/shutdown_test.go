package worker_test

import (
	"context"
	"errors"
	"testing"

	"github.com/crelua/agent-runner/internal/httpapi"
	"github.com/crelua/agent-runner/internal/jobdef"
	"github.com/crelua/agent-runner/internal/queue"
	"github.com/crelua/agent-runner/internal/runner"
)

func TestShutdownStopsRunningJobAndKeepsQueued(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	e := newExecutor()
	first, second := enqueue(t, f, s, "0", "."), enqueue(t, f, s, "0", ".")
	w := newWorker(t, f, s, e)
	r := start(t, w)
	c := e.next(t)

	r.stop()

	c.awaitCanceled(t, "停止要求")
	if err := r.wait(t); err != nil {
		t.Fatalf("Run のエラー = %v, want nil", err)
	}
	job := getJob(t, s, first)
	assertState(t, job, queue.Failed, ptr("shutdown"))
	if job.FinishedAt == nil {
		t.Fatalf("確定したジョブ = %+v", job)
	}
	assertState(t, getJob(t, s, second), queue.Queued, nil)
	if got := s.claimCount(); got != 1 {
		t.Fatalf("claim 回数 = %d, want 1", got)
	}
	if _, _, err := w.Cancel(t.Context(), second); !errors.Is(err, httpapi.ErrUnavailable) {
		t.Fatalf("停止後の Cancel = %v, want ErrUnavailable", err)
	}
}

func TestShutdownPrefersOutputFailureAsShutdown(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	id := enqueue(t, f, s, "0", ".")
	stopped := make(chan struct{})
	// runner は出力障害を停止原因より優先して log_io と報告し得る。
	execute := func(ctx context.Context, _ jobdef.Invocation, id, _ string) runner.Result {
		close(stopped)
		<-ctx.Done()
		return runner.Result{Started: true, ExitCode: ptr(0), ErrorCode: "log_io", LogRef: ptr("logs/" + id + ".log"), Truncated: true}
	}
	r := start(t, newWorker(t, f, s, nil, withExecutor(execute)))
	receive(t, stopped, "子の実行")

	r.stop()

	if err := r.wait(t); err != nil {
		t.Fatalf("Run のエラー = %v, want nil", err)
	}
	job := getJob(t, s, id)
	assertState(t, job, queue.Failed, ptr("shutdown"))
	if job.LogRef == nil || *job.LogRef != "logs/"+id+".log" || !job.Truncated {
		t.Fatalf("確定したジョブ = %+v", job)
	}
}

func TestShutdownKeepsAcceptedCancel(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	e := newExecutor()
	id := enqueue(t, f, s, "0", ".")
	s.beforeFinish = func(id string) {
		// 停止要求の後、結果の確定前に永続化された取消要求を再現する。
		if _, _, err := s.Queue.Cancel(context.Background(), id); err != nil {
			t.Error(err)
		}
	}
	r := start(t, newWorker(t, f, s, e))
	e.next(t)

	r.stop()

	if err := r.wait(t); err != nil {
		t.Fatalf("Run のエラー = %v, want nil", err)
	}
	assertState(t, getJob(t, s, id), queue.Canceled, nil)
}

func TestShutdownAfterClaimDoesNotStartChild(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	e := newExecutor()
	first, second := enqueue(t, f, s, "0", "."), enqueue(t, f, s, "0", ".")
	ctx, stop := context.WithCancel(context.Background())
	// claim のコミット後、取消ハンドルを公開する前に停止要求を出す。
	s.afterClaim = func(queue.Job) { stop() }
	r := startWith(ctx, t, stop, newWorker(t, f, s, e))

	if err := r.wait(t); err != nil {
		t.Fatalf("Run のエラー = %v, want nil", err)
	}
	if got := e.count.Load(); got != 0 {
		t.Fatalf("子の実行回数 = %d, want 0", got)
	}
	assertState(t, getJob(t, s, first), queue.Failed, ptr("shutdown"))
	assertState(t, getJob(t, s, second), queue.Queued, nil)
}

func TestShutdownBeforeRunClaimsNothing(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	e := newExecutor()
	id := enqueue(t, f, s, "0", ".")
	ctx, stop := context.WithCancel(context.Background())
	stop()

	r := startWith(ctx, t, stop, newWorker(t, f, s, e))

	if err := r.wait(t); err != nil {
		t.Fatalf("Run のエラー = %v, want nil", err)
	}
	if got := s.claimCount(); got != 0 {
		t.Fatalf("claim 回数 = %d, want 0", got)
	}
	assertState(t, getJob(t, s, id), queue.Queued, nil)
}

func TestShutdownWhileIdleReturns(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	r := start(t, newWorker(t, f, s, newExecutor(), withPoll(longPoll)))
	s.awaitAttempt(t)

	r.stop()

	if err := r.wait(t); err != nil {
		t.Fatalf("Run のエラー = %v, want nil", err)
	}
}
