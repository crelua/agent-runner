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

// ワーカーは HTTP 層の取消依存先として配線される。
var _ httpapi.Canceler = (*worker.Worker)(nil)

func TestCancelQueuedJobIsNeverExecuted(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	e := newExecutor()
	first, second := enqueue(t, f, s, "0", "."), enqueue(t, f, s, "0", ".")
	w := newWorker(t, f, s, e)
	start(t, w)
	c := e.next(t)

	job, disposition, err := w.Cancel(t.Context(), second)

	if err != nil || disposition != queue.CanceledQueued {
		t.Fatalf("Cancel = %v, %v, want 待機取消", disposition, err)
	}
	if job.ID != second || job.State != queue.Canceled || job.StartedAt != nil || job.FinishedAt == nil {
		t.Fatalf("コミット時のジョブ = %+v", job)
	}
	if c.ctx.Err() != nil {
		t.Fatal("別のジョブの取消で実行中ジョブの context が取り消された")
	}

	c.succeed()
	s.awaitFinished(t, first)
	s.awaitAttempt(t) // 先頭ジョブの claim
	s.awaitAttempt(t) // 確定後の claim は待機ジョブなし
	if got := e.count.Load(); got != 1 {
		t.Fatalf("子の実行回数 = %d, want 1", got)
	}
	assertState(t, getJob(t, s, second), queue.Canceled, nil)
}

func TestCancelRunningJobNotifiesOnlyThatJob(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	e := newExecutor()
	first, second := enqueue(t, f, s, "0", "."), enqueue(t, f, s, "0", ".")
	w := newWorker(t, f, s, e)
	start(t, w)
	c := e.next(t)

	job, disposition, err := w.Cancel(t.Context(), first)

	if err != nil || disposition != queue.CancelRequested {
		t.Fatalf("Cancel = %v, %v, want 実行中要求受理", disposition, err)
	}
	if job.State != queue.Running || !job.CancelRequested {
		t.Fatalf("コミット時のジョブ = %+v", job)
	}
	c.awaitCanceled(t, "取消したジョブ")
	s.awaitFinished(t, first)
	got := getJob(t, s, first)
	assertState(t, got, queue.Canceled, nil)
	if got.ExitCode != nil || got.CancelRequested {
		t.Fatalf("取消確定後のジョブ = %+v", got)
	}

	next := e.next(t)
	if next.id != second || next.ctx.Err() != nil {
		t.Fatalf("次のジョブ = %q（context %v）", next.id, next.ctx.Err())
	}
	next.succeed()
	s.awaitFinished(t, second)
	assertState(t, getJob(t, s, second), queue.Succeeded, nil)
}

func TestCancelBetweenClaimAndHandlePublicationIsNotLost(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	e := newExecutor()
	first, second := enqueue(t, f, s, "0", "."), enqueue(t, f, s, "0", ".")
	w := newWorker(t, f, s, e)
	results := make(chan error, 1)
	s.afterClaim = func(job queue.Job) {
		if job.ID != first {
			return
		}
		// claim のコミット後、取消ハンドルを公開する前に取消を受理させる。
		_, disposition, err := w.Cancel(context.Background(), first)
		if err == nil && disposition != queue.CancelRequested {
			err = fmt.Errorf("disposition = %v", disposition)
		}
		results <- err
	}
	start(t, w)

	if err := receive(t, results, "隙間での取消"); err != nil {
		t.Fatal(err)
	}
	s.awaitFinished(t, first)
	assertState(t, getJob(t, s, first), queue.Canceled, nil)

	c := e.next(t)
	if c.id != second {
		t.Fatalf("取消したジョブ %s の子が起動された（起動 = %s）", first, c.id)
	}
	c.succeed()
	s.awaitFinished(t, second)
	if got := e.count.Load(); got != 1 {
		t.Fatalf("子の実行回数 = %d, want 1", got)
	}
}

func TestCancelBeforeFinishTakesPriorityOverSuccess(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	e := newExecutor()
	id := enqueue(t, f, s, "0", ".")
	w := newWorker(t, f, s, e)
	results := make(chan queue.CancelDisposition, 1)
	s.beforeFinish = func(string) {
		// 子は成功で回収済みだが、結果の確定前に取消が永続化される。
		_, disposition, err := w.Cancel(context.Background(), id)
		if err != nil {
			t.Error(err)
		}
		results <- disposition
	}
	start(t, w)

	e.next(t).succeed()

	if got := receive(t, results, "確定直前の取消"); got != queue.CancelRequested {
		t.Fatalf("Cancel の区分 = %v, want 実行中要求受理", got)
	}
	s.awaitFinished(t, id)
	assertState(t, getJob(t, s, id), queue.Canceled, nil)
}

func TestCancelAfterFinishReturnsTerminalResult(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	e := newExecutor()
	id := enqueue(t, f, s, "0", ".")
	w := newWorker(t, f, s, e)
	start(t, w)
	e.next(t).succeed()
	s.awaitFinished(t, id)

	job, disposition, err := w.Cancel(t.Context(), id)

	if err != nil || disposition != queue.AlreadyTerminal {
		t.Fatalf("Cancel = %v, %v, want 既終端", disposition, err)
	}
	assertState(t, job, queue.Succeeded, nil)
}

func TestCancelWithUnconfirmedCommitStillNotifiesPersistedRequest(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	e := newExecutor()
	id := enqueue(t, f, s, "0", ".")
	s.cancel = func(ctx context.Context, id string) (queue.Job, queue.CancelDisposition, error) {
		// 取消は永続化されたが、コミットの成功を確認できなかった場合を再現する。
		if _, _, err := s.Queue.Cancel(ctx, id); err != nil {
			return queue.Job{}, 0, err
		}
		return queue.Job{}, 0, fmt.Errorf("cancel: %w: injected", queue.ErrCommit)
	}
	w := newWorker(t, f, s, e)
	start(t, w)
	c := e.next(t)

	_, _, err := w.Cancel(t.Context(), id)

	if !errors.Is(err, queue.ErrCommit) {
		t.Fatalf("Cancel のエラー = %v, want ErrCommit", err)
	}
	c.awaitCanceled(t, "永続化済みの取消")
	s.awaitFinished(t, id)
	assertState(t, getJob(t, s, id), queue.Canceled, nil)
}

func TestCancelWithUnconfirmedUnpersistedRequestDoesNotNotify(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	e := newExecutor()
	id := enqueue(t, f, s, "0", ".")
	s.cancel = func(context.Context, string) (queue.Job, queue.CancelDisposition, error) {
		return queue.Job{}, 0, fmt.Errorf("cancel: %w: injected", queue.ErrCommit)
	}
	w := newWorker(t, f, s, e)
	start(t, w)
	c := e.next(t)

	if _, _, err := w.Cancel(t.Context(), id); !errors.Is(err, queue.ErrCommit) {
		t.Fatalf("Cancel のエラー = %v, want ErrCommit", err)
	}

	if c.ctx.Err() != nil {
		t.Fatal("永続化されていない取消で子が停止された")
	}
	c.succeed()
	s.awaitFinished(t, id)
	assertState(t, getJob(t, s, id), queue.Succeeded, nil)
}

func TestCancelPassesThroughStoreErrors(t *testing.T) {
	busy := fmt.Errorf("cancel: %w: injected", queue.ErrBusy)
	tests := []struct {
		name string
		id   string
		err  error
		want error
	}{
		{name: "不明 id", id: "999", want: queue.ErrNotFound},
		{name: "DB 一時失敗", id: "1", err: busy, want: queue.ErrBusy},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			s := newStore(t, f.dataDir)
			enqueue(t, f, s, "0", ".")
			if tt.err != nil {
				s.cancel = func(context.Context, string) (queue.Job, queue.CancelDisposition, error) {
					return queue.Job{}, 0, tt.err
				}
			}
			w := newWorker(t, f, s, newExecutor())

			_, _, err := w.Cancel(t.Context(), tt.id)

			if !errors.Is(err, tt.want) {
				t.Fatalf("Cancel のエラー = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestLateCancelNotificationDoesNotReachNextJob(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	e := newExecutor()
	first, second := enqueue(t, f, s, "0", "."), enqueue(t, f, s, "0", ".")
	persisted := make(chan struct{})
	release := make(chan struct{})
	s.cancel = func(ctx context.Context, id string) (queue.Job, queue.CancelDisposition, error) {
		job, disposition, err := s.Queue.Cancel(ctx, id)
		// DB の更新後、通知の前に止め、その間に次のジョブへ進ませる。
		close(persisted)
		<-release
		return job, disposition, err
	}
	w := newWorker(t, f, s, e)
	start(t, w)
	c := e.next(t)
	results := make(chan queue.CancelDisposition, 1)
	go func() {
		_, disposition, err := w.Cancel(context.Background(), first)
		if err != nil {
			t.Error(err)
		}
		results <- disposition
	}()
	receive(t, persisted, "取消の永続化")

	c.succeed()
	s.awaitFinished(t, first)
	next := e.next(t)
	close(release)

	if got := receive(t, results, "取消の戻り"); got != queue.CancelRequested {
		t.Fatalf("Cancel の区分 = %v, want 実行中要求受理", got)
	}
	if next.id != second || next.ctx.Err() != nil {
		t.Fatalf("遅れた取消通知が次のジョブ %s に届いた（context %v）", next.id, next.ctx.Err())
	}
	assertState(t, getJob(t, s, first), queue.Canceled, nil)
	next.succeed()
	s.awaitFinished(t, second)
	assertState(t, getJob(t, s, second), queue.Succeeded, nil)
}
