package main

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"
)

type stubListener struct {
	accept func() (net.Conn, error)
	close  func() error
}

func (l stubListener) Accept() (net.Conn, error) { return l.accept() }
func (l stubListener) Close() error              { return l.close() }
func (stubListener) Addr() net.Addr              { return &net.TCPAddr{} }

type acceptResult struct {
	conn net.Conn
	err  error
}

// acceptAsync の呼び出し元は接続を返すか待受を閉じ、受付を解除する。
func acceptAsync(ln net.Listener) <-chan acceptResult {
	result := make(chan acceptResult, 1)
	go func() {
		conn, err := ln.Accept()
		result <- acceptResult{conn: conn, err: err}
	}()
	return result
}

func awaitListenerResult[T any](t *testing.T, result <-chan T) T {
	t.Helper()
	select {
	case value := <-result:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("待受処理が完了しない")
		var zero T
		return zero
	}
}

func acceptTestConnection(t *testing.T, ln net.Listener) net.Conn {
	t.Helper()
	got := awaitListenerResult(t, acceptAsync(ln))
	if got.err != nil || got.conn == nil {
		t.Fatalf("Accept = %v, %v", got.conn, got.err)
	}
	t.Cleanup(func() { _ = got.conn.Close() })
	return got.conn
}

func newTestPipe(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	server, client := net.Pipe()
	t.Cleanup(func() { _ = server.Close() })
	t.Cleanup(func() { _ = client.Close() })
	return server, client
}

func newStubLimitedListener(t *testing.T, accept func() (net.Conn, error)) *limitedListener {
	t.Helper()
	ln := newLimitedListener(stubListener{accept: accept, close: func() error { return nil }}, 1)
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

func newShutdownTestListener(t *testing.T, conn net.Conn) (*limitedListener, <-chan struct{}) {
	t.Helper()
	accepts := make(chan struct{}, 2)
	stopped := make(chan struct{})
	stop := sync.OnceFunc(func() { close(stopped) })
	t.Cleanup(stop)
	retained := newRetainedListener(stubListener{
		accept: func() (net.Conn, error) {
			accepts <- struct{}{}
			if len(accepts) == 1 {
				return conn, nil
			}
			<-stopped
			return nil, net.ErrClosed
		},
		close: func() error {
			stop()
			return nil
		},
	})
	ln := newLimitedListener(retained, 1)
	t.Cleanup(func() { _ = ln.Close() })
	return ln, accepts
}

func sendShutdownTestRequest(t *testing.T, conn net.Conn) {
	t.Helper()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "GET /healthz HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
}

func readShutdownTestResponse(t *testing.T, conn net.Conn) {
	t.Helper()
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("Shutdown 中の HTTP 応答 = %d, want 204", resp.StatusCode)
	}
}
