package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crelua/agent-runner/internal/queue"
)

// decodeLogs は JSONL 形式の構造化ログを行ごとのマップへ展開する。
func decodeLogs(t *testing.T, raw string) []map[string]any {
	t.Helper()

	var entries []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(raw), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("ログ行が JSON でない: %q (%v)", line, err)
		}
		entries = append(entries, entry)
	}
	return entries
}

// filterEvents は指定イベント名のログ行だけを抜き出す。
func filterEvents(entries []map[string]any, event string) []map[string]any {
	var matched []map[string]any
	for _, entry := range entries {
		if entry["event"] == event {
			matched = append(matched, entry)
		}
	}
	return matched
}

// TestDependencyFailureLogs500 は投入・照合・照会・取消の 500 失敗で操作と原因が 1 回記録され、応答に出ないことを確かめる。
func TestDependencyFailureLogs500(t *testing.T) {
	causeErr := errors.New("queue: internal db error")
	cases := []struct {
		name      string
		setup     func(*env)
		req       func() *http.Request
		operation string
		wantJobID string
	}{
		{
			name: "enqueue",
			setup: func(e *env) {
				e.jobs.enqueue = func(queue.Submission) (queue.EnqueueResult, error) {
					return queue.EnqueueResult{}, causeErr
				}
			},
			req:       func() *http.Request { return newRequest(http.MethodPost, "/jobs", `{"type":"noparams","params":{}}`) },
			operation: "enqueue",
		},
		{
			name: "match_submission",
			setup: func(e *env) {
				e.jobs.match = func(queue.Submission) (queue.Job, error) {
					return queue.Job{}, causeErr
				}
			},
			req: func() *http.Request {
				return newRequest(http.MethodPost, "/jobs", `{"type":"noparams","params":{},"workDir":"missing","idempotencyKey":"k"}`)
			},
			operation: "match_submission",
		},
		{
			name: "get",
			setup: func(e *env) {
				e.jobs.get = func(string) (queue.Job, error) { return queue.Job{}, causeErr }
			},
			req:       func() *http.Request { return newRequest(http.MethodGet, "/jobs/42", "") },
			operation: "get",
			wantJobID: "42",
		},
		{
			name: "cancel",
			setup: func(e *env) {
				e.canceler.cancel = func(string) (queue.Job, queue.CancelDisposition, error) {
					return queue.Job{}, 0, causeErr
				}
			},
			req:       func() *http.Request { return newRequest(http.MethodPost, "/jobs/42/cancel", "") },
			operation: "cancel",
			wantJobID: "42",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			tc.setup(e)

			rec := e.serve(tc.req())

			assertError(t, rec, http.StatusInternalServerError, "internal")
			if strings.Contains(rec.Body.String(), causeErr.Error()) {
				t.Fatalf("応答に原因が含まれた: %q", rec.Body.String())
			}
			entries := decodeLogs(t, e.logs.String())
			failures := filterEvents(entries, "http_dependency_failed")
			if len(failures) != 1 {
				t.Fatalf("http_dependency_failed 件数 = %d, want 1 (%s)", len(failures), e.logs.String())
			}
			got := failures[0]
			if got["operation"] != tc.operation || got["cause"] != causeErr.Error() {
				t.Fatalf("ログ項目が一致しない: %v", got)
			}
			if tc.wantJobID == "" {
				if _, ok := got["job_id"]; ok {
					t.Fatalf("未確定の操作に job_id が付いた: %v", got)
				}
			} else if got["job_id"] != tc.wantJobID {
				t.Fatalf("job_id = %v, want %q", got["job_id"], tc.wantJobID)
			}
			if len(filterEvents(entries, "http_request_rejected")) != 1 {
				t.Fatalf("http_request_rejected が記録されていない: %s", e.logs.String())
			}
		})
	}
}

// TestDefinitionUnavailableLog は定義の実体が利用できない 500 で operation・type・cause が記録されることを確かめる。
func TestDefinitionUnavailableLog(t *testing.T) {
	e := newEnv(t)
	if err := os.Remove(e.executable); err != nil {
		t.Fatal("実行ファイルを削除できない")
	}

	rec := e.serve(newRequest(http.MethodPost, "/jobs", `{"type":"noparams","params":{}}`))

	assertError(t, rec, http.StatusInternalServerError, "definition_unavailable")
	if strings.Contains(rec.Body.String(), "定義の実体が利用できない") || strings.Contains(rec.Body.String(), e.root) {
		t.Fatalf("応答に原因またはパスが含まれた: %q", rec.Body.String())
	}
	entries := decodeLogs(t, e.logs.String())
	unavail := filterEvents(entries, "job_definition_unavailable")
	if len(unavail) != 1 {
		t.Fatalf("job_definition_unavailable 件数 = %d, want 1 (%s)", len(unavail), e.logs.String())
	}
	got := unavail[0]
	if got["operation"] != "validate_submit" || got["type"] != "noparams" || got["cause"] != "jobdef: 定義の実体が利用できない" {
		t.Fatalf("ログ項目が一致しない: %v", got)
	}
	if _, ok := got["job_id"]; ok {
		t.Fatalf("job_id が不要に付いた: %v", got)
	}
	if len(filterEvents(entries, "http_dependency_failed")) != 0 {
		t.Fatalf("重複して http_dependency_failed が記録された: %s", e.logs.String())
	}
}

// TestCancelUnexpectedDispositionLog は取消が想定外の区分を返した 500 で固定説明の cause が記録されることを確かめる。
func TestCancelUnexpectedDispositionLog(t *testing.T) {
	e := newEnv(t)
	e.canceler.cancel = func(id string) (queue.Job, queue.CancelDisposition, error) {
		return runningJob(id, false), queue.CancelDisposition(99), nil
	}

	rec := e.serve(newRequest(http.MethodPost, "/jobs/7/cancel", ""))

	assertError(t, rec, http.StatusInternalServerError, "internal")
	entries := decodeLogs(t, e.logs.String())
	failures := filterEvents(entries, "http_dependency_failed")
	if len(failures) != 1 {
		t.Fatalf("http_dependency_failed 件数 = %d, want 1", len(failures))
	}
	got := failures[0]
	if got["operation"] != "cancel" || got["job_id"] != "7" {
		t.Fatalf("ログ項目が一致しない: %v", got)
	}
	if cause, ok := got["cause"].(string); !ok || cause == "" {
		t.Fatalf("cause が空: %v", got)
	}
}

// TestFailureLogJobIDCanonicalCheck は照会・取消で正規の十進表記のみ job_id が出力されることを確かめる。
func TestFailureLogJobIDCanonicalCheck(t *testing.T) {
	causeErr := errors.New("queue: query failed")
	cases := []struct {
		name      string
		id        string
		wantJobID bool
	}{
		{"正規 ID", "42", true},
		{"最小正規 ID", "1", true},
		{"先頭ゼロ", "01", false},
		{"ゼロ", "0", false},
		{"int64 超過", "99999999999999999999999999", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				e := newEnv(t)
				target := "/jobs/" + tc.id
				if method == http.MethodGet {
					e.jobs.get = func(string) (queue.Job, error) { return queue.Job{}, causeErr }
				} else {
					target += "/cancel"
					e.canceler.cancel = func(string) (queue.Job, queue.CancelDisposition, error) {
						return queue.Job{}, 0, causeErr
					}
				}

				rec := e.serve(newRequest(method, target, ""))

				assertError(t, rec, http.StatusInternalServerError, "internal")
				failures := filterEvents(decodeLogs(t, e.logs.String()), "http_dependency_failed")
				if len(failures) != 1 {
					t.Fatalf("http_dependency_failed 件数 = %d, want 1", len(failures))
				}
				gotID, hasID := failures[0]["job_id"]
				if hasID != tc.wantJobID {
					t.Fatalf("%s id=%q: hasID=%v, want %v (%v)", method, tc.id, hasID, tc.wantJobID, failures[0])
				}
				if tc.wantJobID && gotID != tc.id {
					t.Fatalf("job_id = %v, want %q", gotID, tc.id)
				}
			}
		})
	}
}

// TestTemporary503CauseLogging は ErrBusy・ErrCommit を含む 503 でのみ cause を記録し、停止中や中断のみの 503 では記録しないことを確かめる。
func TestTemporary503CauseLogging(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		wantLog   bool
		wantCause string
	}{
		{
			name:      "ErrBusy",
			err:       wrap(queue.ErrBusy, errors.New("database is locked")),
			wantLog:   true,
			wantCause: "database is locked",
		},
		{
			name:      "ErrCommit",
			err:       wrap(queue.ErrCommit, errors.New("commit failed")),
			wantLog:   true,
			wantCause: "commit failed",
		},
		{
			name:      "ErrCommit と context.Canceled の重なり",
			err:       errors.Join(wrap(queue.ErrCommit, errors.New("commit uncertain")), context.Canceled),
			wantLog:   true,
			wantCause: "commit uncertain",
		},
		{
			name:      "ErrBusy と context.DeadlineExceeded の重なり",
			err:       errors.Join(wrap(queue.ErrBusy, errors.New("busy timeout")), context.DeadlineExceeded),
			wantLog:   true,
			wantCause: "busy timeout",
		},
		{
			name:    "ErrUnavailable のみ",
			err:     errUnavailable(),
			wantLog: false,
		},
		{
			name:    "context.Canceled のみ",
			err:     context.Canceled,
			wantLog: false,
		},
		{
			name:    "context.DeadlineExceeded のみ",
			err:     context.DeadlineExceeded,
			wantLog: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.jobs.get = func(string) (queue.Job, error) { return queue.Job{}, tc.err }

			rec := e.serve(newRequest(http.MethodGet, "/jobs/12", ""))

			assertError(t, rec, http.StatusServiceUnavailable, "unavailable")
			if tc.wantCause != "" && strings.Contains(rec.Body.String(), tc.wantCause) {
				t.Fatalf("応答に原因が含まれた: %q", rec.Body.String())
			}
			entries := decodeLogs(t, e.logs.String())
			failures := filterEvents(entries, "http_dependency_failed")
			if tc.wantLog {
				if len(failures) != 1 {
					t.Fatalf("http_dependency_failed 件数 = %d, want 1 (%s)", len(failures), e.logs.String())
				}
				cause, _ := failures[0]["cause"].(string)
				if !strings.Contains(cause, tc.wantCause) || failures[0]["operation"] != "get" || failures[0]["job_id"] != "12" {
					t.Fatalf("ログ項目が一致しない: %v", failures[0])
				}
			} else if len(failures) != 0 {
				t.Fatalf("503 で不要な http_dependency_failed が記録された: %v", failures)
			}
		})
	}
}

// TestStoppedAPI503DoesNotLogDependencyFailure は API.Stop 後の 503 で http_dependency_failed を記録しないことを確かめる。
func TestStoppedAPI503DoesNotLogDependencyFailure(t *testing.T) {
	e := newEnv(t)
	e.api.Stop()

	rec := e.serve(newRequest(http.MethodGet, "/jobs/1", ""))

	assertError(t, rec, http.StatusServiceUnavailable, "unavailable")
	entries := decodeLogs(t, e.logs.String())
	if len(filterEvents(entries, "http_dependency_failed")) != 0 {
		t.Fatalf("停止中 503 で不要な http_dependency_failed が記録された: %s", e.logs.String())
	}
	if len(filterEvents(entries, "http_request_rejected")) != 1 {
		t.Fatalf("http_request_rejected が記録されていない: %s", e.logs.String())
	}
}

// TestInputMarkersNotLeakedAcrossFlows は偽の依存先が受け取った入力を返す状態で、
// 受付・再送・照合・拒否・取消・障害の各ログと応答へ入力目印・トークンが出ないことを確かめる。
func TestInputMarkersNotLeakedAcrossFlows(t *testing.T) {
	const (
		promptMarker  = "marker-prompt-stdin-env-001"
		workDirMarker = "nested/deep"
		keyMarker     = "marker-idem-key-002"
	)

	e := newEnv(t)
	// 初回受付（fakeJobs デフォルトの Enqueue は受け取った入力をそのまま Job に載せて返す）。
	submitBody, err := json.Marshal(map[string]any{
		"type":           "review",
		"params":         map[string]string{"mode": "plan", "prompt": promptMarker},
		"workDir":        workDirMarker,
		"idempotencyKey": keyMarker,
	})
	if err != nil {
		t.Fatal(err)
	}
	recCreated := e.serve(newRequest(http.MethodPost, "/jobs", string(submitBody)))
	if recCreated.Code != http.StatusCreated {
		t.Fatalf("初回受付状態 = %d (%q)", recCreated.Code, recCreated.Body.String())
	}

	// 再送（Created=false で既存ジョブを返す）。
	e.jobs.enqueue = func(input queue.Submission) (queue.EnqueueResult, error) {
		job := queuedJob("1", input.Type)
		job.Submission = input
		return queue.EnqueueResult{Job: job, Created: false}, nil
	}
	recResend := e.serve(newRequest(http.MethodPost, "/jobs", string(submitBody)))
	if recResend.Code != http.StatusOK {
		t.Fatalf("再送状態 = %d (%q)", recResend.Code, recResend.Body.String())
	}

	// 投入失敗（500）。
	e.jobs.enqueue = func(queue.Submission) (queue.EnqueueResult, error) {
		return queue.EnqueueResult{}, errors.New("queue: disk full")
	}
	recSubmitErr := e.serve(newRequest(http.MethodPost, "/jobs", string(submitBody)))
	assertError(t, recSubmitErr, http.StatusInternalServerError, "internal")

	// 不在ディレクトリでの再送照合失敗（503 ErrBusy）。
	if err := os.Remove(filepath.Join(e.baseDir, "nested", "deep")); err != nil {
		t.Fatal(err)
	}
	e.jobs.match = func(queue.Submission) (queue.Job, error) {
		return queue.Job{}, queue.ErrBusy
	}
	recMatchErr := e.serve(newRequest(http.MethodPost, "/jobs", string(submitBody)))
	assertError(t, recMatchErr, http.StatusServiceUnavailable, "unavailable")

	// 取消（202）と取消失敗（500）。
	e.canceler.cancel = func(id string) (queue.Job, queue.CancelDisposition, error) {
		job := runningJob(id, true)
		job.Params = map[string]string{"mode": "plan", "prompt": promptMarker}
		job.WorkDir = workDirMarker
		job.IdempotencyKey = ptr(keyMarker)
		return job, queue.CancelRequested, nil
	}
	recCancelOK := e.serve(newRequest(http.MethodPost, "/jobs/1/cancel", ""))
	if recCancelOK.Code != http.StatusAccepted {
		t.Fatalf("取消状態 = %d", recCancelOK.Code)
	}
	e.canceler.cancel = func(string) (queue.Job, queue.CancelDisposition, error) {
		return queue.Job{}, 0, errors.New("queue: cancel failed")
	}
	recCancelErr := e.serve(newRequest(http.MethodPost, "/jobs/1/cancel", ""))
	assertError(t, recCancelErr, http.StatusInternalServerError, "internal")

	// 目印が実際に依存先へ渡ったことを確認する。
	if len(e.jobs.submissions) < 1 || e.jobs.submissions[0].Params["prompt"] != promptMarker {
		t.Fatalf("目印が Enqueue へ渡っていない: %+v", e.jobs.submissions)
	}
	if len(e.jobs.matches) < 1 || e.jobs.matches[0].Params["prompt"] != promptMarker {
		t.Fatalf("目印が MatchSubmission へ渡っていない: %+v", e.jobs.matches)
	}

	outputs := []string{
		recCreated.Body.String(),
		recResend.Body.String(),
		recSubmitErr.Body.String(),
		recMatchErr.Body.String(),
		recCancelOK.Body.String(),
		recCancelErr.Body.String(),
		e.logs.String(),
	}
	for _, out := range outputs {
		for _, marker := range []string{testToken, promptMarker, workDirMarker, keyMarker, e.root} {
			if strings.Contains(out, marker) {
				t.Fatalf("秘密・入力目印 %q が出力された: %q", marker, out)
			}
		}
	}
}
