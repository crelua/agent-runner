package queue

import (
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenCreatesPrivateWALDatabase(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data #?%")
	q := openTestQueue(t, dir)
	enqueueTestJob(t, q)

	checkMode(t, dir, 0o700)
	for _, name := range []string{"queue.db", "queue.db-wal", "queue.db-shm"} {
		checkMode(t, filepath.Join(dir, name), 0o600)
	}
	if mode := queryTestValue[string](t, q.db, "PRAGMA journal_mode"); mode != "wal" {
		t.Fatalf("journal mode = %q, want wal", mode)
	}
	if version := queryTestValue[int](t, q.db, "PRAGMA user_version"); version != 1 {
		t.Fatalf("schema version = %d, want 1", version)
	}
	if limit := q.db.Stats().MaxOpenConnections; limit != 1 {
		t.Fatalf("connection limit = %d, want 1", limit)
	}
}

func TestBusyTimeoutAlsoAppliesToReplacementConnection(t *testing.T) {
	q, _ := newTestQueue(t)
	const pragma = "PRAGMA busy_timeout"
	if timeout := queryTestValue[int](t, q.db, pragma); timeout != 5000 {
		t.Fatalf("initial busy timeout = %d ms, want 5000", timeout)
	}
	execTestSQL(t, q.db, "PRAGMA busy_timeout = 40")

	q.db.SetMaxIdleConns(0)
	q.db.SetMaxIdleConns(1)

	if timeout := queryTestValue[int](t, q.db, pragma); timeout != 5000 {
		t.Fatalf("replacement connection busy timeout = %d ms, want 5000", timeout)
	}
}

func TestOpenRejectsNonprivateStorage(t *testing.T) {
	for _, tc := range []struct {
		name  string
		entry string
		mode  fs.FileMode
		want  string
	}{
		{"shared dir", "", 0o750, "queue data directory must be owner-only"},
		{"readable DB", "queue.db", 0o644, "queue database files must be owner-only regular files"},
		{"readable WAL", "queue.db-wal", 0o640, "queue database files must be owner-only regular files"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "data")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, tc.entry)
			if tc.entry != "" {
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Chmod(path, tc.mode); err != nil {
				t.Fatal(err)
			}

			q, err := Open(t.Context(), dir)
			if q != nil {
				_ = q.Close()
				t.Fatal("open accepted nonprivate storage")
			}
			assertQueueErrorMessage(t, err, tc.want)
		})
	}
}

func TestOpenRejectsDatabaseSymlink(t *testing.T) {
	q, dir := newTestQueue(t)
	enqueueTestJob(t, q)
	target := filepath.Join(dir, "queue.db")
	linkDir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(linkDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(linkDir, "queue.db")); err != nil {
		t.Fatal(err)
	}

	opened, err := Open(t.Context(), linkDir)
	if opened != nil {
		_ = opened.Close()
		t.Fatal("open followed the database symlink")
	}
	if err == nil || !strings.Contains(err.Error(), "owner-only regular files") {
		t.Fatalf("open error = %v, want symlink rejection", err)
	}
}

func TestOpenRejectsUnknownSchemaWithoutChangingIt(t *testing.T) {
	dir, db := openRawTestDB(t)
	execTestSQL(t, db, "PRAGMA user_version = 42")

	q, err := Open(t.Context(), dir)
	if q != nil {
		_ = q.Close()
		t.Fatal("open accepted schema version 42")
	}
	if err == nil || !strings.Contains(err.Error(), "unsupported queue schema version 42") {
		t.Fatalf("open error = %v, want version rejection", err)
	}
	if version := queryTestValue[int](t, db, "PRAGMA user_version"); version != 42 {
		t.Fatalf("schema version = %d, want 42", version)
	}
	if tables := queryTestValue[int](t, db, "SELECT count(*) FROM sqlite_schema"); tables != 0 {
		t.Fatalf("existing schema was modified; got %d entries", tables)
	}
	if mode := queryTestValue[string](t, db, "PRAGMA journal_mode"); mode != "delete" {
		t.Fatalf("journal mode = %q, want original delete mode", mode)
	}
}

func TestSchemaInitializationRollsBackTogether(t *testing.T) {
	dir, db := openRawTestDB(t)
	q := &Queue{db: db, commit: func(*sql.Tx) error {
		// スキーマと版番号を書き込んだ後、コミット確定前に失敗させる。
		return errors.New("forced schema commit failure")
	}}

	if err := q.initialize(t.Context()); !errors.Is(err, ErrCommit) {
		t.Fatalf("initialize = %v, want commit failure", err)
	}
	if version := queryTestValue[int](t, db, "PRAGMA user_version"); version != 0 {
		t.Fatalf("partially initialized schema version = %d", version)
	}
	if count := queryTestValue[int](t, db, "SELECT count(*) FROM sqlite_schema"); count != 0 {
		t.Fatalf("partially initialized schema contains %d entries", count)
	}
	enqueueTestJob(t, openTestQueue(t, dir))
}

func openRawTestDB(t *testing.T) (string, *sql.DB) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	path, err := prepareDBPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return dir, db
}

func checkMode(t *testing.T, path string, want fs.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != want {
		t.Fatalf("%s mode = %o, want %o", filepath.Base(path), info.Mode().Perm(), want)
	}
}

func queryTestValue[T any](t *testing.T, db *sql.DB, query string) T {
	t.Helper()
	var got T
	if err := db.QueryRowContext(t.Context(), query).Scan(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

func execTestSQL(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query); err != nil {
		t.Fatal(err)
	}
}
