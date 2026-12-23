package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/crelua/agent-runner/internal/httpapi"
	"github.com/crelua/agent-runner/internal/jobdef"
	"github.com/crelua/agent-runner/internal/queue"
)

// 仕様の値は製品定数を参照せず、テスト側で独立に定める。
const (
	testAddr   = "127.0.0.1:18080"
	testOrigin = "http://127.0.0.1:18080"
	testToken  = "dummy-token-0123456789"
)

// fixture は実体のある一時ディレクトリに作った固定実行ファイル・基底ディレクトリと、
// それを参照する検証済みジョブ定義を保持する。
type fixture struct {
	root       string
	baseDir    string
	executable string
	defs       *jobdef.Set
}

// newFixture は root/base（基底）、root/base/nested/deep、root/outside、
// 基底外を指す root/base/escape（シンボリックリンク）と固定実行ファイルを作り、
// 種別 review（列挙 mode と自由文字列 prompt）と noparams を定義する。
func newFixture(t *testing.T) fixture {
	t.Helper()

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal("一時ディレクトリを正規化できない")
	}
	f := fixture{
		root:       root,
		baseDir:    filepath.Join(root, "base"),
		executable: filepath.Join(root, "bin", "tool"),
	}
	for _, dir := range []string{
		filepath.Join(f.baseDir, "nested", "deep"),
		filepath.Join(root, "outside"),
		filepath.Join(root, "bin"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal("一時ディレクトリを作成できない")
		}
	}
	if err := os.WriteFile(f.executable, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal("一時実行ファイルを作成できない")
	}
	if err := os.Symlink(filepath.Join(root, "outside"), filepath.Join(f.baseDir, "escape")); err != nil {
		t.Fatal("シンボリックリンクを作成できない")
	}

	data, err := json.Marshal(map[string]any{"jobs": map[string]any{
		"review": map[string]any{
			"executable":     f.executable,
			"baseDir":        f.baseDir,
			"args":           []any{"run", "{{mode}}"},
			"stdinTemplate":  "prompt: {{prompt}}\n",
			"parameters":     map[string]any{"mode": []any{"plan", "review"}, "prompt": nil},
			"envAllow":       []any{"PATH"},
			"timeoutSeconds": 60,
		},
		"noparams": map[string]any{
			"executable":     f.executable,
			"baseDir":        f.baseDir,
			"args":           []any{"status"},
			"parameters":     map[string]any{},
			"envAllow":       []any{},
			"timeoutSeconds": 10,
		},
	}})
	if err != nil {
		t.Fatal("定義を JSON に変換できない")
	}
	f.defs, err = jobdef.Parse(data)
	if err != nil {
		t.Fatalf("テスト用定義が受理されない: %v", err)
	}
	return f
}

// digest は種別の定義ダイジェストを返す。
func (f fixture) digest(t *testing.T, jobType string) string {
	t.Helper()

	def, ok := f.defs.Lookup(jobType)
	if !ok {
		t.Fatalf("種別 %s が定義されていない", jobType)
	}
	return def.Digest()
}

// fakeJobs は投入・照合・照会の呼出を記録する依存先。応答は関数で差し替える。
type fakeJobs struct {
	mu          sync.Mutex
	submissions []queue.Submission
	matches     []queue.Submission
	gets        []string
	enqueue     func(queue.Submission) (queue.EnqueueResult, error)
	match       func(queue.Submission) (queue.Job, error)
	get         func(string) (queue.Job, error)
}

func (f *fakeJobs) Enqueue(_ context.Context, input queue.Submission) (queue.EnqueueResult, error) {
	f.mu.Lock()
	f.submissions = append(f.submissions, input)
	f.mu.Unlock()
	if f.enqueue == nil {
		job := queuedJob("1", input.Type)
		job.Submission = input
		return queue.EnqueueResult{Job: job, Created: true}, nil
	}
	return f.enqueue(input)
}

func (f *fakeJobs) MatchSubmission(_ context.Context, input queue.Submission) (queue.Job, error) {
	f.mu.Lock()
	f.matches = append(f.matches, input)
	f.mu.Unlock()
	if f.match == nil {
		return queue.Job{}, queue.ErrNotFound
	}
	return f.match(input)
}

func (f *fakeJobs) Get(_ context.Context, id string) (queue.Job, error) {
	f.mu.Lock()
	f.gets = append(f.gets, id)
	f.mu.Unlock()
	if f.get == nil {
		return queue.Job{}, queue.ErrNotFound
	}
	return f.get(id)
}

func (f *fakeJobs) calls() (enqueues, gets int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.submissions), len(f.gets)
}

// fakeCanceler はワーカーの取消操作の呼出を記録する依存先。
type fakeCanceler struct {
	mu     sync.Mutex
	ids    []string
	cancel func(string) (queue.Job, queue.CancelDisposition, error)
}

func (f *fakeCanceler) Cancel(_ context.Context, id string) (queue.Job, queue.CancelDisposition, error) {
	f.mu.Lock()
	f.ids = append(f.ids, id)
	f.mu.Unlock()
	if f.cancel == nil {
		return queue.Job{}, 0, queue.ErrNotFound
	}
	return f.cancel(id)
}

func (f *fakeCanceler) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.ids)
}

// env はテスト対象の API と依存先、ログの記録先をまとめる。
type env struct {
	fixture
	api      *httpapi.API
	jobs     *fakeJobs
	canceler *fakeCanceler
	logs     *syncBuffer
}

func newEnv(t *testing.T) *env {
	t.Helper()

	e := &env{
		fixture:  newFixture(t),
		jobs:     &fakeJobs{},
		canceler: &fakeCanceler{},
		logs:     &syncBuffer{},
	}
	api, err := httpapi.New(httpapi.Options{
		Addr:        testAddr,
		Token:       testToken,
		Definitions: e.defs,
		Jobs:        e.jobs,
		Canceler:    e.canceler,
		Logger:      slog.New(slog.NewJSONHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	if err != nil {
		t.Fatalf("API を作成できない: %v", err)
	}
	e.api = api
	return e
}

// sideEffects は依存先（投入・照合・照会・取消）の呼出回数の合計を返す。
func (e *env) sideEffects() int {
	e.jobs.mu.Lock()
	jobCalls := len(e.jobs.submissions) + len(e.jobs.matches) + len(e.jobs.gets)
	e.jobs.mu.Unlock()
	return jobCalls + e.canceler.calls()
}

// newRequest は正しい Host・Bearer を持つ要求を作る。Origin は付けない。
func newRequest(method, target, body string) *http.Request {
	req := httptest.NewRequest(method, target, bytes.NewBufferString(body))
	req.Host = testAddr
	req.Header.Set("Authorization", "Bearer "+testToken)
	if method == http.MethodPost && target == "/jobs" {
		req.Header.Set("Content-Type", "application/json")
	}
	return req
}

func (e *env) serve(req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	e.api.ServeHTTP(rec, req)
	return rec
}

// errorCode はエラー応答の本文が {"error":{"code":...}} だけであることを確認して code を返す。
func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()

	var body map[string]map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("エラー応答が JSON でない: %q", rec.Body.String())
	}
	errObj, ok := body["error"]
	if len(body) != 1 || !ok {
		t.Fatalf("エラー応答の形が不正: %q", rec.Body.String())
	}
	// code 以外に許すのは冪等衝突の id だけとする。
	_, hasID := errObj["id"]
	if allowed := len(errObj) == 1 || (len(errObj) == 2 && hasID); !allowed {
		t.Fatalf("エラー応答の項目が不正: %q", rec.Body.String())
	}
	return errObj["code"]
}

// assertError は状態とエラーコードを確認する。
func assertError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()

	if rec.Code != status {
		t.Fatalf("状態 = %d, want %d（本文 %q）", rec.Code, status, rec.Body.String())
	}
	if got := errorCode(t, rec); got != code {
		t.Fatalf("エラーコード = %q, want %q", got, code)
	}
	assertJSONHeaders(t, rec.Result().Header)
}

// assertJSONHeaders は JSON 応答であり CORS 許可ヘッダを持たないことを確認する。
func assertJSONHeaders(t *testing.T, header http.Header) {
	t.Helper()

	if got := header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q", got)
	}
	for name := range header {
		if len(name) >= len("Access-Control-") && http.CanonicalHeaderKey(name[:len("Access-Control-")]) == "Access-Control-" {
			t.Fatalf("CORS ヘッダ %s が付与された", name)
		}
	}
}

// decodeObject は応答本文を JSON オブジェクトとして読む。
func decodeObject(t *testing.T, body []byte) map[string]any {
	t.Helper()

	var obj map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&obj); err != nil {
		t.Fatalf("応答が JSON オブジェクトでない: %q", body)
	}
	if _, err := dec.Token(); err != io.EOF {
		t.Fatalf("応答に後続データがある: %q", body)
	}
	return obj
}

// syncBuffer は並行に書き込まれるログを記録する。
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
