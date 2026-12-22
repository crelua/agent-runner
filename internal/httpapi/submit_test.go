package httpapi_test

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/crelua/agent-runner/internal/queue"
)

func TestSubmitCreated(t *testing.T) {
	e := newEnv(t)
	e.jobs.enqueue = func(input queue.Submission) (queue.EnqueueResult, error) {
		return queue.EnqueueResult{Job: queuedJob("42", input.Type), Created: true}, nil
	}
	body := `{"type":"review","params":{"mode":"plan","prompt":"hello"},"workDir":"nested/./deep","idempotencyKey":"k-1"}`

	rec := e.serve(newRequest(http.MethodPost, "/jobs", body))

	if rec.Code != http.StatusCreated {
		t.Fatalf("状態 = %d（本文 %q）", rec.Code, rec.Body.String())
	}
	assertJSONHeaders(t, rec.Result().Header)
	if len(e.jobs.submissions) != 1 {
		t.Fatalf("投入回数 = %d", len(e.jobs.submissions))
	}
	got := e.jobs.submissions[0]
	if got.Type != "review" || got.WorkDir != "nested/deep" || got.DefinitionDigest != e.digest(t, "review") {
		t.Fatalf("投入内容 = %+v", got)
	}
	if !maps.Equal(got.Params, map[string]string{"mode": "plan", "prompt": "hello"}) {
		t.Fatalf("params = %v", got.Params)
	}
	if got.IdempotencyKey == nil || *got.IdempotencyKey != "k-1" {
		t.Fatalf("冪等キー = %v", got.IdempotencyKey)
	}
	obj := decodeObject(t, rec.Body.Bytes())
	if obj["id"] != "42" || obj["state"] != "queued" || obj["type"] != "review" {
		t.Fatalf("応答 = %q", rec.Body.String())
	}
}

// workDir 省略時は基底自身（"."）、冪等キー省略時は nil を渡す。
func TestSubmitDefaults(t *testing.T) {
	e := newEnv(t)

	rec := e.serve(newRequest(http.MethodPost, "/jobs", `{"type":"noparams","params":{}}`))

	if rec.Code != http.StatusCreated {
		t.Fatalf("状態 = %d（本文 %q）", rec.Code, rec.Body.String())
	}
	got := e.jobs.submissions[0]
	if got.WorkDir != "." || got.IdempotencyKey != nil || len(got.Params) != 0 {
		t.Fatalf("投入内容 = %+v", got)
	}
}

func TestSubmitResendReturnsExisting(t *testing.T) {
	e := newEnv(t)
	e.jobs.enqueue = func(queue.Submission) (queue.EnqueueResult, error) {
		return queue.EnqueueResult{Job: runningJob("9", false), Created: false}, nil
	}

	rec := e.serve(newRequest(http.MethodPost, "/jobs", `{"type":"noparams","params":{},"idempotencyKey":"k"}`))

	if rec.Code != http.StatusOK {
		t.Fatalf("状態 = %d（本文 %q）", rec.Code, rec.Body.String())
	}
	obj := decodeObject(t, rec.Body.Bytes())
	if obj["id"] != "9" || obj["state"] != "running" {
		t.Fatalf("応答 = %q", rec.Body.String())
	}
}

func TestSubmitIdempotencyConflict(t *testing.T) {
	e := newEnv(t)
	e.jobs.enqueue = func(queue.Submission) (queue.EnqueueResult, error) {
		return queue.EnqueueResult{}, &queue.IdempotencyConflict{ExistingID: "17"}
	}

	rec := e.serve(newRequest(http.MethodPost, "/jobs", `{"type":"noparams","params":{},"idempotencyKey":"k"}`))

	assertError(t, rec, http.StatusConflict, "idempotency_conflict")
	var body struct {
		Error struct {
			ID string `json:"id"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Error.ID != "17" {
		t.Fatalf("既存 id が併記されない: %q", rec.Body.String())
	}
}

// 冪等衝突以外のエラーには id を併記しない。
func TestErrorWithoutID(t *testing.T) {
	e := newEnv(t)

	rec := e.serve(newRequest(http.MethodPost, "/jobs", `{"type":"missing","params":{}}`))

	if strings.Contains(rec.Body.String(), `"id"`) {
		t.Fatalf("id が併記された: %q", rec.Body.String())
	}
}

func TestSubmitContentType(t *testing.T) {
	cases := []struct {
		name   string
		values []string
		status int
	}{
		{"charset 付き", []string{"application/json; charset=utf-8"}, 201},
		{"charset 大文字", []string{"Application/JSON; Charset=UTF-8"}, 201},
		{"欠落", nil, 415},
		{"text/plain", []string{"text/plain"}, 415},
		{"form", []string{"application/x-www-form-urlencoded"}, 415},
		{"json 派生", []string{"application/json-patch+json"}, 415},
		{"別 charset", []string{"application/json; charset=iso-8859-1"}, 415},
		{"未知の引数", []string{"application/json; boundary=x"}, 415},
		{"不正な形式", []string{"application/json;;"}, 415},
		{"複数", []string{"application/json", "application/json"}, 415},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			req := newRequest(http.MethodPost, "/jobs", `{"type":"noparams","params":{}}`)
			req.Header.Del("Content-Type")
			for _, v := range tc.values {
				req.Header.Add("Content-Type", v)
			}

			rec := e.serve(req)

			if rec.Code != tc.status {
				t.Fatalf("状態 = %d, want %d", rec.Code, tc.status)
			}
			if tc.status == 415 {
				assertError(t, rec, 415, "unsupported_media_type")
				if n := e.sideEffects(); n != 0 {
					t.Fatalf("依存先が %d 回呼ばれた", n)
				}
			}
		})
	}
}

// bodyOfSize は prompt を詰めて、ちょうど size バイトの有効な投入本文を作る。
func bodyOfSize(t *testing.T, size int) string {
	t.Helper()

	prefix := `{"type":"review","params":{"mode":"plan","prompt":"`
	suffix := `"}}`
	pad := size - len(prefix) - len(suffix)
	if pad < 0 {
		t.Fatal("サイズが小さすぎる")
	}
	return prefix + strings.Repeat("a", pad) + suffix
}

func TestSubmitBodySizeBoundary(t *testing.T) {
	cases := []struct {
		name    string
		size    int
		chunked bool
		status  int
	}{
		{"上限ちょうど", 65536, false, 201},
		{"上限超過", 65537, false, 413},
		{"長さ不明で上限ちょうど", 65536, true, 201},
		{"長さ不明で上限超過", 65537, true, 413},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			req := newRequest(http.MethodPost, "/jobs", bodyOfSize(t, tc.size))
			if tc.chunked {
				req.ContentLength = -1
			}

			rec := e.serve(req)

			if rec.Code != tc.status {
				t.Fatalf("状態 = %d, want %d", rec.Code, tc.status)
			}
			if tc.status == 413 {
				assertError(t, rec, 413, "payload_too_large")
				if n := e.sideEffects(); n != 0 {
					t.Fatalf("依存先が %d 回呼ばれた", n)
				}
			}
		})
	}
}

// 申告長が上限を超える要求は本文を読まずに 413 とする。
func TestSubmitDeclaredLengthTooLarge(t *testing.T) {
	e := newEnv(t)
	req := newRequest(http.MethodPost, "/jobs", `{"type":"noparams","params":{}}`)
	req.ContentLength = 65537

	rec := e.serve(req)

	assertError(t, rec, 413, "payload_too_large")
}

func TestSubmitMalformedJSON(t *testing.T) {
	cases := map[string]string{
		"空":               ``,
		"空白のみ":            `   `,
		"null":            `null`,
		"配列":              `[{"type":"noparams","params":{}}]`,
		"文字列":             `"x"`,
		"構文不正":            `{"type":"noparams","params":{}`,
		"後続データ":           `{"type":"noparams","params":{}} {}`,
		"後続ゴミ":            `{"type":"noparams","params":{}}x`,
		"未知フィールド":         `{"type":"noparams","params":{},"extra":1}`,
		"大文字違いのフィールド":     `{"Type":"noparams","params":{}}`,
		"大文字違いの重複":        `{"type":"noparams","Type":"review","params":{}}`,
		"重複フィールド":         `{"type":"noparams","type":"noparams","params":{}}`,
		"params 内の重複":     `{"type":"review","params":{"mode":"plan","mode":"review","prompt":"x"}}`,
		"type 欠落":         `{"params":{}}`,
		"params 欠落":       `{"type":"noparams"}`,
		"type が null":     `{"type":null,"params":{}}`,
		"type が数値":        `{"type":1,"params":{}}`,
		"params が null":   `{"type":"noparams","params":null}`,
		"params が配列":      `{"type":"noparams","params":[]}`,
		"params 値が数値":     `{"type":"review","params":{"mode":"plan","prompt":1}}`,
		"params 値が null":  `{"type":"review","params":{"mode":"plan","prompt":null}}`,
		"params 値がオブジェクト": `{"type":"review","params":{"mode":"plan","prompt":{}}}`,
		"workDir が空文字":    `{"type":"noparams","params":{},"workDir":""}`,
		"workDir が null":  `{"type":"noparams","params":{},"workDir":null}`,
		"workDir が数値":     `{"type":"noparams","params":{},"workDir":1}`,
		"キーが空文字":          `{"type":"noparams","params":{},"idempotencyKey":""}`,
		"キーが null":        `{"type":"noparams","params":{},"idempotencyKey":null}`,
		"キーが数値":           `{"type":"noparams","params":{},"idempotencyKey":5}`,
		"キーに NUL":         `{"type":"noparams","params":{},"idempotencyKey":"a\u0000b"}`,
		"不正な UTF-8":       "{\"type\":\"review\",\"params\":{\"mode\":\"plan\",\"prompt\":\"\xff\"}}",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)

			rec := e.serve(newRequest(http.MethodPost, "/jobs", body))

			assertError(t, rec, http.StatusBadRequest, "invalid_request")
			if n := e.sideEffects(); n != 0 {
				t.Fatalf("依存先が %d 回呼ばれた", n)
			}
		})
	}
}

func TestSubmitDefinitionRejections(t *testing.T) {
	cases := []struct {
		name, body, code string
	}{
		{"未登録種別", `{"type":"unknown","params":{}}`, "unknown_type"},
		{"種別の大文字違い", `{"type":"Review","params":{"mode":"plan","prompt":"x"}}`, "unknown_type"},
		{"空の種別", `{"type":"","params":{}}`, "unknown_type"},
		{"パラメータ不足", `{"type":"review","params":{"mode":"plan"}}`, "invalid_params"},
		{"パラメータ過剰", `{"type":"review","params":{"mode":"plan","prompt":"x","extra":"y"}}`, "invalid_params"},
		{"許可外の列挙値", `{"type":"review","params":{"mode":"--exec","prompt":"x"}}`, "invalid_params"},
		{"パラメータに NUL", `{"type":"review","params":{"mode":"plan","prompt":"a\u0000"}}`, "invalid_params"},
		{"絶対パス", `{"type":"noparams","params":{},"workDir":"/tmp"}`, "invalid_workdir"},
		{"親への逸脱", `{"type":"noparams","params":{},"workDir":"../outside"}`, "invalid_workdir"},
		{"シンボリックリンク逸脱", `{"type":"noparams","params":{},"workDir":"escape"}`, "invalid_workdir"},
		{"存在しない", `{"type":"noparams","params":{},"workDir":"missing"}`, "invalid_workdir"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)

			rec := e.serve(newRequest(http.MethodPost, "/jobs", tc.body))

			assertError(t, rec, http.StatusBadRequest, tc.code)
			if n := e.sideEffects(); n != 0 {
				t.Fatalf("依存先が %d 回呼ばれた", n)
			}
		})
	}
}

// シェルメタ文字を含む自由文字列は解釈・加工されずにそのままキューへ渡る。
func TestSubmitShellMetacharactersPassedVerbatim(t *testing.T) {
	e := newEnv(t)
	prompt := "$(rm -rf /); `id` | cat > /etc/passwd && echo ${HOME} 'q' \"dq\" \n*?<>"
	body, err := json.Marshal(map[string]any{"type": "review", "params": map[string]string{"mode": "review", "prompt": prompt}})
	if err != nil {
		t.Fatal(err)
	}

	rec := e.serve(newRequest(http.MethodPost, "/jobs", string(body)))

	if rec.Code != http.StatusCreated {
		t.Fatalf("状態 = %d（本文 %q）", rec.Code, rec.Body.String())
	}
	if got := e.jobs.submissions[0].Params["prompt"]; got != prompt {
		t.Fatalf("prompt = %q, want %q", got, prompt)
	}
}

// 読込後に固定実行ファイルの実体が失われた定義は、投入せず 500 definition_unavailable とする。
func TestSubmitDefinitionUnavailable(t *testing.T) {
	e := newEnv(t)
	if err := os.Remove(e.executable); err != nil {
		t.Fatal("実行ファイルを削除できない")
	}

	rec := e.serve(newRequest(http.MethodPost, "/jobs", `{"type":"noparams","params":{},"workDir":"nested/deep/..","idempotencyKey":"k"}`))

	assertError(t, rec, http.StatusInternalServerError, "definition_unavailable")
	if n := e.sideEffects(); n != 0 {
		t.Fatalf("依存先が %d 回呼ばれた", n)
	}
	if strings.Contains(rec.Body.String(), e.root) || strings.Contains(e.logs.String(), e.root) {
		t.Fatal("絶対パスが応答またはログに含まれた")
	}
}

func TestSubmitEnqueueFailures(t *testing.T) {
	rawSQL := errors.New("SQL logic error: no such table: jobs at /secret/path/queue.db")
	cases := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"busy", wrap(queue.ErrBusy, rawSQL), 503, "unavailable"},
		{"commit 未確認", wrap(queue.ErrCommit, rawSQL), 503, "unavailable"},
		{"停止中", wrap(errUnavailable(), rawSQL), 503, "unavailable"},
		{"その他", rawSQL, 500, "internal"},
		{"空キー（契約外）", queue.ErrEmptyKey, 500, "internal"},
		{"不明 id（契約外）", queue.ErrNotFound, 500, "internal"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.jobs.enqueue = func(queue.Submission) (queue.EnqueueResult, error) { return queue.EnqueueResult{}, tc.err }

			rec := e.serve(newRequest(http.MethodPost, "/jobs", `{"type":"noparams","params":{}}`))

			assertError(t, rec, tc.status, tc.code)
			assertNoRawError(t, rec.Body.String(), e.logs.String())
		})
	}
}
