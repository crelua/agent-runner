package httpapi_test

import (
	"net/http"
	"testing"
)

func TestUnknownRoutes(t *testing.T) {
	cases := []struct{ method, target string }{
		{http.MethodGet, "/"},
		{http.MethodGet, "/healthz/"},
		{http.MethodGet, "//healthz"},
		{http.MethodGet, "/jobs/"},
		{http.MethodGet, "/jobs/abc"},
		{http.MethodGet, "/jobs/-1"},
		{http.MethodGet, "/jobs/1/"},
		{http.MethodGet, "/jobs/1%2Fcancel"},
		{http.MethodPost, "/jobs/1/cancel/"},
		{http.MethodPost, "/jobs/1/retry"},
		{http.MethodGet, "/jobs/1/logs"},
		{http.MethodGet, "/jobs/../healthz"},
		{http.MethodGet, "/HEALTHZ"},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.target, func(t *testing.T) {
			e := newGuardEnv(t)

			rec := e.serve(newRequest(tc.method, tc.target, ""))

			assertError(t, rec, http.StatusNotFound, "not_found")
			if n := e.sideEffects(); n != 0 {
				t.Fatalf("依存先が %d 回呼ばれた", n)
			}
		})
	}
}

func TestMethodNotAllowed(t *testing.T) {
	cases := []struct{ method, target, allow string }{
		{http.MethodPost, "/healthz", "GET"},
		{http.MethodHead, "/healthz", "GET"},
		{http.MethodGet, "/jobs", "POST"},
		{http.MethodPut, "/jobs", "POST"},
		{http.MethodDelete, "/jobs/1", "GET"},
		{http.MethodPost, "/jobs/1", "GET"},
		{http.MethodGet, "/jobs/1/cancel", "POST"},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.target, func(t *testing.T) {
			e := newGuardEnv(t)

			rec := e.serve(newRequest(tc.method, tc.target, ""))

			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("状態 = %d", rec.Code)
			}
			if tc.method != http.MethodHead {
				assertError(t, rec, http.StatusMethodNotAllowed, "method_not_allowed")
			}
			if got := rec.Header().Get("Allow"); got != tc.allow {
				t.Fatalf("Allow = %q, want %q", got, tc.allow)
			}
			if n := e.sideEffects(); n != 0 {
				t.Fatalf("依存先が %d 回呼ばれた", n)
			}
		})
	}
}

// 未認証の呼出には経路の有無を区別させない。
func TestUnknownRouteRequiresAuth(t *testing.T) {
	e := newEnv(t)
	req := newRequest(http.MethodGet, "/unknown", "")
	req.Header.Del("Authorization")

	rec := e.serve(req)

	assertError(t, rec, http.StatusUnauthorized, "unauthorized")
}

func TestStopReturnsUnavailable(t *testing.T) {
	for _, ep := range endpoints {
		t.Run(ep.name, func(t *testing.T) {
			e := newGuardEnv(t)
			e.api.Stop()
			e.api.Stop()

			rec := e.serve(newRequest(ep.method, ep.target, ep.body))

			assertError(t, rec, http.StatusServiceUnavailable, "unavailable")
			if n := e.sideEffects(); n != 0 {
				t.Fatalf("停止後に依存先が %d 回呼ばれた", n)
			}
		})
	}
}

// 停止中でも呼出元の検証は先に行う。
func TestStopKeepsCallerChecks(t *testing.T) {
	e := newGuardEnv(t)
	e.api.Stop()
	req := newRequest(http.MethodGet, "/healthz", "")
	req.Header.Set("Authorization", "Bearer wrong-token")

	rec := e.serve(req)

	assertError(t, rec, http.StatusUnauthorized, "unauthorized")
}
