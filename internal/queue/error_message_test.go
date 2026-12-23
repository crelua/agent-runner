package queue

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sqlite3 "modernc.org/sqlite/lib"
)

func TestStoredJobErrorMessages(t *testing.T) {
	for _, tc := range []struct {
		name   string
		params string
		badRow bool
		want   string
	}{
		{"JSON syntax first", "Xsynthetic-first", false, "get: decode stored job parameters"},
		{"JSON syntax second", "Zsynthetic-second", false, "get: decode stored job parameters"},
		{"JSON type first", `{"synthetic-number":14}`, false, "get: decode stored job parameters"},
		{"JSON type second", `{"synthetic-array":["input"]}`, false, "get: decode stored job parameters"},
		{"column first", "Xsynthetic-created", true, "get: read stored job columns"},
		{"column second", "Zsynthetic-created", true, "get: read stored job columns"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, db := openRawTestDB(t)
			// 版は現行と同じにし、型制約のない列に壊れた保存値を作る。
			execTestSQL(t, db, `PRAGMA user_version = 1;
				CREATE TABLE jobs (id, type, params, work_dir, definition_digest, idempotency_key,
					state, cancel_requested, created_at, started_at, finished_at, exit_code,
					error_code, log_ref, truncated)`)
			params, created := tc.params, any(int64(1))
			if tc.badRow {
				params, created = `{"argument":"synthetic-input-value"}`, tc.params
			}
			_, err := db.ExecContext(t.Context(), `INSERT INTO jobs VALUES
				(1, 'build', ?, '.', 'digest', 'synthetic-idempotency-key',
					'queued', 0, ?, NULL, NULL, NULL, NULL, NULL, 0)`, params, created)
			if err != nil {
				t.Fatal(err)
			}
			q := openTestQueue(t, dir)

			_, err = q.Get(t.Context(), "1")

			if errors.Is(err, ErrNotFound) || errors.Is(err, ErrBusy) || errors.Is(err, ErrCommit) {
				t.Fatalf("get classified a stored data error as %v", err)
			}
			assertQueueErrorMessage(t, err, tc.want)
		})
	}
}

func TestMissingJobsTableErrorMessages(t *testing.T) {
	q, _ := newTestQueue(t)
	execTestSQL(t, q.db, "DROP TABLE jobs")
	input := markedSubmission()

	_, matchErr := q.MatchSubmission(t.Context(), input)
	_, getErr := q.Get(t.Context(), "1")
	count, recoverErr := q.Recover(t.Context())

	if count != 0 {
		t.Fatalf("recover count = %d, want 0", count)
	}
	for _, tc := range []struct {
		err       error
		operation string
	}{
		{matchErr, "match submission"},
		{getErr, "get"},
		{recoverErr, "recover"},
	} {
		if !isSQLiteCode(tc.err, sqlite3.SQLITE_ERROR) {
			t.Fatalf("%s error = %v, want SQLITE_ERROR", tc.operation, tc.err)
		}
		assertQueueErrorMessage(t, tc.err, tc.operation+": SQL logic error: no such table: jobs (1)")
	}
}

func TestConstraintErrorMessage(t *testing.T) {
	q, _ := newTestQueue(t)
	execTestSQL(t, q.db, "CREATE UNIQUE INDEX test_unique_type ON jobs(type)")
	input := markedSubmission()
	input.IdempotencyKey = nil
	enqueueMatchTestJob(t, q, input)

	_, err := q.Enqueue(t.Context(), input)

	if !isSQLiteCode(err, sqlite3.SQLITE_CONSTRAINT_UNIQUE) || errors.Is(err, ErrCommit) {
		t.Fatalf("enqueue error = %v, want a unique constraint failure before commit", err)
	}
	assertQueueErrorMessage(t, err, "enqueue: constraint failed: UNIQUE constraint failed: jobs.type (2067)")
}

func TestOpenInvalidDatabaseErrorMessage(t *testing.T) {
	dir, _ := openRawTestDB(t)
	if err := os.WriteFile(filepath.Join(dir, "queue.db"), []byte(strings.Repeat("synthetic-not-a-database", 100)), 0o600); err != nil {
		t.Fatal(err)
	}

	q, err := Open(t.Context(), dir)

	if q != nil {
		_ = q.Close()
		t.Fatal("open accepted an invalid database")
	}
	if !isSQLiteCode(err, sqlite3.SQLITE_NOTADB) {
		t.Fatalf("open error = %v, want SQLITE_NOTADB", err)
	}
	assertQueueErrorMessage(t, err, "initialize queue schema: file is not a database (26)")
}

func TestQueueRejectionErrorMessages(t *testing.T) {
	q, _ := newTestQueue(t)
	input := markedSubmission()

	_, notFound := q.MatchSubmission(t.Context(), input)
	enqueueMatchTestJob(t, q, input)
	input.Params["argument"] = "synthetic-other-value"
	_, conflict := q.MatchSubmission(t.Context(), input)

	var conflictErr *IdempotencyConflict
	if !errors.As(conflict, &conflictErr) || conflictErr.ExistingID != "1" {
		t.Fatalf("match error = %v, want conflict with job 1", conflict)
	}
	if !errors.Is(notFound, ErrNotFound) || errors.Is(notFound, sql.ErrNoRows) {
		t.Fatalf("match error = %v, want ErrNotFound", notFound)
	}
	assertQueueErrorMessage(t, notFound, "match submission: job not found")
	assertQueueErrorMessage(t, conflict, "idempotency key already used for a different payload")
}

func markedSubmission() Submission {
	key := "synthetic-idempotency-key"
	return Submission{
		Type: "synthetic-job-type", Params: map[string]string{"argument": "synthetic-input-value"},
		WorkDir: ".", DefinitionDigest: "digest", IdempotencyKey: &key,
	}
}

func assertQueueErrorMessage(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
	t.Logf("observed error: %s", err)
}
