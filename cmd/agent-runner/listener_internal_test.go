package main

import (
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func newTestListener(t *testing.T) *retainedListener {
	t.Helper()
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := newRetainedListener(inner)
	t.Cleanup(func() { _ = ln.release() })
	return ln
}

func TestRetainedListenerCloseUnblocksAcceptButKeepsPort(t *testing.T) {
	ln := newTestListener(t)
	accepted := make(chan error, 1)
	started := make(chan struct{})
	go func() {
		close(started)
		_, err := ln.Accept()
		accepted <- err
	}()
	<-started

	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-accepted:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("Close 後の Accept = %v, want net.ErrClosed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close で Accept が解除されない")
	}
	if other, err := net.Listen("tcp", ln.Addr().String()); err == nil {
		_ = other.Close()
		t.Fatal("Close 後に待受が解放された")
	}
}

func TestRetainedListenerReleaseFreesPort(t *testing.T) {
	ln := newTestListener(t)
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}

	if err := ln.release(); err != nil {
		t.Fatal(err)
	}
	if err := ln.release(); err != nil {
		t.Fatalf("2回目の release = %v", err)
	}

	other, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("release 後も待受が解放されない: %v", err)
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestLimitedListenerWaitsForConnectionClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls int
		ln := newStubLimitedListener(t, func() (net.Conn, error) {
			calls++
			conn, _ := newTestPipe(t)
			return conn, nil
		})
		first := acceptTestConnection(t, ln)

		next := acceptAsync(ln)
		synctest.Wait()
		if calls != 1 {
			t.Fatalf("上限到達時の内側 Accept 呼び出し数 = %d, want 1", calls)
		}

		if err := first.Close(); err != nil {
			t.Fatal(err)
		}
		got := awaitListenerResult(t, next)
		if got.err != nil || got.conn == nil {
			t.Fatalf("枠解放後の Accept = %v, %v", got.conn, got.err)
		}
		t.Cleanup(func() { _ = got.conn.Close() })
	})
}

func TestLimitedConnDoubleCloseKeepsOccupiedSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls int
		ln := newStubLimitedListener(t, func() (net.Conn, error) {
			calls++
			conn, _ := newTestPipe(t)
			return conn, nil
		})
		first := acceptTestConnection(t, ln)
		if err := first.Close(); err != nil {
			t.Fatal(err)
		}
		_ = acceptTestConnection(t, ln)

		secondClose := make(chan error, 1)
		go func() { secondClose <- first.Close() }()
		if err := awaitListenerResult(t, secondClose); err != nil {
			t.Fatalf("2 回目の Close = %v", err)
		}
		next := acceptAsync(ln)
		synctest.Wait()
		if calls != 2 {
			t.Fatalf("二重 Close 後の内側 Accept 呼び出し数 = %d, want 2", calls)
		}
		if err := ln.Close(); err != nil {
			t.Fatal(err)
		}
		if got := awaitListenerResult(t, next); !errors.Is(got.err, net.ErrClosed) || got.conn != nil {
			t.Fatalf("満杯時の Close 後の Accept = %v, %v", got.conn, got.err)
		}
	})
}

func TestLimitedListenerReturnsSlotOnAcceptError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		want := errors.New("模擬 Accept エラー")
		nextErr := want
		ln := newStubLimitedListener(t, func() (net.Conn, error) {
			if err := nextErr; err != nil {
				nextErr = nil
				return nil, err
			}
			conn, _ := newTestPipe(t)
			return conn, nil
		})

		if got := awaitListenerResult(t, acceptAsync(ln)); !errors.Is(got.err, want) || got.conn != nil {
			t.Fatalf("内側が失敗したときの Accept = %v, %v", got.conn, got.err)
		}
		_ = acceptTestConnection(t, ln)
	})
}

func TestLimitedListenerDiscardsConnectionAcceptedDuringClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, client := newTestPipe(t)
		if err := client.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		entered := make(chan struct{}, 1)
		returnConn := make(chan struct{})
		proceed := sync.OnceFunc(func() { close(returnConn) })
		t.Cleanup(proceed)

		var closeCalls int
		ln := newLimitedListener(stubListener{
			accept: func() (net.Conn, error) {
				entered <- struct{}{}
				<-returnConn
				return server, nil
			},
			close: func() error {
				closeCalls++
				proceed()
				return nil
			},
		}, 1)
		t.Cleanup(func() { _ = ln.Close() })

		result := acceptAsync(ln)
		awaitListenerResult(t, entered)
		if err := ln.Close(); err != nil {
			t.Fatal(err)
		}

		if got := awaitListenerResult(t, result); !errors.Is(got.err, net.ErrClosed) || got.conn != nil {
			t.Fatalf("Close と競合した Accept = %v, %v", got.conn, got.err)
		}
		assertDiscardedConnection(t, client, ln)

		if err := ln.Close(); err != nil || closeCalls != 1 {
			t.Fatalf("2 回目の Close = %v、内側 Close 呼び出し数 = %d", err, closeCalls)
		}
		if got := awaitListenerResult(t, acceptAsync(ln)); !errors.Is(got.err, net.ErrClosed) || got.conn != nil {
			t.Fatalf("Close 完了後の Accept = %v, %v", got.conn, got.err)
		}
		if len(entered) != 0 {
			t.Fatal("Close 完了後に内側の Accept が呼ばれた")
		}
	})
}

func assertDiscardedConnection(t *testing.T, peer net.Conn, ln *limitedListener) {
	t.Helper()
	var buf [1]byte
	if _, err := peer.Read(buf[:]); !errors.Is(err, io.EOF) {
		t.Fatalf("Close と競合した接続の相手側 Read = %v, want EOF", err)
	}
	if occupied := len(ln.slots); occupied != 0 {
		t.Fatalf("Close と競合した接続の破棄後の使用枠 = %d, want 0", occupied)
	}
}

func TestLimitedListenerKeepsPortUntilRetainedListenerRelease(t *testing.T) {
	retained := newTestListener(t)
	ln := newLimitedListener(retained, 1)
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if other, err := net.Listen("tcp", addr); err == nil {
		_ = other.Close()
		t.Fatal("上限ラッパーの Close が待受ポートを解放した")
	}

	if err := retained.release(); err != nil {
		t.Fatal(err)
	}
	other, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("release 後に再 bind できない: %v", err)
	}
	t.Cleanup(func() { _ = other.Close() })
}

func TestLimitedListenerRejectsNonPositiveLimit(t *testing.T) {
	tests := []struct {
		name  string
		limit int
	}{
		{name: "zero", limit: 0},
		{name: "negative", limit: -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("正でない上限が受理された")
				}
			}()
			_ = newLimitedListener(stubListener{}, tt.limit)
		})
	}
}
