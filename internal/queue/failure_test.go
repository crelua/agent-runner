package queue

import (
	"database/sql"
	"errors"
	"reflect"
	"testing"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func TestBusyWriterReturnsNoEnqueueResult(t *testing.T) {
	first, dir := newTestQueue(t)
	second := openTestQueue(t, dir)
	job := enqueueTestJob(t, first)
	// 値5000の設定は接続の検証で確認する。ここでは競合を即時に観測する。
	execTestSQL(t, second.db, "PRAGMA busy_timeout = 0")
	tx, err := first.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })

	got, err := second.Enqueue(t.Context(), markedSubmission())
	if got.Created || got.Job.ID != "" || !errors.Is(err, ErrBusy) || !isSQLiteCode(err, sqlite3.SQLITE_BUSY) || errors.Is(err, ErrCommit) {
		t.Fatalf("locked enqueue = %+v, %v", got, err)
	}
	assertQueueErrorMessage(t, err, "enqueue: queue database busy: database is locked (5) (SQLITE_BUSY)")
	if got := getTestJob(t, second, job.ID); !reflect.DeepEqual(got, job) {
		t.Fatalf("WAL read during writer lock = %+v, want %+v", got, job)
	}

	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got := enqueueTestJob(t, second); got.ID != "2" {
		t.Fatalf("next id = %q, want 2", got.ID)
	}
}

func TestRecoverRollsBackOnUpdateFailure(t *testing.T) {
	q, dir := newTestQueue(t)
	first := enqueueTestJob(t, q)
	second := enqueueTestJob(t, q)
	claimTestJob(t, q, first.ID)
	claimTestJob(t, q, second.ID)
	firstBefore := getTestJob(t, q, first.ID)
	secondBefore := getTestJob(t, q, second.ID)
	execTestSQL(t, q.db, `CREATE TRIGGER block_recovery BEFORE UPDATE ON jobs
		WHEN OLD.id = 2 BEGIN SELECT RAISE(FAIL, 'forced second row failure'); END`)

	count, err := q.Recover(t.Context())
	if count != 0 || !isSQLiteCode(err, sqlite3.SQLITE_CONSTRAINT_TRIGGER) || errors.Is(err, ErrCommit) {
		t.Fatalf("recover = %d, %v", count, err)
	}

	q = reopenTestQueue(t, q, dir)
	if firstAfter := getTestJob(t, q, first.ID); !reflect.DeepEqual(firstBefore, firstAfter) {
		t.Fatalf("first row after rollback = %+v, want %+v", firstAfter, firstBefore)
	}
	if secondAfter := getTestJob(t, q, second.ID); !reflect.DeepEqual(secondBefore, secondAfter) {
		t.Fatalf("second row after rollback = %+v, want %+v", secondAfter, secondBefore)
	}
}

func TestFinishDoesNotPublishResultOnSQLiteCommitFailure(t *testing.T) {
	q, dir := newTestQueue(t)
	job := enqueueMatchTestJob(t, q, markedSubmission())
	claimTestJob(t, q, job.ID)
	if _, disposition, err := q.Cancel(t.Context(), job.ID); err != nil || disposition != CancelRequested {
		t.Fatalf("cancel before finish = %v, %v", disposition, err)
	}
	pending := getTestJob(t, q, job.ID)
	// 遅延外部キーにより、UPDATE自体は成功しSQLiteのCOMMITだけが失敗する。
	execTestSQL(t, q.db, `PRAGMA foreign_keys = ON;
		CREATE TABLE test_parent (id INTEGER PRIMARY KEY);
		CREATE TABLE test_child (parent INTEGER REFERENCES test_parent(id) DEFERRABLE INITIALLY DEFERRED);
		CREATE TRIGGER fail_finish_commit AFTER UPDATE OF finished_at ON jobs
		BEGIN INSERT INTO test_child (parent) VALUES (1); END;`)

	got, err := q.Finish(t.Context(), job.ID, Outcome{State: Succeeded})
	if got.ID != "" || !errors.Is(err, ErrCommit) || !isSQLiteCode(err, sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY) {
		t.Fatalf("finish = %+v, %v", got, err)
	}

	assertQueueErrorMessage(t, err, "finish: queue commit not confirmed: constraint failed: FOREIGN KEY constraint failed (787)")
	if got := getTestJob(t, q, job.ID); !reflect.DeepEqual(got, pending) {
		t.Fatalf("read after failed commit = %+v, want %+v", got, pending)
	}
	q = reopenTestQueue(t, q, dir)
	if got := getTestJob(t, q, job.ID); !reflect.DeepEqual(got, pending) {
		t.Fatalf("row after reopen = %+v, want %+v", got, pending)
	}
}

func TestClaimWithLostCommitAcknowledgmentIsNotReclaimed(t *testing.T) {
	q, dir := newTestQueue(t)
	first := enqueueTestJob(t, q)
	second := enqueueTestJob(t, q)
	ackLost := errors.New("forced loss after commit")
	original := q.commit
	q.commit = func(tx *sql.Tx) error {
		if err := original(tx); err != nil {
			return err
		}
		return ackLost
	}

	got, err := q.Claim(t.Context())
	if got.ID != "" || !errors.Is(err, ErrCommit) || !errors.Is(err, ackLost) {
		t.Fatalf("claim with lost acknowledgment = %+v, %v", got, err)
	}

	q = reopenTestQueue(t, q, dir)
	if job := getTestJob(t, q, first.ID); job.State != "running" || job.StartedAt == nil {
		t.Fatalf("committed claim = %+v", job)
	}
	if count, err := q.Recover(t.Context()); count != 1 || err != nil {
		t.Fatalf("recover = %d, %v", count, err)
	}
	claimTestJob(t, q, second.ID)
}

func isSQLiteCode(err error, code int) bool {
	var dbErr *sqlite.Error
	return errors.As(err, &dbErr) && dbErr.Code() == code
}
