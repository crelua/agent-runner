package queue

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const schemaVersion = 1

const schema = `
CREATE TABLE jobs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    type TEXT NOT NULL,
    params TEXT NOT NULL,
    work_dir TEXT NOT NULL,
    definition_digest TEXT NOT NULL,
    idempotency_key TEXT UNIQUE CHECK (length(CAST(idempotency_key AS BLOB)) > 0),
    state TEXT NOT NULL CHECK (state IN ('queued', 'running', 'succeeded', 'failed', 'canceled')),
    cancel_requested INTEGER NOT NULL DEFAULT 0 CHECK (cancel_requested IN (0, 1)),
    created_at INTEGER NOT NULL,
    started_at INTEGER,
    finished_at INTEGER,
    exit_code INTEGER,
    error_code TEXT,
    log_ref TEXT,
    truncated INTEGER NOT NULL DEFAULT 0 CHECK (truncated IN (0, 1)),
    CHECK (state = 'running' OR cancel_requested = 0),
    CHECK ((state IN ('queued', 'running')) = (finished_at IS NULL)),
    CHECK (state <> 'queued' OR started_at IS NULL),
    CHECK (state NOT IN ('running', 'succeeded', 'failed') OR started_at IS NOT NULL)
) STRICT;
CREATE INDEX jobs_queued_id ON jobs(id) WHERE state = 'queued';
`

// Queue は単一のSQLite接続プールを所有する。操作は並行して呼び出せる。
type Queue struct {
	db     *sql.DB
	commit func(*sql.Tx) error
}

// Open は専用データディレクトリ内のqueue.dbを用意し、既知のスキーマで開く。
// 残留ジョブの回収は待受を占有した呼び出し元が明示的に行う。
func Open(ctx context.Context, dataDir string) (*Queue, error) {
	path, err := prepareDBPath(dataDir)
	if err != nil {
		return nil, err
	}

	uri := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	uri.RawQuery = url.Values{
		"mode":    {"rw"},
		"_pragma": {"busy_timeout(5000)"},
		"_txlock": {"immediate"},
	}.Encode()
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, fmt.Errorf("open queue database: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	q := &Queue{db: db, commit: (*sql.Tx).Commit}
	if err := q.initialize(ctx); err != nil {
		return nil, errors.Join(err, q.Close())
	}
	return q, nil
}

// Close はキューの接続を解放する。
func (q *Queue) Close() error {
	return q.db.Close()
}

func prepareDBPath(dataDir string) (string, error) {
	if !filepath.IsAbs(dataDir) {
		return "", errors.New("queue data directory must be absolute")
	}
	dataDir = filepath.Clean(dataDir)
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return "", fmt.Errorf("create queue data directory: %w", err)
	}
	dir, err := os.Lstat(dataDir)
	if err != nil {
		return "", fmt.Errorf("inspect queue data directory: %w", err)
	}
	if !dir.IsDir() || dir.Mode().Perm()&0o077 != 0 {
		return "", errors.New("queue data directory must be owner-only")
	}

	path := filepath.Join(dataDir, "queue.db")
	for _, suffix := range []string{"", "-journal", "-wal", "-shm"} {
		if err := checkPrivateFile(path + suffix); err != nil {
			return "", err
		}
	}
	// SQLiteが同じ権限で補助ファイルを作るよう、DBを0600で先に作成する。
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	switch {
	case errors.Is(err, fs.ErrExist):
		return path, nil
	case err != nil:
		return "", fmt.Errorf("create queue database: %w", err)
	default:
		return path, file.Close()
	}
}

func checkPrivateFile(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect queue database file: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return errors.New("queue database files must be owner-only regular files")
	}
	return nil
}

func (q *Queue) initialize(ctx context.Context) error {
	_, err := transact(ctx, q, "initialize queue schema", nil, initSchema)
	if err != nil {
		return err
	}

	// journal_modeの切替はトランザクション外で行う。未知のDBは上で拒否する。
	var mode string
	if err := q.db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&mode); err != nil {
		return queueError("enable queue WAL", err)
	}
	if mode != "wal" {
		return fmt.Errorf("enable queue WAL: journal mode is %q", mode)
	}
	return nil
}

func initSchema(ctx context.Context, tx *sql.Tx) (struct{}, error) {
	var result struct{}
	var version int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return result, err
	}
	if version == schemaVersion {
		return result, nil
	}
	if version != 0 {
		return result, fmt.Errorf("unsupported queue schema version %d", version)
	}

	var empty bool
	if err := tx.QueryRowContext(ctx, "SELECT NOT EXISTS (SELECT 1 FROM sqlite_schema)").Scan(&empty); err != nil {
		return result, err
	}
	if !empty {
		return result, errors.New("unversioned queue database is not empty")
	}
	if _, err := tx.ExecContext(ctx, schema); err != nil {
		return result, err
	}
	_, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", schemaVersion))
	return result, err
}

func transact[T any](ctx context.Context, q *Queue, operation string, opts *sql.TxOptions, run func(context.Context, *sql.Tx) (T, error)) (T, error) {
	var zero T
	tx, err := q.db.BeginTx(ctx, opts)
	if err != nil {
		return zero, queueError(operation, err)
	}
	defer func() { _ = tx.Rollback() }()

	result, err := run(ctx, tx)
	if err != nil {
		return zero, queueError(operation, err)
	}
	// 結果が読み取れていても、コミットが確認できるまでは呼び出し元に渡さない。
	if err := q.commit(tx); err != nil {
		return zero, queueError(operation, fmt.Errorf("%w: %w", ErrCommit, err))
	}
	return result, nil
}

func queueError(operation string, err error) error {
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) {
		switch sqliteErr.Code() & 0xff {
		case sqlite3.SQLITE_BUSY, sqlite3.SQLITE_LOCKED:
			return fmt.Errorf("%s: %w: %w", operation, ErrBusy, err)
		}
	}
	return fmt.Errorf("%s: %w", operation, err)
}
