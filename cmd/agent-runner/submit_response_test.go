//go:build unix

package main_test

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSubmitOutputsOnlyAcceptedIDAndState(t *testing.T) {
	for _, tt := range []struct {
		status int
		state  string
	}{
		{201, "queued"}, {200, "running"}, {200, "succeeded"}, {200, "failed"}, {200, "canceled"},
	} {
		t.Run(tt.state, func(t *testing.T) {
			receiver := newSubmitReceiver(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Internal", "private-header-marker")
				w.WriteHeader(tt.status)
				_, _ = fmt.Fprintf(w, `{"logRef":"private-body-marker","state":%q,"id":"31","extra":[{"id":"ignored"}]}`, tt.state)
			})

			runSubmit(t, submitEnv(receiver.port), submitArgs(), 0, fmt.Sprintf("{\"id\":\"31\",\"state\":%q}\n", tt.state), "")

			receiver.requireCalls(t, 1)
		})
	}
}

func TestSubmitClassifiesHTTPFailuresWithoutEchoingResponse(t *testing.T) {
	for _, tt := range []struct {
		status int
		code   string
	}{
		{409, "idempotency_conflict"}, {400, "invalid_request"}, {401, "unauthorized"},
		{403, "forbidden"}, {503, "unavailable"}, {202, "unexpected_status"}, {500, "unexpected_status"},
	} {
		t.Run(strconv.Itoa(tt.status), func(t *testing.T) {
			receiver := newSubmitReceiver(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Internal", "private-header-marker")
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, `{"id":"31","state":"queued","error":"private-body-marker"}`)
			})

			runSubmit(t, submitEnv(receiver.port), submitArgs(), 1, "", tt.code+"\n")

			receiver.requireCalls(t, 1)
		})
	}
}

func TestSubmitRejectsAmbiguousOrInvalidSuccessResponse(t *testing.T) {
	for _, tt := range []struct {
		name string
		body string
	}{
		{"missing_id", `{"state":"queued"}`},
		{"missing_state", `{"id":"31"}`},
		{"nonstring_id", `{"id":31,"state":"queued"}`},
		{"null_state", `{"id":"31","state":null}`},
		{"zero_id", `{"id":"0","state":"queued"}`},
		{"negative_id", `{"id":"-1","state":"queued"}`},
		{"nondecimal_id", `{"id":"+1","state":"queued"}`},
		{"unknown_state", `{"id":"31","state":"private-body-marker"}`},
		{"duplicate_id", `{"id":"31","id":"31","state":"queued"}`},
		{"duplicate_state", `{"id":"31","state":"queued","\u0073tate":"queued"}`},
		{"case_alias", `{"id":"31","state":"queued","ID":"31"}`},
		{"second_value", `{"id":"31","state":"queued"} null`},
		{"nonobject", `[{"id":"31","state":"queued"}]`},
		{"nonjson", `private-body-marker`},
		{"invalid_utf8", "{\"id\":\"31\",\"state\":\"queued\",\"extra\":\"\xff\"}"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			receiver := newSubmitReceiver(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, tt.body)
			})

			runSubmit(t, submitEnv(receiver.port), submitArgs(), 1, "", "invalid_response\n")

			receiver.requireCalls(t, 1)
		})
	}
}

func TestSubmitLimitsResponseSize(t *testing.T) {
	for _, tt := range []struct {
		bytes int
		code  int
		out   string
		err   string
	}{
		{65535, 0, "{\"id\":\"31\",\"state\":\"queued\"}\n", ""},
		{65536, 0, "{\"id\":\"31\",\"state\":\"queued\"}\n", ""},
		{65537, 1, "", "invalid_response\n"},
	} {
		t.Run(strconv.Itoa(tt.bytes), func(t *testing.T) {
			const body = `{"id":"31","state":"queued"}`
			receiver := newSubmitReceiver(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, body+strings.Repeat(" ", tt.bytes-len(body)))
			})

			runSubmit(t, submitEnv(receiver.port), submitArgs(), tt.code, tt.out, tt.err)

			receiver.requireCalls(t, 1)
		})
	}
}

func TestSubmitDoesNotFollowRedirectOrUseProxy(t *testing.T) {
	proxy := newSubmitReceiver(t, func(http.ResponseWriter, *http.Request) {})
	redirect := newSubmitReceiver(t, func(http.ResponseWriter, *http.Request) {})
	receiver := newSubmitReceiver(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, redirect.url+"/jobs", http.StatusTemporaryRedirect)
	})
	env := append(submitEnv(receiver.port), "HTTP_PROXY="+proxy.url, "http_proxy="+proxy.url, "ALL_PROXY="+proxy.url)

	runSubmit(t, env, submitArgs(), 1, "", "unexpected_status\n")

	receiver.requireCalls(t, 1)
	redirect.requireCalls(t, 0)
	proxy.requireCalls(t, 0)
}

func TestSubmitRejectsPrematureEOFWithoutRetry(t *testing.T) {
	receiver := newSubmitReceiver(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, `{"id":"31","state":"queued"}`)
	})

	runSubmit(t, submitEnv(receiver.port), submitArgs(), 1, "", "invalid_response\n")

	receiver.requireCalls(t, 1)
}

func TestSubmitReportsUnknownWhenConnectionClosesBeforeHeaders(t *testing.T) {
	receiver := newSubmitReceiver(t, func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Error(err)
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	})

	runSubmit(t, submitEnv(receiver.port), submitArgs(), 1, "", "submission_unknown\n")

	receiver.requireCalls(t, 1)
}

func TestSubmitDeadlineIncludesResponseBody(t *testing.T) {
	receiver := newSubmitReceiver(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"id":"31","state":`)
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
		select {
		case <-r.Context().Done():
		case <-t.Context().Done():
		}
	})

	started := time.Now()
	runSubmit(t, submitEnv(receiver.port), submitArgs(), 1, "", "submission_unknown\n")

	if elapsed := time.Since(started); elapsed < 4*time.Second || elapsed > 9*time.Second {
		t.Errorf("本文待ちの終了まで %v; 期待は約5秒", elapsed)
	}
	receiver.requireCalls(t, 1)
}

func TestSubmitAgainstServeReusesKeyAndReportsConflict(t *testing.T) {
	e := newEnv(t)
	instance := start(t, e)
	env := []string{"AGENT_RUNNER_PORT=" + strconv.Itoa(e.port), "AGENT_RUNNER_TOKEN=" + testToken}
	args := []string{"--type", "g07", "--idempotency-key", "submit-replay", "--param", "mode=exit0"}

	runSubmit(t, env, append(args, "--param", "label=first"), 0, "{\"id\":\"1\",\"state\":\"queued\"}\n", "")
	instance.awaitState(t, "1", "succeeded")
	runSubmit(t, env, append(args, "--param", "label=first"), 0, "{\"id\":\"1\",\"state\":\"succeeded\"}\n", "")
	runSubmit(t, env, append(args, "--param", "label=different"), 1, "", "idempotency_conflict\n")
}
