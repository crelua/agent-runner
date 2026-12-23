package worker

import (
	"context"
	"errors"

	"github.com/crelua/agent-runner/internal/jobdef"
	"github.com/crelua/agent-runner/internal/queue"
	"github.com/crelua/agent-runner/internal/runner"
)

// 永続化する失敗分類（D04/D05）。runner が返す分類はそのまま保存する。
const (
	codeDefinitionChanged = "definition_changed"
	codeInvalidWorkDir    = "invalid_workdir"
	codeShutdown          = "shutdown"
)

// process はclaim済みの1件を終端まで確定する。確定できなければ障害を返し、次のclaimを止める。
func (w *Worker) process(ctx context.Context, job queue.Job) error {
	exec := w.publish(ctx, job.ID)
	defer w.unpublish(exec)

	outcome, err := w.attempt(context.WithoutCancel(ctx), exec, job)
	if err != nil {
		return err
	}
	return w.finalize(context.WithoutCancel(ctx), job.ID, outcome)
}

// attempt は起動条件を確認して直接子を実行し、確定する結果を返す。返る時点で直接子は回収済み。
func (w *Worker) attempt(ctx context.Context, exec *execution, job queue.Job) (queue.Outcome, error) {
	// claimのコミットからハンドル公開までに永続化された取消要求は通知を受けられないため、DBで再確認する。
	current, err := w.store.Get(ctx, job.ID)
	if err != nil {
		return queue.Outcome{}, fault("recheck", err)
	}
	if current.State != queue.Running || current.CancelRequested {
		// 取消要求済みならFinishが取消を優先し、既終端ならFinishが既存の結果を返す。
		return queue.Outcome{State: queue.Failed}, nil
	}
	if exec.interrupted() {
		return interruptedOutcome(exec.ctx), nil
	}

	inv, code := w.prepare(job)
	if code != "" {
		return failedOutcome(code), nil
	}

	w.logger.Info("job started", "event", "job_started", "job_id", job.ID)
	result := w.execute(exec.ctx, inv, job.ID, w.dataDir)
	// 確定の失敗や停止・取消の裁定で runner の診断が失われないよう、先に記録する。
	if result.Cause != "" {
		w.logger.Error("job runner failed", "event", "job_runner_failed", "job_id", job.ID,
			"error_code", result.ErrorCode, "cause", result.Cause)
	}
	return outcomeOf(result, context.Cause(exec.ctx)), nil
}

// prepare は受付時と同じ定義・入力・作業ディレクトリで起動できることを確認する。
// 一致しなければ子を起動せず、確定する失敗分類を返す。
func (w *Worker) prepare(job queue.Job) (jobdef.Invocation, string) {
	def, ok := w.defs.Lookup(job.Type)
	if !ok || def.Digest() != job.DefinitionDigest {
		return jobdef.Invocation{}, codeDefinitionChanged
	}

	inv, err := def.Prepare(job.Params, job.WorkDir)
	switch {
	case errors.Is(err, jobdef.ErrInvalidWorkDir):
		return jobdef.Invocation{}, codeInvalidWorkDir
	case err != nil:
		// 同じダイジェストで受理したパラメータが不正になるのは定義の実体が変わった場合に限る。
		return jobdef.Invocation{}, codeDefinitionChanged
	case inv.WorkDir != job.WorkDir:
		// 保存した相対パスが別の実体へ解決される場合は、基底内でも投入時の作業ディレクトリではない。
		return jobdef.Invocation{}, codeInvalidWorkDir
	}
	return inv, ""
}

// outcomeOf は runner の結果を確定する結果へ写像する。runner は出力障害を停止原因より優先して
// 報告し得るため、停止の裁定はワーカーが通知した取消原因で行う。永続化済みの取消要求は
// Finish が同じトランザクションで優先する。成功は終了コードではなく失敗分類がないことで判定する。
func outcomeOf(result runner.Result, cause error) queue.Outcome {
	outcome := queue.Outcome{ExitCode: result.ExitCode, LogRef: result.LogRef, Truncated: result.Truncated}
	switch {
	case result.ErrorCode == "":
		outcome.State = queue.Succeeded
	case errors.Is(cause, errShutdown):
		outcome.State = queue.Failed
		outcome.ErrorCode = ptr(codeShutdown)
	default:
		outcome.State = queue.Failed
		outcome.ErrorCode = ptr(result.ErrorCode)
	}
	return outcome
}

// interruptedOutcome は子を起動する前に停止または取消を通知された結果を返す。
func interruptedOutcome(ctx context.Context) queue.Outcome {
	if errors.Is(context.Cause(ctx), errShutdown) {
		return failedOutcome(codeShutdown)
	}
	// 取消要求は永続化済みのため、Finish が取消として確定する。
	return queue.Outcome{State: queue.Failed}
}

func failedOutcome(code string) queue.Outcome {
	return queue.Outcome{State: queue.Failed, ErrorCode: ptr(code)}
}

// finalize は結果を確定する。コミット結果が不明なら再照会し、終端を確認できなければ障害とする。
// 同じジョブの子は再起動しない。
func (w *Worker) finalize(ctx context.Context, id string, outcome queue.Outcome) error {
	job, err := w.store.Finish(ctx, id, outcome)
	if err != nil {
		var getErr error
		job, getErr = w.store.Get(ctx, id)
		if getErr != nil {
			return fault("finish", errors.Join(err, getErr))
		}
	}
	if !terminal(job.State) {
		return fault("finish", errors.Join(err, errors.New("job is not terminal")))
	}

	attrs := []any{"event", "job_finished", "job_id", job.ID, "state", string(job.State)}
	if job.ErrorCode != nil {
		attrs = append(attrs, "error_code", *job.ErrorCode)
	}
	w.logger.Info("job finished", attrs...)
	return nil
}

func terminal(state queue.State) bool {
	return state == queue.Succeeded || state == queue.Failed || state == queue.Canceled
}

func ptr[T any](v T) *T { return &v }
