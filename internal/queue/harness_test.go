package queue

import (
	"database/sql"
	"runtime"
	"sync"
	"testing"
	"time"
)

func background[T any](t *testing.T, run func() (T, error)) func() (T, error) {
	t.Helper()
	done := make(chan struct{})
	t.Cleanup(func() { await(t, done) })
	var value T
	var err error
	go func() {
		defer close(done)
		value, err = run()
	}()
	return func() (T, error) {
		await(t, done)
		return value, err
	}
}

func pauseNextCommit(t *testing.T, q *Queue) (<-chan struct{}, func()) {
	t.Helper()
	entered := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)

	original := q.commit
	var first sync.Once
	q.commit = func(tx *sql.Tx) error {
		first.Do(func() {
			close(entered)
			select {
			case <-release:
			case <-t.Context().Done():
			}
		})
		return original(tx)
	}
	return entered, unblock
}

func orderedOperations[A, B any](t *testing.T, q *Queue, first func() (A, error), second func() (B, error)) (A, error, B, error) {
	t.Helper()
	entered, release := pauseNextCommit(t, q)
	readFirst := background(t, first)
	await(t, entered)
	waits := q.db.Stats().WaitCount
	readSecond := background(t, second)
	awaitPoolWait(t, q, waits)
	release()

	a, errA := readFirst()
	b, errB := readSecond()
	return a, errA, b, errB
}

func await(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
		t.Fatal("timed out waiting for queue operation")
	}
}

func awaitPoolWait(t *testing.T, q *Queue, baseline int64) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for q.db.Stats().WaitCount <= baseline {
		select {
		case <-timer.C:
			t.Fatal("second operation did not wait for the queue connection")
		default:
			runtime.Gosched()
		}
	}
}
