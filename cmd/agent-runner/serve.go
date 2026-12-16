package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/crelua/agent-runner/internal/config"
	"github.com/crelua/agent-runner/internal/httpapi"
	"github.com/crelua/agent-runner/internal/jobdef"
	"github.com/crelua/agent-runner/internal/queue"
	"github.com/crelua/agent-runner/internal/worker"
)

// drainTimeout は停止時に処理中の HTTP 要求を待つ上限（D07）。
const drainTimeout = 10 * time.Second

// maxConnections は同時に受け付ける HTTP 接続数の上限（REQ-0002 D02）。
const maxConnections = 64

// serve は起動設定・定義検証→待受占有→DB open・running 回収→worker と HTTP 開始の順に組み立て、
// 停止要求またはワーカー障害まで稼働する。戻り値は終了コード。
//
// ログには Config 全体・トークン・入力値・生のエラーを渡さず、イベント名と安全な理由コードだけを出す。
func serve(ctx context.Context, logger *slog.Logger) int {
	svc, ok := start(ctx, logger)
	if !ok {
		return exitFailure
	}
	return svc.wait(ctx)
}

// service は稼働中の構成要素と、その解放順序を所有する。
type service struct {
	logger   *slog.Logger
	listener *retainedListener
	queue    *queue.Queue
	api      *httpapi.API
	server   *http.Server
	inflight *inflight

	stopWorker context.CancelFunc
	workerDone chan error
	serveDone  chan error
}

// start は各構成要素を依存順に用意する。失敗時は取得済みの資源を解放し、false を返す。
func start(ctx context.Context, logger *slog.Logger) (*service, bool) {
	cfg, err := config.Load()
	if err != nil {
		// config のエラー文は不正な環境変数名だけを含む。
		logger.Error("startup failed", "event", "startup_failed", "reason", "invalid_config", "item", err.Error())
		return nil, false
	}
	defs, err := jobdef.Load(cfg.ConfigPath)
	if err != nil {
		// jobdef のエラー文は種別名・項目名・分類だけを含み、パスや値を含まない。
		logger.Error("startup failed", "event", "startup_failed", "reason", "invalid_job_definitions", "detail", err.Error())
		return nil, false
	}

	// 待受を先に占有する。占有できなければ同じ設定の稼働中インスタンスがあり得るため、
	// DB を開かず running を回収しない（J-05）。
	ln, err := listen(ctx, cfg.ListenAddr)
	if err != nil {
		logger.Error("startup failed", "event", "startup_failed", "reason", "listen_failed")
		return nil, false
	}
	q, ok := openQueue(ctx, logger, cfg.DataDir)
	if !ok {
		releaseListener(logger, ln)
		return nil, false
	}

	svc, err := assemble(logger, cfg, defs, ln, q)
	if err != nil {
		logger.Error("startup failed", "event", "startup_failed", "reason", "assemble_failed")
		closeQueue(logger, q)
		releaseListener(logger, ln)
		return nil, false
	}
	svc.run()
	logger.Info("serve started", "event", "serve_started", "addr", cfg.ListenAddr)
	return svc, true
}

func listen(ctx context.Context, addr string) (*retainedListener, error) {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	return newRetainedListener(ln), nil
}

// openQueue は DB を開き、前回の異常終了で残った running を failed/interrupted として回収する。
func openQueue(ctx context.Context, logger *slog.Logger, dataDir string) (*queue.Queue, bool) {
	q, err := queue.Open(ctx, dataDir)
	if err != nil {
		logger.Error("startup failed", "event", "startup_failed", "reason", "queue_open_failed")
		return nil, false
	}
	recovered, err := q.Recover(ctx)
	if err != nil {
		logger.Error("startup failed", "event", "startup_failed", "reason", "recover_failed")
		closeQueue(logger, q)
		return nil, false
	}
	if recovered > 0 {
		logger.Warn("interrupted jobs recovered", "event", "jobs_recovered", "count", recovered)
	}
	return q, true
}

// assemble は回収済みの DB を使うワーカーと API を組み立てる。取消の所有者はワーカーとする（D05）。
func assemble(logger *slog.Logger, cfg config.Config, defs *jobdef.Set, ln *retainedListener, q *queue.Queue) (*service, error) {
	w, err := worker.New(worker.Options{
		Store:       q,
		Definitions: defs,
		DataDir:     cfg.DataDir,
		Logger:      logger,
	})
	if err != nil {
		return nil, err
	}
	api, err := httpapi.New(httpapi.Options{
		Addr:        cfg.ListenAddr,
		Token:       cfg.Token,
		Definitions: defs,
		Jobs:        wakingJobs{Queue: q, worker: w},
		Canceler:    w,
		Logger:      logger,
	})
	if err != nil {
		return nil, err
	}

	server := api.NewServer()
	tracker := &inflight{}
	server.Handler = tracker.wrap(server.Handler)
	workerCtx, stopWorker := context.WithCancel(context.Background())
	svc := &service{
		logger:     logger,
		listener:   ln,
		queue:      q,
		api:        api,
		server:     server,
		inflight:   tracker,
		stopWorker: stopWorker,
		workerDone: make(chan error, 1),
		serveDone:  make(chan error, 1),
	}
	go func() { svc.workerDone <- w.Run(workerCtx) }()
	return svc, nil
}

// run は HTTP の受付を開始する。ワーカーは assemble で開始済み。
func (s *service) run() {
	// retainedListener が内側の TCPListener の期限を設定できるよう、上限は外側に重ねる。
	ln := newLimitedListener(s.listener, maxConnections)
	go func() { s.serveDone <- s.server.Serve(ln) }()
}

// wait は停止要求・ワーカー終了・受付異常のいずれかを待ち、停止処理を行って終了コードを返す。
func (s *service) wait(ctx context.Context) int {
	select {
	case <-ctx.Done():
		s.logger.Info("shutdown requested", "event", "shutdown_requested")
		return s.shutdown(nil, false)
	case err := <-s.workerDone:
		// 障害停止したワーカーは新規 claim を止めている。受付も直ちに止め、残りを再起動時の回収に委ねる。
		s.api.Stop()
		if err == nil {
			err = errors.New("worker: 想定外の終了")
		}
		s.logger.Error("worker stopped unexpectedly", "event", "serve_fault", "reason", "worker_fault")
		return s.shutdown(err, true)
	case err := <-s.serveDone:
		s.api.Stop()
		s.logger.Error("http server stopped unexpectedly", "event", "serve_fault", "reason", "http_serve_failed")
		if err == nil {
			err = errors.New("http: 想定外の終了")
		}
		// drainHTTP が受付ループの終了を同じチャネルで確認するため、受け取った結果を戻す。
		s.serveDone <- err
		return s.shutdown(err, false)
	}
}

// shutdown は受付と claim を閉じ、HTTP の drain とワーカーの終了（直接子の回収・DB 最終化）を
// 待ってから DB と待受を解放する。待受は DB の解放まで占有し続け、停止中の別インスタンスによる
// 回収を防ぐ。fault が非 nil なら非 0 を返す。workerExited はワーカーが既に終了済みかを表す。
func (s *service) shutdown(fault error, workerExited bool) int {
	s.api.Stop()
	s.stopWorker()

	failed := fault != nil
	if !s.drainHTTP() {
		failed = true
	}
	if !workerExited {
		if err := <-s.workerDone; err != nil {
			s.logger.Error("worker stopped with fault", "event", "serve_fault", "reason", "worker_fault")
			failed = true
		}
	}
	// 強制切断後も実行中のハンドラが DB を使い得るため、全ハンドラの終了を待ってから閉じる。
	s.inflight.wait()

	if !closeQueue(s.logger, s.queue) {
		failed = true
	}
	if !releaseListener(s.logger, s.listener) {
		failed = true
	}

	if failed {
		s.logger.Error("serve stopped with failure", "event", "serve_stopped", "result", "failure")
		return exitFailure
	}
	s.logger.Info("serve stopped", "event", "serve_stopped", "result", "ok")
	return exitOK
}

// drainHTTP は処理中の要求を期限付きで待つ。期限を過ぎたら残りの接続を切断する。
// 受付ループの終了も待ち、以後 DB を使うハンドラが新たに始まらないことを保証する。
func (s *service) drainHTTP() bool {
	ctx, cancel := context.WithTimeout(context.Background(), drainTimeout)
	defer cancel()

	ok := true
	if err := s.server.Shutdown(ctx); err != nil {
		s.logger.Warn("http drain timed out", "event", "http_drain_timeout")
		if err := s.server.Close(); err != nil {
			ok = false
		}
	}
	if err := <-s.serveDone; err != nil && !errors.Is(err, http.ErrServerClosed) {
		ok = false
	}
	return ok
}

func closeQueue(logger *slog.Logger, q *queue.Queue) bool {
	if err := q.Close(); err != nil {
		logger.Error("queue close failed", "event", "queue_close_failed")
		return false
	}
	return true
}

func releaseListener(logger *slog.Logger, ln *retainedListener) bool {
	if err := ln.release(); err != nil {
		logger.Error("listener release failed", "event", "listener_release_failed")
		return false
	}
	return true
}

// wakingJobs は投入を永続キューへ委譲し、新規ジョブの作成後に空キューで待機中のワーカーを起こす。
// 通知が失われてもワーカーは再確認間隔で進行するため、起床は遅延短縮だけを目的とする。
type wakingJobs struct {
	*queue.Queue
	worker *worker.Worker
}

func (j wakingJobs) Enqueue(ctx context.Context, input queue.Submission) (queue.EnqueueResult, error) {
	result, err := j.Queue.Enqueue(ctx, input)
	if err == nil && result.Created {
		j.worker.Wake()
	}
	return result, err
}

// inflight は実行中の HTTP ハンドラを数える。Server.Close は実行中のハンドラを待たないため、
// DB を閉じる前に全ハンドラの終了を確認するために使う。
type inflight struct {
	wg sync.WaitGroup
}

func (f *inflight) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.wg.Add(1)
		defer f.wg.Done()
		next.ServeHTTP(w, r)
	})
}

func (f *inflight) wait() {
	f.wg.Wait()
}
