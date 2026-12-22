// Package httpapi はローカル HTTP API の公開契約（D06）を提供する。
//
// すべての要求は、JSON の処理や依存先の呼出より先に Host・Origin・Bearer トークンを検証する。
// 新規登録は検証済みの入力に限る。取消はワーカーの取消操作1回に委譲し、
// その結果区分を HTTP 状態へ写像する。応答には入力値・環境・絶対パス・生のエラーを含めない。
package httpapi

import (
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/crelua/agent-runner/internal/jobdef"
	"github.com/crelua/agent-runner/internal/queue"
)

// 待受の制限値（D06）。
const (
	maxHeaderBytes = 16 << 10
	readTimeout    = 5 * time.Second
	writeTimeout   = 10 * time.Second
	idleTimeout    = 30 * time.Second
)

// loopbackHost は待受と Host 検証に使う唯一のホスト。
const loopbackHost = "127.0.0.1"

// Definitions は検証済みジョブ定義を種別名で引く。*jobdef.Set が満たす。
type Definitions interface {
	Lookup(jobType string) (*jobdef.Definition, bool)
}

// Jobs はジョブの投入、再送の照合、照会を永続キューへ委譲する。*queue.Queue が満たす。
type Jobs interface {
	Enqueue(ctx context.Context, input queue.Submission) (queue.EnqueueResult, error)
	MatchSubmission(ctx context.Context, input queue.Submission) (queue.Job, error)
	Get(ctx context.Context, id string) (queue.Job, error)
}

// Canceler は取消操作を所有するワーカーの取消を表す（D05）。
// 戻り値はコミット時のジョブ表現と結果区分（待機取消・実行中要求受理・既終端）、
// または queue.ErrNotFound（不明 id）・一時失敗のエラーとする。
type Canceler interface {
	Cancel(ctx context.Context, id string) (queue.Job, queue.CancelDisposition, error)
}

// ErrUnavailable は依存先が停止中で要求を受け付けられないことを表す。
// 依存先がこのエラーを返した場合、API は 503 を返す。
var ErrUnavailable = errors.New("httpapi: サービス停止中")

// Options は API の構成要素を表す。Token は秘密値のため、Options 全体をログに渡さない。
type Options struct {
	// Addr は待受アドレス（127.0.0.1:<port>）。Host・Origin の照合にも使う。
	Addr string
	// Token はローカル認証の Bearer トークン。空にできない。
	Token       string
	Definitions Definitions
	Jobs        Jobs
	Canceler    Canceler
	// Logger は構造化ログの出力先。nil なら出力しない。
	Logger *slog.Logger
}

// API は認証付きのローカル HTTP API を表す。http.Handler として利用する。
type API struct {
	addr        string
	origin      string
	tokenDigest [sha256.Size]byte
	defs        Definitions
	jobs        Jobs
	canceler    Canceler
	logger      *slog.Logger
	stopped     atomic.Bool
}

// New は構成を検証して API を作成する。エラーには秘密値を含めない。
func New(opts Options) (*API, error) {
	if !isLoopbackAddr(opts.Addr) {
		return nil, errors.New("httpapi: 待受アドレスが不正")
	}
	if opts.Token == "" {
		return nil, errors.New("httpapi: 認証トークンが空")
	}
	if opts.Definitions == nil || opts.Jobs == nil || opts.Canceler == nil {
		return nil, errors.New("httpapi: 依存先が不足")
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &API{
		addr:        opts.Addr,
		origin:      "http://" + opts.Addr,
		tokenDigest: sha256.Sum256([]byte(opts.Token)),
		defs:        opts.Definitions,
		jobs:        opts.Jobs,
		canceler:    opts.Canceler,
		logger:      logger,
	}, nil
}

// isLoopbackAddr は addr が 127.0.0.1 と正規の十進ポート 1..65535 の組であることを確認する。
func isLoopbackAddr(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host != loopbackHost {
		return false
	}
	n, err := strconv.ParseUint(port, 10, 16)
	return err == nil && n != 0 && strconv.FormatUint(n, 10) == port
}

// Stop は以後の認証済み要求すべてに 503 を返すよう切り替える。停止処理や
// ワーカーの障害停止の開始時に呼ぶ。取り消せず、複数回呼んでもよい。
func (a *API) Stop() {
	a.stopped.Store(true)
}

// NewServer は API を処理する http.Server を D06 の制限値で作成する。
// 呼び出し元は待受を占有した net.Listener を Serve に渡し、停止時に Shutdown を呼ぶ。
func (a *API) NewServer() *http.Server {
	return &http.Server{
		Addr:           a.addr,
		Handler:        a,
		MaxHeaderBytes: maxHeaderBytes,
		// ReadTimeout は本文の読取まで含めた上限とする。
		ReadTimeout:  readTimeout,
		WriteTimeout: writeTimeout,
		IdleTimeout:  idleTimeout,
		ErrorLog:     slog.NewLogLogger(a.logger.Handler(), slog.LevelWarn),
	}
}

// ServeHTTP は宛先・Origin・資格情報を順に検証してから経路を解決する。
// 経路の存在は認証後にだけ応答し、未認証の呼出に経路情報を与えない。
func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if code, ok := a.checkCaller(r); !ok {
		a.reject(w, r, code)
		return
	}

	route, ok := resolveRoute(r.URL.EscapedPath())
	if !ok {
		a.writeError(w, r, http.StatusNotFound, codeNotFound)
		return
	}
	if r.Method != route.method {
		w.Header().Set("Allow", route.method)
		a.writeError(w, r, http.StatusMethodNotAllowed, codeMethodNotAllowed)
		return
	}
	if a.stopped.Load() {
		a.writeError(w, r, http.StatusServiceUnavailable, codeUnavailable)
		return
	}

	switch route.kind {
	case routeHealth:
		writeJSON(w, http.StatusOK, healthResponse{Status: "ok"})
	case routeSubmit:
		a.handleSubmit(w, r)
	case routeGet:
		a.handleGet(w, r, route.id)
	case routeCancel:
		a.handleCancel(w, r, route.id)
	}
}
