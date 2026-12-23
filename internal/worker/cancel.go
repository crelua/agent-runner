package worker

import (
	"context"
	"errors"

	"github.com/crelua/agent-runner/internal/queue"
)

// 実行contextの取消原因。結果の写像で停止と取消要求を区別する。
var (
	errCancelRequested = errors.New("worker: 取消要求")
	errShutdown        = errors.New("worker: 停止要求")
)

// execution は実行中ジョブの取消ハンドルを表す。ctx の取消原因は最初の通知で固定される。
type execution struct {
	id     string
	ctx    context.Context
	cancel context.CancelCauseFunc
}

// interrupted は停止または取消が通知済みかを返す。
func (e *execution) interrupted() bool {
	return e.ctx.Err() != nil
}

// Cancel は取消をDBへ確定し、実行中要求を受理した場合は同じidの実行contextにだけ通知する。
// 戻り値はコミット時のジョブ表現と結果区分（待機取消・実行中要求受理・既終端）、または
// queue.ErrNotFound・queue.ErrBusy・queue.ErrCommit をラップしたエラー、停止中の ErrUnavailable。
// httpapi.Canceler を満たす。
func (w *Worker) Cancel(ctx context.Context, id string) (queue.Job, queue.CancelDisposition, error) {
	if p := phase(w.phase.Load()); p != phaseIdle && p != phaseRunning {
		return queue.Job{}, 0, ErrUnavailable
	}

	job, disposition, err := w.store.Cancel(ctx, id)
	if err != nil {
		if errors.Is(err, queue.ErrCommit) {
			// コミット結果が不明でも永続化されていれば実行中の子へ通知し、取消を取りこぼさない。
			w.notifyIfRequested(context.WithoutCancel(ctx), id)
		}
		return queue.Job{}, 0, err
	}
	if disposition == queue.CancelRequested {
		w.notify(id)
	}
	return job, disposition, nil
}

func (w *Worker) notifyIfRequested(ctx context.Context, id string) {
	job, err := w.store.Get(ctx, id)
	if err != nil {
		// ErrCommit は queue が対象ジョブを特定し、取消処理を行った後にだけ返る。
		w.logger.Error("cancel recheck failed", "event", "cancel_recheck_failed", "operation", "cancel_recheck",
			"job_id", id, "cause", err.Error())
		return
	}
	if job.State == queue.Running && job.CancelRequested {
		w.notify(id)
	}
}

// notify はDBの更新後に呼ぶ。ハンドル公開前なら、公開後の永続フラグ再確認が取消を拾う。
func (w *Worker) notify(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.current != nil && w.current.id == id {
		w.current.cancel(errCancelRequested)
	}
}

// publish はclaim済みジョブの取消ハンドルを公開する。停止要求が先に来ていれば直ちに停止を通知する。
func (w *Worker) publish(runCtx context.Context, id string) *execution {
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(runCtx))
	exec := &execution{id: id, ctx: ctx, cancel: cancel}

	w.mu.Lock()
	defer w.mu.Unlock()
	if runCtx.Err() != nil {
		cancel(errShutdown)
	}
	w.current = exec
	return exec
}

func (w *Worker) unpublish(exec *execution) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.current == exec {
		w.current = nil
	}
	exec.cancel(context.Canceled)
}
