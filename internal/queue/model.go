// Package queue はジョブの永続化と原子的な状態遷移を提供する。
package queue

import (
	"errors"
	"time"
)

// State は永続化されるジョブの状態を表す。
type State string

const (
	// Queued は取得を待つ状態を表す。
	Queued State = "queued"
	// Running はワーカーが取得した状態を表す。
	Running State = "running"
	// Succeeded は実行が成功した終端状態を表す。
	Succeeded State = "succeeded"
	// Failed は実行または実行準備が失敗した終端状態を表す。
	Failed State = "failed"
	// Canceled は取消が確定した終端状態を表す。
	Canceled State = "canceled"
)

var (
	// ErrEmpty は取得できる待機ジョブがないことを示す。
	ErrEmpty = errors.New("no queued job")
	// ErrNotFound は指定されたIDまたは冪等キーに対応するジョブが存在しないことを示す。
	ErrNotFound = errors.New("job not found")
	// ErrEmptyKey は指定された冪等キーが空であることを示す。
	ErrEmptyKey = errors.New("empty idempotency key")
	// ErrInvalidTransition は操作を適用できない状態を示す。
	ErrInvalidTransition = errors.New("invalid job state transition")
	// ErrBusy はSQLiteがロックを獲得できなかったことを示す。
	ErrBusy = errors.New("queue database busy")
	// ErrCommit はコミットの成功を確認できなかったことを示す。最新状態は再照会する。
	ErrCommit = errors.New("queue commit not confirmed")
)

// Submission は受付時に検証済みの入力を表す。WorkDirは基底からの正規化済み相対パス。
type Submission struct {
	Type             string
	Params           map[string]string
	WorkDir          string
	DefinitionDigest string
	IdempotencyKey   *string
}

// Job はDBから読み取った時点のスナップショットを表す。HTTP応答には公開項目だけを写す。
type Job struct {
	ID string
	Submission
	State           State
	CancelRequested bool
	CreatedAt       time.Time
	StartedAt       *time.Time
	FinishedAt      *time.Time
	ExitCode        *int
	ErrorCode       *string
	LogRef          *string
	Truncated       bool
}

// EnqueueResult は確定したジョブと今回の操作で新規に作成されたかを表す。
type EnqueueResult struct {
	Job     Job
	Created bool
}

// IdempotencyConflict は同じキーで異なる入力が既に登録されていることを示す。
type IdempotencyConflict struct {
	ExistingID string
}

func (e *IdempotencyConflict) Error() string {
	return "idempotency key already used for a different payload"
}

// CancelDisposition は確定した取消操作の結果を表す。
type CancelDisposition int

const (
	// CanceledQueued は待機中に取消が確定したことを示す。
	CanceledQueued CancelDisposition = iota + 1
	// CancelRequested は実行中の取消要求が永続化済みであることを示す。
	CancelRequested
	// AlreadyTerminal は先に終端状態が確定していたことを示す。
	AlreadyTerminal
)

// Outcome はワーカーが確定した実行結果を表す。判明している結果と現存するログ参照だけを渡す。
// StateはSucceededまたはFailed。取消が永続化済みならStateは省略できる。
type Outcome struct {
	State     State
	ExitCode  *int
	ErrorCode *string
	LogRef    *string
	Truncated bool
}
