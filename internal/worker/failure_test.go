package worker_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/crelua/agent-runner/internal/httpapi"
	"github.com/crelua/agent-runner/internal/queue"
	"github.com/crelua/agent-runner/internal/worker"
)

func TestUnconfirmedFinishStopsBeforeNextClaim(t *testing.T) {
	tests := []struct {
		name string
		// finish は Finish の代わりに呼ばれ、結果を永続化しないまま失敗を返す。
		err error
		// get は確定失敗後の再照会を置き換える。nil なら実キューを照会する。
		getErr error
	}{
		{name: "ロック競合で書込不能", err: fmt.Errorf("finish: %w: injected", queue.ErrBusy)},
		{name: "コミット不明で再照会は running", err: fmt.Errorf("finish: %w: injected", queue.ErrCommit)},
		{
			name:   "コミット不明で再照会も失敗",
			err:    fmt.Errorf("finish: %w: injected", queue.ErrCommit),
			getErr: fmt.Errorf("get: %w: injected", queue.ErrBusy),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			s := newStore(t, f.dataDir)
			e := newExecutor()
			first, second := enqueue(t, f, s, "0", "."), enqueue(t, f, s, "0", ".")
			finishing := false
			s.finish = func(context.Context, string, queue.Outcome) (queue.Job, error) {
				finishing = true
				return queue.Job{}, tt.err
			}
			s.get = func(ctx context.Context, id string) (queue.Job, error) {
				if finishing && tt.getErr != nil {
					return queue.Job{}, tt.getErr
				}
				return s.Queue.Get(ctx, id)
			}
			w := newWorker(t, f, s, e)
			r := start(t, w)
			e.next(t).succeed()

			err := r.wait(t)

			if !errors.Is(err, worker.ErrFault) {
				t.Fatalf("Run のエラー = %v, want ErrFault", err)
			}
			if got := s.claimCount(); got != 1 {
				t.Fatalf("claim 回数 = %d, want 1（確定不能後に次件を claim しない）", got)
			}
			if got := e.count.Load(); got != 1 {
				t.Fatalf("子の実行回数 = %d, want 1", got)
			}
			assertState(t, getJob(t, s, first), queue.Running, nil)
			assertState(t, getJob(t, s, second), queue.Queued, nil)
			if _, _, err := w.Cancel(t.Context(), second); !errors.Is(err, httpapi.ErrUnavailable) {
				t.Fatalf("障害停止後の Cancel = %v, want ErrUnavailable", err)
			}
			assertState(t, getJob(t, s, second), queue.Queued, nil)
		})
	}
}

func TestUnconfirmedFinishConfirmedByRequeryContinues(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	e := newExecutor()
	first, second := enqueue(t, f, s, "0", "."), enqueue(t, f, s, "0", ".")
	s.finish = func(ctx context.Context, id string, outcome queue.Outcome) (queue.Job, error) {
		// 結果は永続化されたが、コミットの成功を確認できなかった場合を再現する。
		if _, err := s.Queue.Finish(ctx, id, outcome); err != nil {
			return queue.Job{}, err
		}
		if id == first {
			return queue.Job{}, fmt.Errorf("finish: %w: injected", queue.ErrCommit)
		}
		return s.Queue.Get(ctx, id)
	}
	start(t, newWorker(t, f, s, e))

	e.next(t).succeed()
	c := e.next(t)

	if c.id != second {
		t.Fatalf("次に起動したジョブ = %q, want %q（同じジョブを再起動しない）", c.id, second)
	}
	assertState(t, getJob(t, s, first), queue.Succeeded, nil)
	c.succeed()
	s.awaitFinished(t, second)
	if got := e.count.Load(); got != 2 {
		t.Fatalf("子の実行回数 = %d, want 2", got)
	}
}

func TestUnconfirmedClaimStopsWithoutStartingChild(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	e := newExecutor()
	enqueue(t, f, s, "0", ".")
	s.claim = func(ctx context.Context) (queue.Job, error) {
		if _, err := s.Queue.Claim(ctx); err != nil {
			return queue.Job{}, err
		}
		return queue.Job{}, fmt.Errorf("claim: %w: injected", queue.ErrCommit)
	}
	r := start(t, newWorker(t, f, s, e))

	err := r.wait(t)

	if !errors.Is(err, worker.ErrFault) {
		t.Fatalf("Run のエラー = %v, want ErrFault", err)
	}
	if got := e.count.Load(); got != 0 {
		t.Fatalf("子の実行回数 = %d, want 0", got)
	}
}

func TestBusyClaimIsRetried(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	e := newExecutor()
	id := enqueue(t, f, s, "0", ".")
	busy := true
	s.claim = func(ctx context.Context) (queue.Job, error) {
		if busy {
			busy = false
			return queue.Job{}, fmt.Errorf("claim: %w: injected", queue.ErrBusy)
		}
		return s.Queue.Claim(ctx)
	}
	w := newWorker(t, f, s, e)
	start(t, w)
	s.awaitAttempt(t)
	w.Wake()

	c := e.next(t)

	if c.id != id {
		t.Fatalf("起動したジョブ = %q, want %q", c.id, id)
	}
	c.succeed()
	s.awaitFinished(t, id)
}

func TestFailedCancelRecheckStopsWithoutStartingChild(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	e := newExecutor()
	enqueue(t, f, s, "0", ".")
	s.get = func(context.Context, string) (queue.Job, error) {
		return queue.Job{}, fmt.Errorf("get: %w: injected", queue.ErrBusy)
	}
	r := start(t, newWorker(t, f, s, e))

	err := r.wait(t)

	if !errors.Is(err, worker.ErrFault) {
		t.Fatalf("Run のエラー = %v, want ErrFault", err)
	}
	if got := e.count.Load(); got != 0 {
		t.Fatalf("子の実行回数 = %d, want 0", got)
	}
}
