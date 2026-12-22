package httpapi_test

import (
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crelua/agent-runner/internal/queue"
)

func TestSubmitMatchesRejectedWorkDir(t *testing.T) {
	cases := []struct {
		name, workDir, normalized string
		replaceWithFile           bool
	}{
		{"消失と表記の差", "nested//./deep/", "nested/deep", false},
		{"ファイルに置き換わった", "nested/deep", "nested/deep", true},
		{"基底外リンク", "./escape", "escape", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			dir := filepath.Join(e.baseDir, "nested", "deep")
			if err := os.Remove(dir); err != nil {
				t.Fatal(err)
			}
			if tc.replaceWithFile {
				if err := os.WriteFile(dir, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			e.jobs.match = func(queue.Submission) (queue.Job, error) {
				return runningJob("42", true), nil
			}
			body := `{"type":"review","params":{"mode":"plan","prompt":"input-marker"},"workDir":"` + tc.workDir + `","idempotencyKey":"key-marker"}`

			rec := e.serve(newRequest(http.MethodPost, "/jobs", body))

			if rec.Code != http.StatusOK {
				t.Fatalf("再送の状態 = %d（本文 %q）", rec.Code, rec.Body.String())
			}
			assertJSONHeaders(t, rec.Result().Header)
			obj := decodeObject(t, rec.Body.Bytes())
			assertJobFields(t, obj)
			assertField(t, obj, "id", "42")
			assertField(t, obj, "state", "running")
			assertField(t, obj, "cancelRequested", true)
			e.assertMatchOnly(t, "review", tc.normalized, "key-marker", map[string]string{"mode": "plan", "prompt": "input-marker"})
			assertMatchOutputRedacted(t, rec.Body.String(), e.logs.String(), tc.normalized, e.root)
		})
	}
}

func TestSubmitRejectedWorkDirConflict(t *testing.T) {
	cases := []struct {
		name, input, jobType, workDir string
		params                        map[string]string
	}{
		{"種別違い", `"type":"noparams","params":{},"workDir":"missing"`, "noparams", "missing", nil},
		{"パラメータ違い", `"type":"review","params":{"mode":"review","prompt":"input-marker"},"workDir":"missing"`, "review", "missing", map[string]string{"mode": "review", "prompt": "input-marker"}},
		{"作業ディレクトリ違い", `"type":"review","params":{"mode":"plan","prompt":"input-marker"},"workDir":"./different"`, "review", "different", map[string]string{"mode": "plan", "prompt": "input-marker"}},
		{"基底外リンクと内容違い", `"type":"review","params":{"mode":"plan","prompt":"input-marker"},"workDir":"escape"`, "review", "escape", map[string]string{"mode": "plan", "prompt": "input-marker"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.jobs.match = func(queue.Submission) (queue.Job, error) {
				return queue.Job{}, &queue.IdempotencyConflict{ExistingID: "42"}
			}
			body := `{` + tc.input + `,"idempotencyKey":"key-marker"}`

			rec := e.serve(newRequest(http.MethodPost, "/jobs", body))

			assertError(t, rec, 409, "idempotency_conflict")
			assertField(t, decodeObject(t, rec.Body.Bytes())["error"].(map[string]any), "id", "42")
			e.assertMatchOnly(t, tc.jobType, tc.workDir, "key-marker", tc.params)
			assertMatchOutputRedacted(t, rec.Body.String(), e.logs.String(), tc.workDir, e.root)
		})
	}
}

func TestSubmitRejectedWorkDirUnusedKey(t *testing.T) {
	for _, workDir := range []string{"missing", "escape"} {
		t.Run(workDir, func(t *testing.T) {
			e := newEnv(t)
			body := `{"type":"noparams","params":{},"workDir":"` + workDir + `","idempotencyKey":"key-marker"}`

			rec := e.serve(newRequest(http.MethodPost, "/jobs", body))

			assertError(t, rec, 400, "invalid_workdir")
			e.assertMatchOnly(t, "noparams", workDir, "key-marker", nil)
			assertMatchOutputRedacted(t, rec.Body.String(), e.logs.String(), e.root)
		})
	}
}

func TestSubmitSkipsMatchForIneligibleRequests(t *testing.T) {
	cases := []struct {
		name, body, code string
	}{
		{"キーなし", `{"type":"noparams","params":{},"workDir":"missing"}`, "invalid_workdir"},
		{"絶対パス", `{"type":"noparams","params":{},"workDir":"/tmp","idempotencyKey":"key-marker"}`, "invalid_workdir"},
		{"NUL", `{"type":"noparams","params":{},"workDir":"nested\u0000","idempotencyKey":"key-marker"}`, "invalid_workdir"},
		{"未登録種別が先", `{"type":"unknown","params":{},"workDir":"nested/deep/..","idempotencyKey":"key-marker"}`, "unknown_type"},
		{"不正な params が先", `{"type":"review","params":{},"workDir":"nested/deep/..","idempotencyKey":"key-marker"}`, "invalid_params"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)

			rec := e.serve(newRequest(http.MethodPost, "/jobs", tc.body))

			assertError(t, rec, 400, tc.code)
			if n := e.sideEffects(); n != 0 {
				t.Fatalf("依存先が %d 回呼ばれた", n)
			}
		})
	}
}

func TestSubmitRejectedWorkDirMatchFailures(t *testing.T) {
	raw := errors.New("SQL logic error: no such table: jobs at /secret/path/queue.db")
	cases := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"busy", wrap(queue.ErrBusy, raw), 503, "unavailable"},
		{"commit 未確認", wrap(queue.ErrCommit, raw), 503, "unavailable"},
		{"その他", raw, 500, "internal"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.jobs.match = func(queue.Submission) (queue.Job, error) {
				return queue.Job{}, tc.err
			}
			body := `{"type":"review","params":{"mode":"plan","prompt":"input-marker"},"workDir":"missing","idempotencyKey":"key-marker"}`

			rec := e.serve(newRequest(http.MethodPost, "/jobs", body))

			assertError(t, rec, tc.status, tc.code)
			e.assertMatchOnly(t, "review", "missing", "key-marker", map[string]string{"mode": "plan", "prompt": "input-marker"})
			assertNoRawError(t, rec.Body.String(), e.logs.String())
			assertMatchOutputRedacted(t, rec.Body.String(), e.logs.String(), e.root)
		})
	}
}

func TestSubmitParentComponentUsesNormalPathUntilWorkDirIsGone(t *testing.T) {
	e := newEnv(t)
	job := queuedJob("42", "review")
	e.jobs.enqueue = func(queue.Submission) (queue.EnqueueResult, error) {
		return queue.EnqueueResult{Job: job, Created: true}, nil
	}
	body := `{"type":"review","params":{"mode":"plan","prompt":"input-marker"},"workDir":"nested/deep/..","idempotencyKey":"key-marker"}`

	first := e.serve(newRequest(http.MethodPost, "/jobs", body))
	e.jobs.enqueue = func(input queue.Submission) (queue.EnqueueResult, error) {
		if input.Params["mode"] == "review" {
			return queue.EnqueueResult{}, &queue.IdempotencyConflict{ExistingID: "42"}
		}
		return queue.EnqueueResult{Job: job}, nil
	}
	resend := e.serve(newRequest(http.MethodPost, "/jobs", body))
	different := strings.Replace(body, `"mode":"plan"`, `"mode":"review"`, 1)
	conflict := e.serve(newRequest(http.MethodPost, "/jobs", different))
	if err := os.Remove(filepath.Join(e.baseDir, "nested", "deep")); err != nil {
		t.Fatal(err)
	}
	missing := e.serve(newRequest(http.MethodPost, "/jobs", body))

	if first.Code != 201 || resend.Code != 200 {
		t.Fatalf("受付と再送の状態 = %d, %d", first.Code, resend.Code)
	}
	assertField(t, decodeObject(t, resend.Body.Bytes()), "id", "42")
	assertError(t, conflict, 409, "idempotency_conflict")
	assertError(t, missing, 400, "invalid_workdir")
	if len(e.jobs.submissions) != 3 || e.sideEffects() != 3 {
		t.Fatalf("投入 %d 回、依存先の呼出合計 %d 回", len(e.jobs.submissions), e.sideEffects())
	}
	for _, input := range e.jobs.submissions {
		if input.WorkDir != "nested" || input.DefinitionDigest != e.digest(t, "review") {
			t.Fatalf("投入内容 = %+v", input)
		}
	}
}

func (e *env) assertMatchOnly(t *testing.T, jobType, workDir, key string, params map[string]string) {
	t.Helper()
	if len(e.jobs.matches) != 1 || e.sideEffects() != 1 {
		t.Fatalf("照合 %d 回、依存先の呼出合計 %d 回", len(e.jobs.matches), e.sideEffects())
	}
	got := e.jobs.matches[0]
	if got.Type != jobType || got.WorkDir != workDir || !maps.Equal(got.Params, params) {
		t.Fatalf("照合内容 = %+v, want type=%s workDir=%s params=%v", got, jobType, workDir, params)
	}
	if got.IdempotencyKey == nil || *got.IdempotencyKey != key {
		t.Fatalf("照合に渡すキーが %q ではない", key)
	}
}

func assertMatchOutputRedacted(t *testing.T, body, logs string, values ...string) {
	t.Helper()
	for _, value := range append(values, "input-marker", "key-marker") {
		if strings.Contains(body, value) || strings.Contains(logs, value) {
			t.Fatalf("値 %q が応答またはログに含まれた", value)
		}
	}
	if strings.Contains(logs, `"event":"job_submitted"`) {
		t.Fatal("照合が新規受付として記録された")
	}
}
