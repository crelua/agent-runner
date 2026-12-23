// Package worker は永続キューのジョブを1件ずつ実行する直列ワーカーを提供する（D05）。
//
// ワーカーはDBだけを待機列とし、claim→取消ハンドル公開→永続取消フラグの再確認→現在の定義との
// 照合→直接子の実行→結果確定の順に進む。結果が確定するまで次のジョブをclaimしないため、
// 同時に実行する子は最大1つである。取消操作の所有者もワーカーであり、DBを先に更新してから
// 同じidの実行contextにだけ通知する。結果を確定できない、またはDBの整合を確認できない場合は
// 新規claimを止めて障害として停止し、残ったrunningは再起動時の回収に委ねる。
package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crelua/agent-runner/internal/httpapi"
	"github.com/crelua/agent-runner/internal/jobdef"
	"github.com/crelua/agent-runner/internal/queue"
	"github.com/crelua/agent-runner/internal/runner"
)

// defaultPollInterval は起床通知がない場合に空のキューを再確認する間隔。
const defaultPollInterval = time.Second

var (
	// ErrFault は結果の確定やDBの整合を確認できずにワーカーが障害停止したことを表す。
	// Run がこのエラーを返した場合、呼び出し元は受付を止めて異常終了し、再起動時の回収に委ねる。
	ErrFault = errors.New("worker: 結果を確定できないため停止")
	// ErrUnavailable はワーカーが停止処理中・停止済み・障害停止済みで取消を受け付けないことを表す。
	// httpapi.ErrUnavailable をラップするため、HTTP 層は 503 へ写像する。
	ErrUnavailable = fmt.Errorf("worker: 停止中: %w", httpapi.ErrUnavailable)
)

// Store はワーカーが使う永続キューの操作を表す。返すエラーは入力値を含まない。
// *queue.Queue が満たす。
type Store interface {
	Claim(ctx context.Context) (queue.Job, error)
	Get(ctx context.Context, id string) (queue.Job, error)
	Cancel(ctx context.Context, id string) (queue.Job, queue.CancelDisposition, error)
	Finish(ctx context.Context, id string, outcome queue.Outcome) (queue.Job, error)
}

// Definitions は検証済みジョブ定義を種別名で引く。*jobdef.Set が満たす。
type Definitions interface {
	Lookup(jobType string) (*jobdef.Definition, bool)
}

// Executor は検証済みの起動情報で直接子を一度実行し、回収後の結果を返す。runner.Execute が満たす。
type Executor func(ctx context.Context, inv jobdef.Invocation, id, dataDir string) runner.Result

// Options はワーカーの構成要素を表す。
type Options struct {
	Store       Store
	Definitions Definitions
	// DataDir はジョブログを保存する所有者専用データディレクトリの絶対パス。
	DataDir string
	// Execute は直接子の実行。nil なら runner.Execute を使う。
	Execute Executor
	// PollInterval は起床通知がない場合に空のキューを再確認する間隔。0 なら1秒。
	PollInterval time.Duration
	// Logger はジョブの開始・終了とワーカーの障害・診断を記録する。子の出力や入力値は記録しない。
	// nil なら出力しない。
	Logger *slog.Logger
}

// phase はワーカーの寿命を表す。
type phase int32

const (
	phaseIdle phase = iota
	phaseRunning
	phaseStopping
	phaseStopped
	phaseFaulted
)

// Worker は単一の直列ワーカーを表す。Run は一度だけ呼べ、Cancel と Wake は並行して呼べる。
type Worker struct {
	store        Store
	defs         Definitions
	dataDir      string
	execute      Executor
	pollInterval time.Duration
	logger       *slog.Logger

	phase atomic.Int32
	wake  chan struct{}

	// mu は実行中ジョブの取消ハンドルと、その公開・停止判定の順序を保護する。
	mu      sync.Mutex
	current *execution
}

// New は構成を検証してワーカーを作成する。
func New(opts Options) (*Worker, error) {
	if opts.Store == nil || opts.Definitions == nil {
		return nil, errors.New("worker: 依存先が不足")
	}
	if !filepath.IsAbs(opts.DataDir) {
		return nil, errors.New("worker: データディレクトリが絶対パスでない")
	}
	if opts.PollInterval < 0 {
		return nil, errors.New("worker: 再確認間隔が負")
	}

	w := &Worker{
		store:        opts.Store,
		defs:         opts.Definitions,
		dataDir:      filepath.Clean(opts.DataDir),
		execute:      opts.Execute,
		pollInterval: opts.PollInterval,
		logger:       opts.Logger,
		wake:         make(chan struct{}, 1),
	}
	if w.execute == nil {
		w.execute = runner.Execute
	}
	if w.pollInterval == 0 {
		w.pollInterval = defaultPollInterval
	}
	if w.logger == nil {
		w.logger = slog.New(slog.DiscardHandler)
	}
	return w, nil
}

// Wake は空のキューで待機中のワーカーに再確認を促す。通知が失われても再確認間隔で進行する。
func (w *Worker) Wake() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Run はctxが取り消されるまでジョブを直列に実行する。ctxの取消は停止要求であり、以後の新規claimを
// 止め、実行中の直接子を停止・回収して結果を確定してから nil を返す。結果の確定やDBの整合を確認
// できない場合は直ちにclaimを止め、ErrFault をラップしたエラーを返す。
func (w *Worker) Run(ctx context.Context) error {
	if !w.phase.CompareAndSwap(int32(phaseIdle), int32(phaseRunning)) {
		return errors.New("worker: Run は一度だけ呼べる")
	}
	stop := context.AfterFunc(ctx, w.beginStop)
	defer stop()

	if jobID, err := w.loop(ctx); err != nil {
		w.phase.Store(int32(phaseFaulted))
		attrs := []any{"event", "worker_fault", "cause", err.Error()}
		if jobID != "" {
			attrs = append(attrs, "job_id", jobID)
		}
		w.logger.Error("worker fault", attrs...)
		return err
	}
	w.phase.Store(int32(phaseStopped))
	return nil
}

// loop は障害時に、取得済みなら対象ジョブの ID も返す。
func (w *Worker) loop(ctx context.Context) (string, error) {
	claimBusy := false
	// 停止要求はctxの取消で判定する。停止通知の非同期実行を待たずに新規claimを止めるため。
	for ctx.Err() == nil {
		// 停止要求でclaimが中断されると結果が不明になるため、取消されないcontextで実行する。
		job, err := w.store.Claim(context.WithoutCancel(ctx))
		switch {
		case errors.Is(err, queue.ErrCommit):
			return "", fault("claim", err)
		case err == nil, errors.Is(err, queue.ErrEmpty):
			if claimBusy {
				w.logger.Info("claim resumed", "event", "claim_resumed", "operation", "claim")
				claimBusy = false
			}
			if err == nil {
				if err := w.process(ctx, job); err != nil {
					return job.ID, err
				}
				continue
			}
		case errors.Is(err, queue.ErrBusy):
			if !claimBusy {
				w.logger.Warn("claim deferred", "event", "claim_deferred", "operation", "claim", "cause", err.Error())
				claimBusy = true
			}
		default:
			return "", fault("claim", err)
		}
		w.idle(ctx)
	}
	return "", nil
}

// idle は停止要求・起床通知・再確認間隔のいずれかまで待つ。
func (w *Worker) idle(ctx context.Context) {
	timer := time.NewTimer(w.pollInterval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-w.wake:
	case <-timer.C:
	}
}

// beginStop は停止要求を記録し、実行中ジョブがあれば停止を通知する。ハンドルの公開側は
// 同じロック内でctxの取消を確認するため、公開の前後どちらで停止要求が来ても取りこぼさない。
func (w *Worker) beginStop() {
	w.phase.CompareAndSwap(int32(phaseRunning), int32(phaseStopping))
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.current != nil {
		w.current.cancel(errShutdown)
	}
}

func fault(operation string, err error) error {
	return fmt.Errorf("%w: %s: %w", ErrFault, operation, err)
}
