package httpapi_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/crelua/agent-runner/internal/queue"
)

// endpoint は各経路の正当な要求を表す。検証を通過すれば依存先を呼ぶ要求にする。
type endpoint struct {
	name, method, target, body string
}

var endpoints = []endpoint{
	{"healthz", http.MethodGet, "/healthz", ""},
	{"submit", http.MethodPost, "/jobs", `{"type":"noparams","params":{}}`},
	{"get", http.MethodGet, "/jobs/7", ""},
	{"cancel", http.MethodPost, "/jobs/7/cancel", ""},
}

// newGuardEnv は検証を通過した要求がすべて成功する依存先を持つ環境を作る。
func newGuardEnv(t *testing.T) *env {
	t.Helper()

	e := newEnv(t)
	e.jobs.get = func(id string) (queue.Job, error) { return queuedJob(id, "review"), nil }
	e.canceler.cancel = func(id string) (queue.Job, queue.CancelDisposition, error) {
		job := queuedJob(id, "review")
		job.State = queue.Canceled
		return job, queue.CanceledQueued, nil
	}
	return e
}

func TestHostRejected(t *testing.T) {
	hosts := []string{
		"",
		"localhost:18080",
		"127.0.0.1",
		"127.0.0.1:18081",
		"127.0.0.1:018080",
		"[::1]:18080",
		"127.0.0.2:18080",
		"127.0.0.1:18080.",
		"example.com",
	}
	for _, ep := range endpoints {
		for _, host := range hosts {
			t.Run(ep.name+"/"+host, func(t *testing.T) {
				e := newGuardEnv(t)
				req := newRequest(ep.method, ep.target, ep.body)
				req.Host = host

				rec := e.serve(req)

				assertError(t, rec, http.StatusForbidden, "forbidden")
				assertConnectionClose(t, rec.Result().Header)
				if n := e.sideEffects(); n != 0 {
					t.Fatalf("拒否した要求で依存先が %d 回呼ばれた", n)
				}
			})
		}
	}
}

func TestOriginRejected(t *testing.T) {
	cases := map[string][]string{
		"別ホスト":     {"http://localhost:18080"},
		"別ポート":     {"http://127.0.0.1:18081"},
		"https":    {"https://127.0.0.1:18080"},
		"null":     {"null"},
		"空":        {""},
		"末尾スラッシュ":  {"http://127.0.0.1:18080/"},
		"大文字":      {"HTTP://127.0.0.1:18080"},
		"同値の複数":    {testOrigin, testOrigin},
		"正当と不正の複数": {testOrigin, "http://evil.example"},
	}
	for _, ep := range endpoints {
		for name, origins := range cases {
			t.Run(ep.name+"/"+name, func(t *testing.T) {
				e := newGuardEnv(t)
				req := newRequest(ep.method, ep.target, ep.body)
				for _, origin := range origins {
					req.Header.Add("Origin", origin)
				}

				rec := e.serve(req)

				assertError(t, rec, http.StatusForbidden, "forbidden")
				assertConnectionClose(t, rec.Result().Header)
				if n := e.sideEffects(); n != 0 {
					t.Fatalf("拒否した要求で依存先が %d 回呼ばれた", n)
				}
			})
		}
	}
}

func TestAuthorizationRejected(t *testing.T) {
	cases := map[string][]string{
		"欠落":         nil,
		"空":          {""},
		"Basic":      {"Basic " + testToken},
		"スキームのみ":     {"Bearer"},
		"資格情報が空":     {"Bearer "},
		"誤り":         {"Bearer wrong-token"},
		"前方一致":       {"Bearer " + testToken[:len(testToken)-1]},
		"後続付き":       {"Bearer " + testToken + "x"},
		"空白2つ":       {"Bearer  " + testToken},
		"末尾空白":       {"Bearer " + testToken + " "},
		"スキームなし":     {testToken},
		"正当の複数":      {"Bearer " + testToken, "Bearer " + testToken},
		"正当と不正の複数":   {"Bearer " + testToken, "Bearer wrong-token"},
		"大文字小文字違い":   {"Bearer " + strings.ToUpper(testToken)},
		"トークンの区切り違い": {"Bearer:" + testToken},
	}
	for _, ep := range endpoints {
		for name, values := range cases {
			t.Run(ep.name+"/"+name, func(t *testing.T) {
				e := newGuardEnv(t)
				req := newRequest(ep.method, ep.target, ep.body)
				req.Header.Del("Authorization")
				for _, v := range values {
					req.Header.Add("Authorization", v)
				}

				rec := e.serve(req)

				assertError(t, rec, http.StatusUnauthorized, "unauthorized")
				if got := rec.Header().Get("WWW-Authenticate"); got != "Bearer" {
					t.Fatalf("WWW-Authenticate = %q", got)
				}
				assertConnectionClose(t, rec.Result().Header)
				if n := e.sideEffects(); n != 0 {
					t.Fatalf("拒否した要求で依存先が %d 回呼ばれた", n)
				}
			})
		}
	}
}

// Host・Origin の不一致は資格情報が正しくても誤っていても 403 とし、資格情報の正否を応答で区別しない。
func TestForbiddenTakesPrecedenceOverUnauthorized(t *testing.T) {
	for _, token := range []string{testToken, "wrong-token"} {
		e := newGuardEnv(t)
		req := newRequest(http.MethodGet, "/healthz", "")
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Origin", "http://evil.example")

		rec := e.serve(req)

		assertError(t, rec, http.StatusForbidden, "forbidden")
		assertConnectionClose(t, rec.Result().Header)
	}
}

func TestAcceptedCallers(t *testing.T) {
	cases := map[string]func(*http.Request){
		"Origin なし": func(*http.Request) {},
		"同一 Origin": func(r *http.Request) { r.Header.Set("Origin", testOrigin) },
		"スキーム名の小文字": func(r *http.Request) { r.Header.Set("Authorization", "bearer "+testToken) },
		"スキーム名の大文字": func(r *http.Request) { r.Header.Set("Authorization", "BEARER "+testToken) },
	}
	wantStatus := map[string]int{"healthz": 200, "submit": 201, "get": 200, "cancel": 200}
	for _, ep := range endpoints {
		for name, modify := range cases {
			t.Run(ep.name+"/"+name, func(t *testing.T) {
				e := newGuardEnv(t)
				req := newRequest(ep.method, ep.target, ep.body)
				modify(req)

				rec := e.serve(req)

				if rec.Code != wantStatus[ep.name] {
					t.Fatalf("状態 = %d, want %d（本文 %q）", rec.Code, wantStatus[ep.name], rec.Body.String())
				}
				assertJSONHeaders(t, rec.Result().Header)
				assertNoConnectionHeader(t, rec.Result().Header)
			})
		}
	}
}

func TestHealthzRequiresAuthAndReturnsStatus(t *testing.T) {
	e := newEnv(t)

	rec := e.serve(newRequest(http.MethodGet, "/healthz", ""))

	if rec.Code != http.StatusOK {
		t.Fatalf("状態 = %d", rec.Code)
	}
	obj := decodeObject(t, rec.Body.Bytes())
	if len(obj) != 1 || obj["status"] != "ok" {
		t.Fatalf("本文 = %q", rec.Body.String())
	}
	assertJSONHeaders(t, rec.Result().Header)
}

// ブラウザの事前要求（OPTIONS）にも CORS 許可を返さない。
func TestPreflightNotAllowed(t *testing.T) {
	e := newEnv(t)
	req := newRequest(http.MethodOptions, "/jobs", "")
	req.Header.Del("Authorization")
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("Access-Control-Request-Method", "POST")

	rec := e.serve(req)

	assertError(t, rec, http.StatusUnauthorized, "unauthorized")
	assertConnectionClose(t, rec.Result().Header)
}

// 認証済み要求へのエラー応答（API.reject() 以外）には、アプリ側から Connection ヘッダを付けない。
// 413 など net/http が自ら接続を閉じる応答は対象外とする。
func TestAuthenticatedErrorsKeepConnection(t *testing.T) {
	cases := []struct {
		name   string
		status int
		code   string
		build  func() *http.Request
		setup  func(*env)
	}{
		{"400 不正な本文", http.StatusBadRequest, "invalid_request",
			func() *http.Request { return newRequest(http.MethodPost, "/jobs", "{") }, nil},
		{"404 未知の経路", http.StatusNotFound, "not_found",
			func() *http.Request { return newRequest(http.MethodGet, "/unknown", "") }, nil},
		{"405 メソッド不一致", http.StatusMethodNotAllowed, "method_not_allowed",
			func() *http.Request { return newRequest(http.MethodPost, "/healthz", "") }, nil},
		{"409 冪等衝突", http.StatusConflict, "idempotency_conflict",
			func() *http.Request {
				return newRequest(http.MethodPost, "/jobs", `{"type":"noparams","params":{},"idempotencyKey":"k1"}`)
			},
			func(e *env) {
				e.jobs.enqueue = func(queue.Submission) (queue.EnqueueResult, error) {
					return queue.EnqueueResult{}, &queue.IdempotencyConflict{ExistingID: "3"}
				}
			}},
		{"415 Content-Type 不正", http.StatusUnsupportedMediaType, "unsupported_media_type",
			func() *http.Request {
				req := newRequest(http.MethodPost, "/jobs", `{"type":"noparams","params":{}}`)
				req.Header.Set("Content-Type", "text/plain")
				return req
			}, nil},
		{"503 停止中", http.StatusServiceUnavailable, "unavailable",
			func() *http.Request { return newRequest(http.MethodGet, "/healthz", "") },
			func(e *env) { e.api.Stop() }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newGuardEnv(t)
			if tc.setup != nil {
				tc.setup(e)
			}

			rec := e.serve(tc.build())

			assertError(t, rec, tc.status, tc.code)
			assertNoConnectionHeader(t, rec.Result().Header)
		})
	}
}

// assertConnectionClose は応答ヘッダの Connection が close だけであることを確認する。
func assertConnectionClose(t *testing.T, header http.Header) {
	t.Helper()

	if got := header.Values("Connection"); len(got) != 1 || got[0] != "close" {
		t.Fatalf("Connection = %q, want [close]", got)
	}
}

// assertNoConnectionHeader はアプリ側が Connection ヘッダを付与していないことを確認する。
func assertNoConnectionHeader(t *testing.T, header http.Header) {
	t.Helper()

	if got := header.Values("Connection"); len(got) != 0 {
		t.Fatalf("Connection = %q, want なし", got)
	}
}
