package queue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"time"

	"modernc.org/sqlite"
)

const jobColumns = `id, type, params, work_dir, definition_digest, idempotency_key,
	state, cancel_requested, created_at, started_at, finished_at, exit_code, error_code, log_ref, truncated`

// Enqueue は検証済み入力を永続化する。同じキーと入力なら現在のジョブを返す。
func (q *Queue) Enqueue(ctx context.Context, input Submission) (EnqueueResult, error) {
	if input.IdempotencyKey != nil && *input.IdempotencyKey == "" {
		return EnqueueResult{}, ErrEmptyKey
	}
	if input.Params == nil {
		input.Params = map[string]string{}
	}
	params, err := json.Marshal(input.Params)
	if err != nil {
		return EnqueueResult{}, fmt.Errorf("encode job parameters: %w", err)
	}

	result, err := transact(ctx, q, "enqueue", nil, func(ctx context.Context, tx *sql.Tx) (EnqueueResult, error) {
		return enqueue(ctx, tx, input, string(params))
	})
	if err != nil {
		return EnqueueResult{}, err
	}
	if !result.Created && !samePayload(result.Job.Submission, input) {
		return EnqueueResult{}, &IdempotencyConflict{ExistingID: result.Job.ID}
	}
	return result, nil
}

// MatchSubmission は冪等キーと投入内容で既存ジョブを照合し、行を変更せずに返す。
// 内容が異なる場合は *IdempotencyConflict、キーが未使用なら ErrNotFound、
// キーが nil または空なら ErrEmptyKey を返す。
func (q *Queue) MatchSubmission(ctx context.Context, input Submission) (Job, error) {
	if input.IdempotencyKey == nil || *input.IdempotencyKey == "" {
		return Job{}, ErrEmptyKey
	}

	job, err := transact(ctx, q, "match submission", &sql.TxOptions{ReadOnly: true}, func(ctx context.Context, tx *sql.Tx) (Job, error) {
		job, err := jobByIdempotencyKey(ctx, tx, *input.IdempotencyKey)
		if errors.Is(err, sql.ErrNoRows) {
			return Job{}, ErrNotFound
		}
		return job, err
	})
	if err != nil {
		return Job{}, err
	}
	if !samePayload(job.Submission, input) {
		return Job{}, &IdempotencyConflict{ExistingID: job.ID}
	}
	return job, nil
}

func enqueue(ctx context.Context, tx *sql.Tx, input Submission, params string) (EnqueueResult, error) {
	if input.IdempotencyKey != nil {
		job, err := jobByIdempotencyKey(ctx, tx, *input.IdempotencyKey)
		if !errors.Is(err, sql.ErrNoRows) {
			return EnqueueResult{Job: job}, err
		}
	}

	row := tx.QueryRowContext(ctx, `INSERT INTO jobs (type, params, work_dir, definition_digest,
		idempotency_key, state, created_at) VALUES (?, ?, ?, ?, ?, 'queued', ?) RETURNING `+jobColumns,
		input.Type, params, input.WorkDir, input.DefinitionDigest, input.IdempotencyKey, time.Now().UnixNano())
	job, err := scanJob(row)
	return EnqueueResult{Job: job, Created: true}, err
}

func jobByIdempotencyKey(ctx context.Context, tx *sql.Tx, key string) (Job, error) {
	row := tx.QueryRowContext(ctx, "SELECT "+jobColumns+" FROM jobs WHERE idempotency_key = ?", key)
	return scanJob(row)
}

func samePayload(a, b Submission) bool {
	return a.Type == b.Type && a.WorkDir == b.WorkDir && maps.Equal(a.Params, b.Params)
}

// Claim は最小IDの待機ジョブをrunningにする。待機ジョブがなければErrEmptyを返す。
// ワーカーは取得したジョブを確定してから次の取得を行う。
func (q *Queue) Claim(ctx context.Context) (Job, error) {
	return transact(ctx, q, "claim", nil, func(ctx context.Context, tx *sql.Tx) (Job, error) {
		row := tx.QueryRowContext(ctx, `UPDATE jobs SET state = 'running', started_at = ?
			WHERE id = (SELECT id FROM jobs WHERE state = 'queued' ORDER BY id LIMIT 1)
			AND state = 'queued' RETURNING `+jobColumns, time.Now().UnixNano())
		job, err := scanJob(row)
		if errors.Is(err, sql.ErrNoRows) {
			return Job{}, ErrEmpty
		}
		return job, err
	})
}

// Get はIDに対応するジョブのスナップショットを返す。
func (q *Queue) Get(ctx context.Context, id string) (Job, error) {
	return transact(ctx, q, "get", &sql.TxOptions{ReadOnly: true}, func(ctx context.Context, tx *sql.Tx) (Job, error) {
		return jobByID(ctx, tx, id)
	})
}

type cancellation struct {
	job         Job
	disposition CancelDisposition
}

// Cancel は待機中のジョブを取り消し、実行中のジョブには取消要求を記録する。
func (q *Queue) Cancel(ctx context.Context, id string) (Job, CancelDisposition, error) {
	result, err := transact(ctx, q, "cancel", nil, func(ctx context.Context, tx *sql.Tx) (cancellation, error) {
		job, err := jobByID(ctx, tx, id)
		if err != nil {
			return cancellation{}, err
		}
		return cancel(ctx, tx, job)
	})
	return result.job, result.disposition, err
}

func cancel(ctx context.Context, tx *sql.Tx, job Job) (cancellation, error) {
	switch job.State {
	case Queued:
		row := tx.QueryRowContext(ctx, `UPDATE jobs SET state = 'canceled', finished_at = ?
			WHERE id = ? RETURNING `+jobColumns, time.Now().UnixNano(), job.ID)
		updated, err := scanJob(row)
		return cancellation{job: updated, disposition: CanceledQueued}, err
	case Running:
		if job.CancelRequested {
			return cancellation{job: job, disposition: CancelRequested}, nil
		}
		row := tx.QueryRowContext(ctx, "UPDATE jobs SET cancel_requested = 1 WHERE id = ? RETURNING "+jobColumns, job.ID)
		updated, err := scanJob(row)
		return cancellation{job: updated, disposition: CancelRequested}, err
	default:
		return cancellation{job: job, disposition: AlreadyTerminal}, nil
	}
}

// Finish は実行結果を確定する。先に永続化された取消要求を優先し、既終端ジョブはそのまま返す。
func (q *Queue) Finish(ctx context.Context, id string, outcome Outcome) (Job, error) {
	return transact(ctx, q, "finish", nil, func(ctx context.Context, tx *sql.Tx) (Job, error) {
		job, err := jobByID(ctx, tx, id)
		if err != nil {
			return Job{}, err
		}
		return finish(ctx, tx, job, outcome)
	})
}

func finish(ctx context.Context, tx *sql.Tx, job Job, outcome Outcome) (Job, error) {
	if job.State == Queued {
		return Job{}, ErrInvalidTransition
	}
	if job.State != Running {
		return job, nil
	}
	if job.CancelRequested {
		outcome.State = Canceled
		outcome.ErrorCode = nil
	} else if outcome.State != Succeeded && outcome.State != Failed {
		return Job{}, ErrInvalidTransition
	}

	row := tx.QueryRowContext(ctx, `UPDATE jobs SET state = ?, cancel_requested = 0,
		finished_at = ?, exit_code = ?, error_code = ?, log_ref = ?, truncated = ?
		WHERE id = ? RETURNING `+jobColumns, outcome.State, time.Now().UnixNano(),
		outcome.ExitCode, outcome.ErrorCode, outcome.LogRef, outcome.Truncated, job.ID)
	return scanJob(row)
}

// Recover は起動時に残留したrunningジョブをfailed/interruptedとして確定する。
func (q *Queue) Recover(ctx context.Context) (int64, error) {
	return transact(ctx, q, "recover", nil, func(ctx context.Context, tx *sql.Tx) (int64, error) {
		result, err := tx.ExecContext(ctx, `UPDATE jobs SET state = 'failed', cancel_requested = 0,
			finished_at = ?, exit_code = NULL, error_code = 'interrupted', log_ref = NULL,
			truncated = 0 WHERE state = 'running'`, time.Now().UnixNano())
		if err != nil {
			return 0, err
		}
		return result.RowsAffected()
	})
}

func jobByID(ctx context.Context, tx *sql.Tx, id string) (Job, error) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != id {
		return Job{}, ErrNotFound
	}
	row := tx.QueryRowContext(ctx, "SELECT "+jobColumns+" FROM jobs WHERE id = ?", n)
	job, err := scanJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	return job, err
}

func scanJob(row *sql.Row) (Job, error) {
	if err := row.Err(); err != nil {
		return Job{}, err
	}

	var job Job
	var id, created int64
	var started, finished sql.Null[int64]
	var params string
	if err := row.Scan(&id, &job.Type, &params, &job.WorkDir, &job.DefinitionDigest,
		&job.IdempotencyKey, &job.State, &job.CancelRequested, &created, &started, &finished,
		&job.ExitCode, &job.ErrorCode, &job.LogRef, &job.Truncated); err != nil {
		// 行の取得・終了時のエラーと公開区分に使うエラーは保持する。
		var sqliteErr *sqlite.Error
		if errors.As(err, &sqliteErr) || errors.Is(err, sql.ErrNoRows) ||
			errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return Job{}, err
		}
		// 列変換エラーには保存値が含まれることがある。
		return Job{}, errors.New("read stored job columns")
	}
	if err := json.Unmarshal([]byte(params), &job.Params); err != nil {
		return Job{}, errors.New("decode stored job parameters")
	}
	job.ID = strconv.FormatInt(id, 10)
	job.CreatedAt = time.Unix(0, created).UTC()
	job.StartedAt = timestamp(started)
	job.FinishedAt = timestamp(finished)
	return job, nil
}

func timestamp(value sql.Null[int64]) *time.Time {
	if !value.Valid {
		return nil
	}
	t := time.Unix(0, value.V).UTC()
	return &t
}
