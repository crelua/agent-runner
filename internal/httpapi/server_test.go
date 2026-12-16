package httpapi_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"syscall"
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

// dialLive は待受へ接続し、テストが待ち続けないよう読み書きの期限 timeout を設定する。
func (s *liveServer) dialLive(t *testing.T, timeout time.Duration) (net.Conn, *bufio.Reader) {
	t.Helper()

	conn, err := net.Dial("tcp", s.addr)
	if err != nil {
		t.Fatal("接続できない")
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		t.Fatal(err)
	}
	return conn, bufio.NewReader(conn)
}

// sendAndRead は同じ接続へ要求を 1 件送り、応答を本文まで読み切って返す。
func sendAndRead(t *testing.T, conn net.Conn, reader *bufio.Reader, request string) *http.Response {
	t.Helper()

	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatalf("送信できない: %v", err)
	}
	resp, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatalf("応答を読めない: %v", err)
	}
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatalf("応答本文を読めない: %v", err)
	}
	_ = resp.Body.Close()
	return resp
}

// keepAliveGet は Connection ヘッダを付けない（HTTP/1.1 既定で Keep-Alive の）正当な照会要求を返す。
func (s *liveServer) keepAliveGet() string {
	return "GET /jobs/1 HTTP/1.1\r\nHost: " + s.addr + "\r\nAuthorization: Bearer " + s.token + "\r\n\r\n"
}

// 401/403 の拒否応答を受けた接続は切断され、同じ接続で送った 2 件目の要求は処理されない。
func TestLiveServerRejectClosesConnection(t *testing.T) {
	s := startLiveServer(t)
	auth := "Authorization: Bearer " + s.token + "\r\n"
	cases := []struct {
		name    string
		request string
		status  int
	}{
		{"Host 不一致", "GET /jobs/1 HTTP/1.1\r\nHost: localhost\r\n" + auth + "\r\n", 403},
		{"Origin 不一致", "GET /jobs/1 HTTP/1.1\r\nHost: " + s.addr + "\r\nOrigin: http://evil.example\r\n" + auth + "\r\n", 403},
		{"Authorization 欠落", "GET /jobs/1 HTTP/1.1\r\nHost: " + s.addr + "\r\n\r\n", 401},
		{"Authorization 誤り", "GET /jobs/1 HTTP/1.1\r\nHost: " + s.addr + "\r\nAuthorization: Bearer wrong-token\r\n\r\n", 401},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conn, reader := s.dialLive(t, 5*time.Second)
			_, before := s.jobs.calls()

			resp := sendAndRead(t, conn, reader, tc.request)

			if resp.StatusCode != tc.status {
				t.Fatalf("状態 = %d, want %d", resp.StatusCode, tc.status)
			}
			// http.ReadResponse は Connection: close を解析して Close に反映し、ヘッダからは除く。
			if !resp.Close {
				t.Fatal("拒否応答が Connection: close を示さない")
			}
			assertSecondRequestNotServed(t, conn, reader, s.keepAliveGet())
			if _, after := s.jobs.calls(); after != before {
				t.Fatalf("切断後の要求で照会が %d 回呼ばれた", after-before)
			}
		})
	}
}

// 未読の本文を宣言した未認証要求にも、本文の到着を待たずに 401 を返し、同じ接続で
// 送った 2 件目の要求は処理されない（本文の一部として扱われる）。
//
// Connection: close がない場合、net/http は応答ヘッダを書く前に未読本文（256 KiB 未満）を
// 読み捨てようとし、本文が届かなければ ReadTimeout（5 秒）まで応答しない。1 件目の応答は
// ReadTimeout より短い期限で読み、応答前の読み捨て待ちがないことを区別する。
//
// 一方 Go 1.27 の net/http は Connection: close の応答後も、接続を閉じる前に未読本文を
// 最大 256 KiB まで読み捨てる（ReadTimeout が上限）。このため切断の確認は ReadTimeout より
// 長い期限で行う。期限切れは ReadTimeout を超えて接続が維持されたことを意味する。
func TestLiveServerRejectWithUnreadBodyClosesConnection(t *testing.T) {
	s := startLiveServer(t)
	conn, reader := s.dialLive(t, 2*time.Second)
	_, before := s.jobs.calls()
	request := "POST /jobs HTTP/1.1\r\nHost: " + s.addr +
		"\r\nContent-Type: application/json\r\nContent-Length: 65536\r\n\r\n"

	resp := sendAndRead(t, conn, reader, request)
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}

	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("状態 = %d", resp.StatusCode)
	}
	if !resp.Close {
		t.Fatal("拒否応答が Connection: close を示さない")
	}
	assertSecondRequestNotServed(t, conn, reader, s.keepAliveGet())
	if _, after := s.jobs.calls(); after != before {
		t.Fatalf("切断後の要求で照会が %d 回呼ばれた", after-before)
	}
}

// assertSecondRequestNotServed は同じ接続へ送った 2 件目の要求に応答がなく、
// 接続が閉じられている（EOF または切断エラー）ことを確認する。期限切れは接続が
// 維持されたことを意味するため失敗とする。
func assertSecondRequestNotServed(t *testing.T, conn net.Conn, reader *bufio.Reader, request string) {
	t.Helper()

	// サーバーが先に閉じていれば書込み自体が失敗することもあり、どちらでもよい。
	_, _ = io.WriteString(conn, request)
	resp, err := http.ReadResponse(reader, nil)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatalf("切断されるべき接続で 2 件目に応答があった: 状態 %d", resp.StatusCode)
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		t.Fatal("拒否後も接続が維持された（読取期限切れ）")
	}
	if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, syscall.ECONNRESET) {
		t.Fatalf("想定外の読取結果: %v", err)
	}
}

// 認証済み要求への応答（成功・認証後のエラー）では接続が維持され、同じ接続で 2 件目を処理する。
// 拒否時の切断検証が接続の再利用を区別できることの対照でもある。
func TestLiveServerAuthenticatedKeepsConnection(t *testing.T) {
	s := startLiveServer(t)
	auth := "Authorization: Bearer " + s.token + "\r\n"
	cases := []struct {
		name    string
		request string
		status  int
	}{
		{"200 照会", s.keepAliveGet(), 200},
		{"404 未知の経路", "GET /unknown HTTP/1.1\r\nHost: " + s.addr + "\r\n" + auth + "\r\n", 404},
		{"405 メソッド不一致", "POST /healthz HTTP/1.1\r\nHost: " + s.addr + "\r\n" + auth + "Content-Length: 0\r\n\r\n", 405},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conn, reader := s.dialLive(t, 5*time.Second)

			first := sendAndRead(t, conn, reader, tc.request)
			_, before := s.jobs.calls()
			second := sendAndRead(t, conn, reader, s.keepAliveGet())

			if first.StatusCode != tc.status {
				t.Fatalf("1 件目の状態 = %d, want %d", first.StatusCode, tc.status)
			}
			if first.Close {
				t.Fatal("認証済み応答が Connection: close を示した")
			}
			if second.StatusCode != http.StatusOK {
				t.Fatalf("2 件目の状態 = %d", second.StatusCode)
			}
			if _, after := s.jobs.calls(); after != before+1 {
				t.Fatalf("2 件目の照会回数 = %d, want 1", after-before)
			}
		})
	}
}
