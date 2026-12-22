package queue

import (
	"database/sql"
	"errors"
	"net/url"
	"path/filepath"
	"reflect"
	"testing"

	sqlite3 "modernc.org/sqlite/lib"
)

func TestMatchSubmissionReturnsCurrentJob(t *testing.T) {
	q, _ := newTestQueue(t)
	key := "retry"
	input := Submission{Type: "build", Params: map[string]string{"b": "2", "a": "1"}, WorkDir: "src", DefinitionDigest: "original", IdempotencyKey: &key}
	initial := enqueueMatchTestJob(t, q, input)
	input.Params = map[string]string{"a": "1", "b": "2"}
	input.DefinitionDigest = "changed"

	for _, state := range []State{"queued", "running", "succeeded"} {
		switch state {
		case "running":
			claimTestJob(t, q, initial.ID)
		case "succeeded":
			if _, err := q.Finish(t.Context(), initial.ID, Outcome{State: Succeeded}); err != nil {
				t.Fatal(err)
			}
		}
		t.Run(string(state), func(t *testing.T) {
			before := getTestJob(t, q, initial.ID)

			got, err := q.MatchSubmission(t.Context(), input)

			if err != nil || got.State != state || !reflect.DeepEqual(got, before) {
				t.Fatalf("match in %s = %+v, %v; want %+v", state, got, err, before)
			}
			assertOnlyJobUnchanged(t, q, before)
		})
	}
}

func TestMatchSubmissionConflictsOnEachPayloadField(t *testing.T) {
	q, _ := newTestQueue(t)
	key := "retry"
	input := Submission{Type: "build", Params: map[string]string{"arg": "one"}, WorkDir: "src", IdempotencyKey: &key}
	before := enqueueMatchTestJob(t, q, input)

	for _, tc := range []struct {
		name  string
		input Submission
	}{
		{"type", Submission{Type: "test", Params: input.Params, WorkDir: "src", IdempotencyKey: &key}},
		{"params", Submission{Type: "build", Params: map[string]string{"arg": "two"}, WorkDir: "src", IdempotencyKey: &key}},
		{"workDir", Submission{Type: "build", Params: input.Params, WorkDir: "other", IdempotencyKey: &key}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := q.MatchSubmission(t.Context(), tc.input)

			var conflict *IdempotencyConflict
			if !reflect.DeepEqual(got, Job{}) || !errors.As(err, &conflict) || conflict.ExistingID != before.ID {
				t.Fatalf("match = %+v, %v; want conflict with ID %s", got, err, before.ID)
			}
			assertOnlyJobUnchanged(t, q, before)
		})
	}
}

func TestMatchSubmissionRequiresExistingKey(t *testing.T) {
	q, _ := newTestQueue(t)
	key, unused, empty := "retry", "unused", ""
	input := Submission{Type: "build", WorkDir: "src", IdempotencyKey: &key}
	before := enqueueMatchTestJob(t, q, input)

	for _, tc := range []struct {
		name string
		key  *string
		want error
	}{
		{"unused", &unused, ErrNotFound},
		{"empty", &empty, ErrEmptyKey},
		{"missing", nil, ErrEmptyKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input.IdempotencyKey = tc.key

			got, err := q.MatchSubmission(t.Context(), input)

			if !reflect.DeepEqual(got, Job{}) || !errors.Is(err, tc.want) {
				t.Fatalf("match = %+v, %v; want %v", got, err, tc.want)
			}
			assertOnlyJobUnchanged(t, q, before)
		})
	}
}

func TestMatchSubmissionReadsDuringWALWriterLock(t *testing.T) {
	writer, dir := newTestQueue(t)
	reader := openTestQueue(t, dir)
	key := "retry"
	input := Submission{Type: "build", WorkDir: "src", IdempotencyKey: &key}
	before := enqueueMatchTestJob(t, writer, input)
	execTestSQL(t, reader.db, "PRAGMA busy_timeout = 0")
	tx, err := writer.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })

	got, err := reader.MatchSubmission(t.Context(), input)

	if err != nil || !reflect.DeepEqual(got, before) {
		t.Fatalf("match during writer lock = %+v, %v; want %+v", got, err, before)
	}
	assertOnlyJobUnchanged(t, reader, before)
}

func TestMatchSubmissionReportsBusyRead(t *testing.T) {
	q, dir := newTestQueue(t)
	key := "retry"
	input := Submission{Type: "build", WorkDir: "src", IdempotencyKey: &key}
	before := enqueueMatchTestJob(t, q, input)
	// WAL の書き込みロックでは読めるため、テスト DB を DELETE モードに切り替えて排他ロックを取る。
	if mode := queryTestValue[string](t, q.db, "PRAGMA journal_mode=DELETE"); mode != "delete" {
		t.Fatalf("journal mode = %q, want delete", mode)
	}
	execTestSQL(t, q.db, "PRAGMA busy_timeout = 0")
	uri := url.URL{Scheme: "file", Path: filepath.Join(dir, "queue.db"), RawQuery: "_txlock=exclusive"}
	locker, err := sql.Open("sqlite", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = locker.Close() })
	tx, err := locker.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	if _, err := q.Get(t.Context(), before.ID); !errors.Is(err, ErrBusy) {
		t.Fatalf("locked get = %v, want ErrBusy", err)
	}

	got, err := q.MatchSubmission(t.Context(), input)

	if !reflect.DeepEqual(got, Job{}) || !errors.Is(err, ErrBusy) || errors.Is(err, ErrCommit) || errors.Is(err, ErrNotFound) {
		t.Fatalf("locked match = %+v, %v; want ErrBusy", got, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	assertOnlyJobUnchanged(t, q, before)
}

func TestMatchSubmissionRequiresConfirmedCommit(t *testing.T) {
	q, _ := newTestQueue(t)
	key := "retry"
	input := Submission{Type: "build", WorkDir: "src", IdempotencyKey: &key}
	before := enqueueMatchTestJob(t, q, input)
	original := q.commit
	ackLost := errors.New("forced loss after commit")
	q.commit = func(tx *sql.Tx) error {
		if err := original(tx); err != nil {
			return err
		}
		return ackLost
	}

	for _, tc := range []struct {
		name    string
		workDir string
	}{
		{"matching", "src"},
		{"conflicting", "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input.WorkDir = tc.workDir

			got, err := q.MatchSubmission(t.Context(), input)

			var conflict *IdempotencyConflict
			if !reflect.DeepEqual(got, Job{}) || !errors.Is(err, ErrCommit) || !errors.Is(err, ackLost) || errors.Is(err, ErrNotFound) || errors.As(err, &conflict) {
				t.Fatalf("unconfirmed match = %+v, %v; want ErrCommit", got, err)
			}
		})
	}
	q.commit = original
	assertOnlyJobUnchanged(t, q, before)
}

func TestMatchSubmissionPreservesOtherDBErrors(t *testing.T) {
	q, _ := newTestQueue(t)
	key := "retry"
	input := Submission{Type: "build", WorkDir: "src", IdempotencyKey: &key}
	before := enqueueMatchTestJob(t, q, input)
	execTestSQL(t, q.db, "ALTER TABLE jobs RENAME TO saved_jobs")
	if _, err := q.Get(t.Context(), before.ID); !isSQLiteCode(err, sqlite3.SQLITE_ERROR) {
		t.Fatalf("get without jobs table = %v, want SQLITE_ERROR", err)
	}

	got, err := q.MatchSubmission(t.Context(), input)

	if !reflect.DeepEqual(got, Job{}) || !isSQLiteCode(err, sqlite3.SQLITE_ERROR) || errors.Is(err, ErrBusy) || errors.Is(err, ErrCommit) || errors.Is(err, ErrNotFound) {
		t.Fatalf("match without jobs table = %+v, %v; want SQLITE_ERROR", got, err)
	}
	execTestSQL(t, q.db, "ALTER TABLE saved_jobs RENAME TO jobs")
	assertOnlyJobUnchanged(t, q, before)
}
