package main

import (
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// retainedListener は http.Server の停止で受付を終えた後も、待受ソケットを release まで占有する。
//
// Server.Shutdown は listener を Close するが、その時点ではワーカーが直接子を回収して DB を
// 最終化している途中であり得る。ここでポートを手放すと、同じ設定で起動した別インスタンスが
// 待受を占有して DB を開き、まだ終わっていない running を回収してしまう（J-05）。
// そのため Close は Accept を終わらせるだけにとどめ、ソケットの解放は DB を閉じた後の release で行う。
type retainedListener struct {
	net.Listener
	closed   atomic.Bool
	closeErr error
	once     sync.Once
}

func newRetainedListener(ln net.Listener) *retainedListener {
	return &retainedListener{Listener: ln}
}

// deadliner は Accept の待機を解除できる listener を表す。*net.TCPListener が満たす。
type deadliner interface {
	SetDeadline(t time.Time) error
}

// Accept は Close 後に net.ErrClosed を返す。Close と競合して受け付けた接続は直ちに閉じる。
func (l *retainedListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if l.closed.Load() {
		if conn != nil {
			_ = conn.Close()
		}
		return nil, net.ErrClosed
	}
	return conn, err
}

// Close は受付を終えるが、待受ソケットは解放しない。待機中の Accept は期限切れで解除する。
// 期限を設定できない listener では解除のため実際に閉じる。
func (l *retainedListener) Close() error {
	if l.closed.Swap(true) {
		return nil
	}
	if d, ok := l.Listener.(deadliner); ok {
		return d.SetDeadline(time.Unix(1, 0))
	}
	return l.release()
}

// release は待受ソケットを解放する。複数回呼んでもよい。
func (l *retainedListener) release() error {
	l.closed.Store(true)
	l.once.Do(func() {
		if err := l.Listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			l.closeErr = err
		}
	})
	return l.closeErr
}

// limitedListener は枠を確保してから内側の Accept を呼ぶ。満杯時の接続は OS の待受キューに留まる。
type limitedListener struct {
	net.Listener
	slots    chan struct{}
	done     chan struct{}
	once     sync.Once
	closeErr error
}

func newLimitedListener(ln net.Listener, limit int) *limitedListener {
	if limit <= 0 {
		panic("接続数上限は正の整数でなければならない")
	}
	return &limitedListener{
		Listener: ln,
		slots:    make(chan struct{}, limit),
		done:     make(chan struct{}),
	}
}

// Accept は受付に失敗した場合に枠を返す。受付に成功した場合は接続に枠の所有権を渡す。
func (l *limitedListener) Accept() (net.Conn, error) {
	select {
	case l.slots <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	// 枠の取得と停止通知が同時に可能な場合でも、停止後に内側の Accept を始めない。
	if l.isClosed() {
		<-l.slots
		return nil, net.ErrClosed
	}

	conn, err := l.Listener.Accept()
	if l.isClosed() {
		if conn != nil {
			_ = conn.Close()
		}
		<-l.slots
		return nil, net.ErrClosed
	}
	if err != nil {
		<-l.slots
		return nil, err
	}
	return &limitedConn{Conn: conn, slots: l.slots}, nil
}

func (l *limitedListener) isClosed() bool {
	select {
	case <-l.done:
		return true
	default:
		return false
	}
}

// Close は枠待ちを解除してから内側の待受を停止する。実ソケットの解放は retainedListener が管理する。
func (l *limitedListener) Close() error {
	l.once.Do(func() {
		close(l.done)
		l.closeErr = l.Listener.Close()
	})
	return l.closeErr
}

// limitedConn は実接続を閉じ終えてから枠を返す。
// net.Conn のメソッドだけを提供するため、net/http は CloseWrite を使う半閉を行わない。
type limitedConn struct {
	net.Conn
	slots    chan struct{}
	once     sync.Once
	closeErr error
}

// Close は複数回呼ばれても実接続のクローズと枠の返却を一度だけ行う。
func (c *limitedConn) Close() error {
	c.once.Do(func() {
		c.closeErr = c.Conn.Close()
		<-c.slots
	})
	return c.closeErr
}
