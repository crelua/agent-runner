package httpapi_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/crelua/agent-runner/internal/queue"
)

// 応答の項目集合は D06 のジョブ表現と完全一致し、入力・ダイジェストを含まない。
var wantJobFields = []string{
	"id", "type", "state", "createdAt", "startedAt", "finishedAt",
	"exitCode", "errorCode", "logRef", "truncated", "cancelRequested",
}

func assertJobFields(t *testing.T, obj map[string]any) {
	t.Helper()

	if len(obj) != len(wantJobFields) {
		t.Fatalf("項目数 = %d, want %d: %v", len(obj), len(wantJobFields), obj)
	}
	for _, name := range wantJobFields {
		if _, ok := obj[name]; !ok {
			t.Fatalf("項目 %s がない: %v", name, obj)
		}
	}
}

func TestGetJobRepresentationByState(t *testing.T) {
	succeeded := finishedJob("3", queue.Succeeded)
	succeeded.ExitCode = ptr(0)
	succeeded.LogRef = ptr("3.log")
	succeeded.Truncated = true
	failed := finishedJob("4", queue.Failed)
	failed.ExitCode = ptr(2)
	failed.ErrorCode = ptr("exit_nonzero")
	failed.LogRef = ptr("4.log")
	interrupted := finishedJob("5", queue.Failed)
	interrupted.ErrorCode = ptr("interrupted")
	canceledQueued := queuedJob("6", "review")
	canceledQueued.State = queue.Canceled
	canceledQueued.FinishedAt = ptr(testFinished)

	cases := []struct {
		name string
		job  queue.Job
		want map[string]any
	}{
		{"queued", queuedJob("1", "review"), map[string]any{
			"id": "1", "type": "review", "state": "queued", "createdAt": wantCreated,
			"startedAt": nil, "finishedAt": nil, "exitCode": nil, "errorCode": nil, "logRef": nil,
			"truncated": false, "cancelRequested": false,
		}},
		{"running", runningJob("2", false), map[string]any{
			"id": "2", "state": "running", "startedAt": wantStarted, "finishedAt": nil,
			"exitCode": nil, "errorCode": nil, "logRef": nil, "cancelRequested": false,
		}},
		{"running 取消要求中", runningJob("2", true), map[string]any{
			"state": "running", "cancelRequested": true,
		}},
		{"succeeded", succeeded, map[string]any{
			"state": "succeeded", "startedAt": wantStarted, "finishedAt": wantFinished,
			"exitCode": "0", "errorCode": nil, "logRef": "3.log", "truncated": true,
		}},
		{"failed", failed, map[string]any{
			"state": "failed", "exitCode": "2", "errorCode": "exit_nonzero", "logRef": "4.log",
		}},
		{"failed interrupted", interrupted, map[string]any{
			"state": "failed", "exitCode": nil, "errorCode": "interrupted", "logRef": nil,
		}},
		{"待機中に canceled", canceledQueued, map[string]any{
			"state": "canceled", "startedAt": nil, "finishedAt": wantFinished, "cancelRequested": false,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.jobs.get = func(string) (queue.Job, error) { return tc.job, nil }

			rec := e.serve(newRequest(http.MethodGet, "/jobs/"+tc.job.ID, ""))

			if rec.Code != http.StatusOK {
				t.Fatalf("状態 = %d（本文 %q）", rec.Code, rec.Body.String())
			}
			assertJSONHeaders(t, rec.Result().Header)
			obj := decodeObject(t, rec.Body.Bytes())
			assertJobFields(t, obj)
			for name, want := range tc.want {
				assertField(t, obj, name, want)
			}
			if e.jobs.gets[0] != tc.job.ID {
				t.Fatalf("照会 id = %q", e.jobs.gets[0])
			}
		})
	}
}

// assertField は JSON の値を比較する。数値は json.Number の文字列表現で比較する。
func assertField(t *testing.T, obj map[string]any, name string, want any) {
	t.Helper()

	got := obj[name]
	if n, ok := got.(interface{ String() string }); ok {
		got = n.String()
	}
	if got != want {
		t.Fatalf("%s = %#v, want %#v", name, got, want)
	}
}

// 取消要求フラグは実行中に限り true と表現する（依存先が終端で true を返しても false）。
func TestCancelRequestedOnlyWhileRunning(t *testing.T) {
	for _, state := range []queue.State{queue.Queued, queue.Succeeded, queue.Failed, queue.Canceled} {
		t.Run(string(state), func(t *testing.T) {
			e := newEnv(t)
			job := finishedJob("8", state)
			job.CancelRequested = true
			e.jobs.get = func(string) (queue.Job, error) { return job, nil }

			rec := e.serve(newRequest(http.MethodGet, "/jobs/8", ""))

			assertField(t, decodeObject(t, rec.Body.Bytes()), "cancelRequested", false)
		})
	}
}

func TestResponseExcludesInputs(t *testing.T) {
	e := newEnv(t)
	e.jobs.get = func(string) (queue.Job, error) { return queuedJob("1", "review"), nil }

	rec := e.serve(newRequest(http.MethodGet, "/jobs/1", ""))

	for _, leak := range []string{"secret-param-value", "secret-idempotency-key", "nested/deep", "digest-value"} {
		if strings.Contains(rec.Body.String(), leak) {
			t.Fatalf("入力 %q が応答に含まれた: %q", leak, rec.Body.String())
		}
	}
}

func TestGetFailures(t *testing.T) {
	rawSQL := errors.New("SQL logic error: disk I/O at /secret/path/queue.db")
	cases := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"不明 id", wrap(queue.ErrNotFound, rawSQL), 404, "not_found"},
		{"busy", wrap(queue.ErrBusy, rawSQL), 503, "unavailable"},
		{"commit 未確認", wrap(queue.ErrCommit, rawSQL), 503, "unavailable"},
		{"その他", rawSQL, 500, "internal"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.jobs.get = func(string) (queue.Job, error) { return queue.Job{}, tc.err }

			rec := e.serve(newRequest(http.MethodGet, "/jobs/1", ""))

			assertError(t, rec, tc.status, tc.code)
			assertNoRawError(t, rec.Body.String(), e.logs.String())
		})
	}
}

// 取消5区分（待機取消・実行中受理・既終端・不明 id・一時失敗）の HTTP 写像。
func TestCancelDispositionMapping(t *testing.T) {
	canceled := queuedJob("5", "review")
	canceled.State = queue.Canceled
	canceled.FinishedAt = ptr(testFinished)
	succeeded := finishedJob("5", queue.Succeeded)

	cases := []struct {
		name        string
		job         queue.Job
		disposition queue.CancelDisposition
		err         error
		status      int
		state       string
		requested   bool
	}{
		{"待機取消", canceled, queue.CanceledQueued, nil, 200, "canceled", false},
		{"実行中要求受理", runningJob("5", true), queue.CancelRequested, nil, 202, "running", true},
		{"既終端", succeeded, queue.AlreadyTerminal, nil, 200, "succeeded", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.canceler.cancel = func(string) (queue.Job, queue.CancelDisposition, error) {
				return tc.job, tc.disposition, tc.err
			}

			rec := e.serve(newRequest(http.MethodPost, "/jobs/5/cancel", ""))

			if rec.Code != tc.status {
				t.Fatalf("状態 = %d, want %d（本文 %q）", rec.Code, tc.status, rec.Body.String())
			}
			obj := decodeObject(t, rec.Body.Bytes())
			assertJobFields(t, obj)
			assertField(t, obj, "id", "5")
			assertField(t, obj, "state", tc.state)
			assertField(t, obj, "cancelRequested", tc.requested)
			if e.canceler.calls() != 1 || e.canceler.ids[0] != "5" {
				t.Fatalf("取消呼出 = %v", e.canceler.ids)
			}
		})
	}
}

func TestCancelFailures(t *testing.T) {
	rawSQL := errors.New("SQL logic error: at /secret/path/queue.db")
	cases := []struct {
		name        string
		disposition queue.CancelDisposition
		err         error
		status      int
		code        string
	}{
		{"不明 id", 0, wrap(queue.ErrNotFound, rawSQL), 404, "not_found"},
		{"一時失敗 busy", 0, wrap(queue.ErrBusy, rawSQL), 503, "unavailable"},
		{"一時失敗 commit 未確認", 0, wrap(queue.ErrCommit, rawSQL), 503, "unavailable"},
		{"一時失敗 停止中", 0, wrap(errUnavailable(), rawSQL), 503, "unavailable"},
		{"契約外のエラー", 0, rawSQL, 500, "internal"},
		{"契約外の区分", queue.CancelDisposition(99), nil, 500, "internal"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.canceler.cancel = func(id string) (queue.Job, queue.CancelDisposition, error) {
				return runningJob(id, true), tc.disposition, tc.err
			}

			rec := e.serve(newRequest(http.MethodPost, "/jobs/5/cancel", ""))

			assertError(t, rec, tc.status, tc.code)
			assertNoRawError(t, rec.Body.String(), e.logs.String())
			if e.canceler.calls() != 1 {
				t.Fatalf("取消呼出回数 = %d, want 1", e.canceler.calls())
			}
		})
	}
}

func TestCancelRejectsBody(t *testing.T) {
	for name, chunked := range map[string]bool{"長さ申告あり": false, "長さ不明": true} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			req := newRequest(http.MethodPost, "/jobs/5/cancel", "{}")
			if chunked {
				req.ContentLength = -1
			}

			rec := e.serve(req)

			assertError(t, rec, http.StatusBadRequest, "invalid_request")
			if n := e.sideEffects(); n != 0 {
				t.Fatalf("依存先が %d 回呼ばれた", n)
			}
		})
	}
}
