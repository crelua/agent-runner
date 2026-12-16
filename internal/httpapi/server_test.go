package httpapi_test

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/crelua/agent-runner/internal/httpapi"
	"github.com/crelua/agent-runner/internal/queue"
)

func TestNewRejectsInvalidOptions(t *testing.T) {
	f := newFixture(t)
	valid := func() httpapi.Options {
		return httpapi.Options{
			Addr: testAddr, Token: testToken,
			Definitions: f.defs, Jobs: &fakeJobs{}, Canceler: &fakeCanceler{},
		}
	}
	cases := map[string]func(*httpapi.Options){
		"localhost": func(o *httpapi.Options) { o.Addr = "localhost:18080" },
		"全アドレス":     func(o *httpapi.Options) { o.Addr = "0.0.0.0:18080" },
		"IPv6":      func(o *httpapi.Options) { o.Addr = "[::1]:18080" },
		"ポートなし":     func(o *httpapi.Options) { o.Addr = "127.0.0.1" },
		"ポート0":      func(o *httpapi.Options) { o.Addr = "127.0.0.1:0" },
		"ポート範囲外":    func(o *httpapi.Options) { o.Addr = "127.0.0.1:65536" },
		"先頭ゼロ":      func(o *httpapi.Options) { o.Addr = "127.0.0.1:08080" },
		"空トークン":     func(o *httpapi.Options) { o.Token = "" },
		"定義なし":      func(o *httpapi.Options) { o.Definitions = nil },
		"キューなし":     func(o *httpapi.Options) { o.Jobs = nil },
		"取消先なし":     func(o *httpapi.Options) { o.Canceler = nil },
	}
	for name, modify := range cases {
		t.Run(name, func(t *testing.T) {
			opts := valid()
			modify(&opts)

			api, err := httpapi.New(opts)

			if err == nil || api != nil {
				t.Fatal("不正な構成が受理された")
			}
			if opts.Token != "" && strings.Contains(err.Error(), opts.Token) {
				t.Fatal("エラーにトークンが含まれた")
			}
		})
	}

	t.Run("ロガー省略", func(t *testing.T) {
		if _, err := httpapi.New(valid()); err != nil {
			t.Fatalf("有効な構成が拒否された: %v", err)
		}
	})
}

func TestNewServerLimits(t *testing.T) {
	e := newEnv(t)

	srv := e.api.NewServer()

	if srv.Addr != testAddr || srv.Handler != e.api {
		t.Fatalf("待受先またはハンドラが不正: %q", srv.Addr)
	}
	if srv.MaxHeaderBytes != 16384 {
		t.Fatalf("MaxHeaderBytes = %d", srv.MaxHeaderBytes)
	}
	if srv.ReadTimeout != 5*time.Second || srv.WriteTimeout != 10*time.Second || srv.IdleTimeout != 30*time.Second {
		t.Fatalf("タイムアウト = read %v / write %v / idle %v", srv.ReadTimeout, srv.WriteTimeout, srv.IdleTimeout)
	}
	if srv.ErrorLog == nil {
		t.Fatal("ErrorLog が構造化ログへ接続されていない")
	}
}

// liveServer は 127.0.0.1 の空きポートで API を実際に待ち受ける。
type liveServer struct {
	addr     string
	token    string
	jobs     *fakeJobs
	canceler *fakeCanceler
}

func startLiveServer(t *testing.T) *liveServer {
	t.Helper()

	f := newFixture(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal("待受を確保できない")
	}
	s := &liveServer{addr: ln.Addr().String(), token: testToken, jobs: &fakeJobs{}, canceler: &fakeCanceler{}}
	s.jobs.get = func(id string) (queue.Job, error) { return queuedJob(id, "review"), nil }
	api, err := httpapi.New(httpapi.Options{
		Addr: s.addr, Token: s.token, Definitions: f.defs, Jobs: s.jobs, Canceler: s.canceler,
		Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		_ = ln.Close()
		t.Fatalf("API を作成できない: %v", err)
	}
	srv := api.NewServer()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ln)
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		<-done
	})
	return s
}

// rawRequest は生の HTTP 要求を送り、応答の状態コードを返す。
func (s *liveServer) rawRequest(t *testing.T, request string) int {
	t.Helper()

	conn, err := net.Dial("tcp", s.addr)
	if err != nil {
		t.Fatal("接続できない")
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatal("送信できない")
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("応答を読めない: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode
}

func TestLiveServerHostHandling(t *testing.T) {
	s := startLiveServer(t)
	auth := "Authorization: Bearer " + s.token + "\r\n"
	cases := []struct {
		name    string
		request string
		status  int
	}{
		{"正当", "GET /jobs/1 HTTP/1.1\r\nHost: " + s.addr + "\r\n" + auth + "Connection: close\r\n\r\n", 200},
		// net/http が解析時に 400 で拒否し、ハンドラは呼ばれない。
		{"Host 欠落（HTTP/1.1）", "GET /jobs/1 HTTP/1.1\r\n" + auth + "Connection: close\r\n\r\n", 400},
		{"Host 重複", "GET /jobs/1 HTTP/1.1\r\nHost: " + s.addr + "\r\nHost: " + s.addr + "\r\n" + auth + "Connection: close\r\n\r\n", 400},
		{"Host 欠落（HTTP/1.0）", "GET /jobs/1 HTTP/1.0\r\n" + auth + "\r\n", 403},
		{"絶対形式 URI の別ホスト", "GET http://evil.example/jobs/1 HTTP/1.1\r\nHost: " + s.addr + "\r\n" + auth + "Connection: close\r\n\r\n", 403},
		{"Host が別名", "GET /jobs/1 HTTP/1.1\r\nHost: localhost\r\n" + auth + "Connection: close\r\n\r\n", 403},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, before := s.jobs.calls()

			status := s.rawRequest(t, tc.request)

			if status != tc.status {
				t.Fatalf("状態 = %d, want %d", status, tc.status)
			}
			_, after := s.jobs.calls()
			if tc.status != 200 && after != before {
				t.Fatal("拒否した要求で照会が呼ばれた")
			}
		})
	}
}

// ヘッダが上限（16 KiB）を明確に超える要求は net/http が 431 で拒否する。
// net/http は上限に解析用の余裕（4096 バイト）を加えるため、余裕を超える大きさで確認する。
func TestLiveServerHeaderLimit(t *testing.T) {
	s := startLiveServer(t)
	request := func(padding int) string {
		return "GET /healthz HTTP/1.1\r\nHost: " + s.addr + "\r\nAuthorization: Bearer " + s.token +
			"\r\nX-Pad: " + strings.Repeat("a", padding) + "\r\nConnection: close\r\n\r\n"
	}

	if status := s.rawRequest(t, request(15<<10)); status != http.StatusOK {
		t.Fatalf("上限内のヘッダで状態 = %d", status)
	}
	if status := s.rawRequest(t, request(24<<10)); status != http.StatusRequestHeaderFieldsTooLarge {
		t.Fatalf("上限超過のヘッダで状態 = %d", status)
	}
}
