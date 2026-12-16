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
