package httpapi_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/crelua/agent-runner/internal/httpapi"
	"github.com/crelua/agent-runner/internal/queue"
)

// 非 UTC の地域時刻で作り、応答で UTC へ変換されることを確認できるようにする。
var (
	testZone     = time.FixedZone("UTC+9", 9*60*60)
	testCreated  = time.Date(2026, 12, 16, 9, 30, 0, 123456789, testZone)
	testStarted  = time.Date(2026, 12, 16, 9, 30, 1, 5000, testZone)
	testFinished = time.Date(2026, 12, 16, 9, 31, 2, 0, testZone)
)

// 上記の時刻の UTC RFC3339Nano 表現（独立に記述した期待値）。
const (
	wantCreated  = "2026-12-16T00:30:00.123456789Z"
	wantStarted  = "2026-12-16T00:30:01.000005Z"
	wantFinished = "2026-12-16T00:31:02Z"
)

func ptr[T any](v T) *T { return &v }

// queuedJob は待機中のジョブを返す。入力値にはダミーの秘密風の値を入れ、応答へ漏れないことを確認する。
func queuedJob(id, jobType string) queue.Job {
	return queue.Job{
		ID: id,
		Submission: queue.Submission{
			Type:             jobType,
			Params:           map[string]string{"prompt": "secret-param-value"},
			WorkDir:          "nested/deep",
			DefinitionDigest: "digest-value",
			IdempotencyKey:   ptr("secret-idempotency-key"),
		},
		State:     queue.Queued,
		CreatedAt: testCreated,
	}
}

func runningJob(id string, cancelRequested bool) queue.Job {
	job := queuedJob(id, "review")
	job.State = queue.Running
	job.StartedAt = ptr(testStarted)
	job.CancelRequested = cancelRequested
	return job
}

func finishedJob(id string, state queue.State) queue.Job {
	job := runningJob(id, false)
	job.State = state
	job.FinishedAt = ptr(testFinished)
	return job
}

// wrap は依存先が返す形（区分の番兵と生のエラーの連結）を再現する。
func wrap(sentinel, raw error) error {
	return fmt.Errorf("operation: %w: %w", sentinel, raw)
}

func errUnavailable() error { return httpapi.ErrUnavailable }

// assertNoRawError は生のエラー文字列・内部パスが応答とログに含まれないことを確認する。
func assertNoRawError(t *testing.T, outputs ...string) {
	t.Helper()

	for _, out := range outputs {
		for _, leak := range []string{"SQL logic error", "/secret/path", "no such table"} {
			if strings.Contains(out, leak) {
				t.Fatalf("生のエラー %q が出力された: %q", leak, out)
			}
		}
	}
}
