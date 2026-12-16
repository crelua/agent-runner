package main

import (
	"errors"
	"net"
	"testing"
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
