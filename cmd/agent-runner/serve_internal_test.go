package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crelua/agent-runner/internal/httpapi"
	"github.com/crelua/agent-runner/internal/jobdef"
	"github.com/crelua/agent-runner/internal/queue"
	"github.com/crelua/agent-runner/internal/worker"
)

const internalToken = "internal-secret-token"

// stubCanceler は取消を呼ばれない前提の依存先。
type stubCanceler struct{}

func (stubCanceler) Cancel(context.Context, string) (queue.Job, queue.CancelDisposition, error) {
	return queue.Job{}, 0, httpapi.ErrUnavailable
}

// stubDefinitions は種別を持たない定義集合。
type stubDefinitions struct{}

func (stubDefinitions) Lookup(string) (*jobdef.Definition, bool) { return nil, false }

// syncBuffer はログ出力を並行に読めるよう保護する。
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// newFaultService は実 DB・実 API・実待受で service を組み立て、ワーカーの終了だけをテストが与える。
func newFaultService(t *testing.T, logs *syncBuffer) (*service, *queue.Queue) {
	t.Helper()
	q, err := queue.Open(t.Context(), filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Close() })
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := newRetainedListener(inner)
	t.Cleanup(func() { _ = ln.release() })

	logger := slog.New(slog.NewJSONHandler(logs, nil))
	api, err := httpapi.New(httpapi.Options{
		Addr:        ln.Addr().String(),
		Token:       internalToken,
		Definitions: stubDefinitions{},
		Jobs:        q,
		Canceler:    stubCanceler{},
		Logger:      logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	tracker := &inflight{}
	server := api.NewServer()
	server.Handler = tracker.wrap(server.Handler)
	svc := &service{
		logger:     logger,
		listener:   ln,
		queue:      q,
		api:        api,
		server:     server,
		inflight:   tracker,
		stopWorker: func() {},
		workerDone: make(chan error, 1),
		serveDone:  make(chan error, 1),
	}
	svc.run()
	return svc, q
}

func TestWaitStopsAcceptingAndFailsOnWorkerFault(t *testing.T) {
	logs := &syncBuffer{}
	svc, q := newFaultService(t, logs)
	addr := svc.listener.Addr().String()

	svc.workerDone <- fmt.Errorf("%w: finish: 模擬", worker.ErrFault)
	code := svc.wait(t.Context())

	if code != exitFailure {
		t.Fatalf("終了コード = %d, want %d", code, exitFailure)
	}
	req := httptest.NewRequest(http.MethodGet, "http://"+addr+"/healthz", nil)
	req.Header.Set("Authorization", "Bearer "+internalToken)
	rec := httptest.NewRecorder()
	svc.api.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("障害停止後の healthz = %d, want 503", rec.Code)
	}
	if _, err := q.Get(context.Background(), "1"); err == nil || strings.Contains(err.Error(), "not found") {
		t.Fatalf("障害停止後に DB が閉じられていない: %v", err)
	}
	if other, err := net.Listen("tcp", addr); err != nil {
		t.Fatalf("障害停止後に待受が解放されていない: %v", err)
	} else {
		_ = other.Close()
	}
	assertFaultLogged(t, logs.String())
}

func assertFaultLogged(t *testing.T, text string) {
	t.Helper()
	if strings.Contains(text, internalToken) {
		t.Fatalf("ログに認証トークンが含まれる:\n%s", text)
	}
	var fault, stopped bool
	for line := range strings.Lines(text) {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("構造化されていないログ行: %s", line)
		}
		switch {
		case event["event"] == "serve_fault" && event["reason"] == "worker_fault":
			fault = true
		case event["event"] == "serve_stopped" && event["result"] == "failure":
			stopped = true
		}
	}
	if !fault || !stopped {
		t.Fatalf("障害停止のログがない:\n%s", text)
	}
}

func TestServiceKeepsPortUntilListenerRelease(t *testing.T) {
	tests := []struct {
		name string
		stop func(*http.Server, context.Context) error
	}{
		{name: "Shutdown", stop: (*http.Server).Shutdown},
		{name: "Close", stop: func(server *http.Server, _ context.Context) error {
			return server.Close()
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ln := newTestListener(t)
			addr := ln.Addr().String()
			serving := make(chan struct{})
			svc := &service{
				listener: ln,
				server: &http.Server{BaseContext: func(net.Listener) context.Context {
					close(serving)
					return t.Context()
				}},
				serveDone: make(chan error, 1),
			}
			svc.run()
			// Serve で待受が登録された後に停止を始める。
			awaitListenerResult(t, serving)

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			stopped := make(chan error, 1)
			go func() { stopped <- tt.stop(svc.server, ctx) }()
			if err := awaitListenerResult(t, stopped); err != nil {
				t.Fatalf("HTTP 停止: %v", err)
			}
			if err := awaitListenerResult(t, svc.serveDone); !errors.Is(err, http.ErrServerClosed) {
				t.Fatalf("Serve = %v, want http.ErrServerClosed", err)
			}

			if other, err := net.Listen("tcp", addr); err == nil {
				_ = other.Close()
				t.Fatal("HTTP 停止後、release 前に再 bind できた")
			}
			if err := svc.listener.release(); err != nil {
				t.Fatal(err)
			}
			other, err := net.Listen("tcp", addr)
			if err != nil {
				t.Fatalf("release 後に再 bind できない: %v", err)
			}
			t.Cleanup(func() { _ = other.Close() })
		})
	}
}

func TestShutdownDrainsActiveRequestWithFullConnectionLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		serverConn, clientConn := newTestPipe(t)
		ln, accepts := newShutdownTestListener(t, serverConn)
		entered := make(chan struct{})
		finish := make(chan struct{})
		release := sync.OnceFunc(func() { close(finish) })
		t.Cleanup(release)
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			close(entered)
			<-finish
			w.WriteHeader(http.StatusNoContent)
		})}
		serveDone := make(chan error, 1)
		go func() { serveDone <- server.Serve(ln) }()
		sendShutdownTestRequest(t, clientConn)
		awaitListenerResult(t, entered)

		// ハンドラが接続を保持したまま Serve が次の Accept に入り、枠待ちすることを確認する。
		synctest.Wait()
		if got := len(accepts); got != 1 {
			t.Fatalf("満杯時の内側 Accept 呼び出し数 = %d, want 1", got)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		shutdownDone := make(chan error, 1)
		go func() { shutdownDone <- server.Shutdown(ctx) }()
		if err := awaitListenerResult(t, serveDone); !errors.Is(err, http.ErrServerClosed) {
			t.Fatalf("満杯での Shutdown 後の Serve = %v", err)
		}
		synctest.Wait()
		select {
		case err := <-shutdownDone:
			t.Fatalf("実行中の要求を待たず Shutdown が終了: %v", err)
		default:
		}
		release()
		readShutdownTestResponse(t, clientConn)
		if err := awaitListenerResult(t, shutdownDone); err != nil {
			t.Fatalf("満杯での Shutdown = %v", err)
		}
	})
}

func TestWaitLogsHTTPServeFaultOnce(t *testing.T) {
	tests := []struct {
		name      string
		serveErr  error
		wantCause string
	}{
		{
			name:      "明示的なエラー",
			serveErr:  errors.New("accept failed: simulated"),
			wantCause: "accept failed: simulated",
		},
		{
			name:      "nil エラーによる想定外の終了",
			serveErr:  nil,
			wantCause: "http: 想定外の終了",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := &syncBuffer{}
			svc, _ := newFaultService(t, logs)
			svc.stopWorker = func() {
				svc.workerDone <- nil
			}

			svc.serveDone <- tt.serveErr
			code := svc.wait(t.Context())

			if code != exitFailure {
				t.Fatalf("終了コード = %d, want %d", code, exitFailure)
			}
			events := decodeLogLines(t, logs.String())
			var count int
			for _, ev := range events {
				if ev["event"] == "serve_fault" && ev["reason"] == "http_serve_failed" {
					count++
					if ev["cause"] != tt.wantCause {
						t.Fatalf("http_serve_failed cause = %v, want %q", ev["cause"], tt.wantCause)
					}
				}
			}
			if count != 1 {
				t.Fatalf("http_serve_failed 記録回数 = %d, want 1\n%s", count, logs.String())
			}
		})
	}
}

func TestShutdownLogsServeFailureOnce(t *testing.T) {
	logs := &syncBuffer{}
	svc, _ := newFaultService(t, logs)
	ctx, cancel := context.WithCancel(t.Context())
	svc.shutdownHTTPHook = func(ctx context.Context) error {
		if err := svc.server.Shutdown(ctx); err != nil {
			return err
		}
		if err := <-svc.serveDone; err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		svc.serveDone <- errors.New("serve loop broken")
		return nil
	}
	svc.workerDone <- nil

	cancel()
	code := svc.wait(ctx)

	if code != exitFailure {
		t.Fatalf("終了コード = %d, want %d", code, exitFailure)
	}
	events := decodeLogLines(t, logs.String())
	var count int
	for _, ev := range events {
		if ev["event"] == "serve_fault" && ev["reason"] == "http_serve_failed" {
			count++
			if ev["cause"] != "serve loop broken" {
				t.Fatalf("http_serve_failed cause = %v, want %q", ev["cause"], "serve loop broken")
			}
		}
	}
	if count != 1 {
		t.Fatalf("http_serve_failed 記録回数 = %d, want 1\n%s", count, logs.String())
	}
}

func TestShutdownLogsCloseFailuresWithCause(t *testing.T) {
	tests := []struct {
		name      string
		setup     func(svc *service)
		wantEvent string
		wantCause string
	}{
		{
			name: "HTTP切断の失敗",
			setup: func(svc *service) {
				svc.shutdownHTTPHook = func(context.Context) error {
					return context.DeadlineExceeded
				}
				svc.closeHTTPHook = func() error {
					_ = svc.server.Close()
					return errors.New("simulated http close error")
				}
			},
			wantEvent: "http_close_failed",
			wantCause: "simulated http close error",
		},
		{
			name: "DB終了の失敗",
			setup: func(svc *service) {
				svc.closeQueueHook = func() error {
					return errors.New("simulated queue close error")
				}
			},
			wantEvent: "queue_close_failed",
			wantCause: "simulated queue close error",
		},
		{
			name: "待受解放の失敗",
			setup: func(svc *service) {
				svc.releaseListenerHook = func() error {
					return errors.New("simulated listener release error")
				}
			},
			wantEvent: "listener_release_failed",
			wantCause: "simulated listener release error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := &syncBuffer{}
			svc, _ := newFaultService(t, logs)
			tt.setup(svc)
			ctx, cancel := context.WithCancel(t.Context())
			svc.workerDone <- nil

			cancel()
			code := svc.wait(ctx)

			if code != exitFailure {
				t.Fatalf("終了コード = %d, want %d", code, exitFailure)
			}
			events := decodeLogLines(t, logs.String())
			var matched int
			var stopped bool
			for _, ev := range events {
				if ev["event"] == tt.wantEvent {
					matched++
					if ev["cause"] != tt.wantCause {
						t.Fatalf("%s cause = %v, want %q", tt.wantEvent, ev["cause"], tt.wantCause)
					}
				}
				if ev["event"] == "serve_stopped" && ev["result"] == "failure" {
					stopped = true
				}
			}
			if matched != 1 || !stopped {
				t.Fatalf("%s の記録不足 (matched=%d, stopped=%t):\n%s", tt.wantEvent, matched, stopped, logs.String())
			}
		})
	}
}

func decodeLogLines(t *testing.T, text string) []map[string]any {
	t.Helper()
	if strings.Contains(text, internalToken) {
		t.Fatalf("ログに認証トークンが含まれる:\n%s", text)
	}
	var events []map[string]any
	for line := range strings.Lines(text) {
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("構造化されていないログ行: %s", line)
		}
		events = append(events, event)
	}
	return events
}
