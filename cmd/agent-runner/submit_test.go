//go:build unix

package main_test

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestSubmitEncodesRequest(t *testing.T) {
	for _, tt := range []struct {
		name string
		addr string
		args []string
		want map[string]any
	}{
		{"omitted", "", nil, map[string]any{"params": map[string]any{}}},
		{"explicit", "AGENT_RUNNER_ADDR=127.0.0.1",
			[]string{"--work-dir", "folder space", "--param", "message=日本語\"\n=x", "--param", "empty="},
			map[string]any{"workDir": "folder space", "params": map[string]any{"message": "日本語\"\n=x", "empty": ""}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			gotBody := make(chan []byte, 1)
			receiver := newSubmitReceiver(t, func(w http.ResponseWriter, r *http.Request) {
				local := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
				if r.Method != "POST" || r.URL.RequestURI() != "/jobs" || r.Host != local.String() {
					t.Errorf("想定外のリクエスト: %s %s", r.Method, r.URL.RequestURI())
				}
				if r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Authorization") != "Bearer "+submitTestToken {
					t.Error("Content-Type または Authorization が不正")
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				select {
				case gotBody <- body:
				default:
				}
				w.WriteHeader(201)
				_, _ = io.WriteString(w, `{"id":"31","state":"queued"}`)
			})
			env := submitEnv(receiver.port)
			if tt.addr != "" {
				env = append(env, tt.addr)
			}

			runSubmit(t, env, append(submitArgs(), tt.args...), 0, "{\"id\":\"31\",\"state\":\"queued\"}\n", "")

			receiver.requireCalls(t, 1)
			tt.want["type"], tt.want["idempotencyKey"] = "compile", "test-key"
			select {
			case body := <-gotBody:
				if got := decode[map[string]any](t, body); !reflect.DeepEqual(got, tt.want) {
					t.Errorf("本文 = %#v; want %#v", got, tt.want)
				}
			default:
				t.Error("送信本文を取得できない")
			}
		})
	}
}

func TestSubmitRejectsArgumentsBeforeSending(t *testing.T) {
	receiver := newSubmitReceiver(t, func(http.ResponseWriter, *http.Request) {})
	for _, tt := range []struct {
		name string
		args []string
	}{
		{"missing_type", []string{"--idempotency-key", "test-key"}},
		{"missing_key", []string{"--type", "compile"}},
		{"missing_value", append(submitArgs(), "--param")},
		{"empty_type", []string{"--type", "", "--idempotency-key", "test-key"}},
		{"empty_key", []string{"--type", "compile", "--idempotency-key", ""}},
		{"empty_work_dir", append(submitArgs(), "--work-dir", "")},
		{"duplicate_type", append(submitArgs(), "--type", "private-arg-marker")},
		{"duplicate_key", append(submitArgs(), "--idempotency-key", "private-arg-marker")},
		{"duplicate_work_dir", append(submitArgs(), "--work-dir", "a", "--work-dir", "b")},
		{"duplicate_param", append(submitArgs(), "--param", "k=1", "--param", "k=2")},
		{"empty_param_name", append(submitArgs(), "--param", "=value")},
		{"missing_param_equals", append(submitArgs(), "--param", "name")},
		{"unknown_option", append(submitArgs(), "--private-arg-marker", "x")},
		{"extra_argument", append(submitArgs(), "private-arg-marker")},
		{"invalid_utf8", append(submitArgs(), "--param", "name=\xff")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			runSubmit(t, submitEnv(receiver.port), tt.args, 2, "",
				"usage: agent-runner submit --type TYPE --idempotency-key KEY [--work-dir REL] [--param NAME=VALUE ...]\n")
		})
	}
	receiver.requireCalls(t, 0)
}

func TestSubmitRejectsConfigurationBeforeSending(t *testing.T) {
	receiver := newSubmitReceiver(t, func(http.ResponseWriter, *http.Request) {})
	for _, tt := range []struct {
		name string
		env  []string
	}{
		{"empty_addr", append(submitEnv(receiver.port), "AGENT_RUNNER_ADDR=")},
		{"hostname", append(submitEnv(receiver.port), "AGENT_RUNNER_ADDR=localhost")},
		{"other_loopback", append(submitEnv(receiver.port), "AGENT_RUNNER_ADDR=127.0.0.2")},
		{"invalid_addr", append(submitEnv(receiver.port), "AGENT_RUNNER_ADDR=private-env-marker")},
		{"missing_port", []string{"AGENT_RUNNER_TOKEN=" + submitTestToken}},
		{"zero_port", submitEnv("0")},
		{"port_overflow", submitEnv("65536")},
		{"nondecimal_port", submitEnv("0x10")},
		{"missing_token", []string{"AGENT_RUNNER_PORT=" + receiver.port}},
		{"empty_token", []string{"AGENT_RUNNER_PORT=" + receiver.port, "AGENT_RUNNER_TOKEN="}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			runSubmit(t, tt.env, submitArgs(), 2, "", "invalid_config\n")
		})
	}
	receiver.requireCalls(t, 0)
}

func TestSubmitLimitsEncodedRequestSize(t *testing.T) {
	for _, tt := range []struct {
		bytes int
		code  int
		out   string
		err   string
		calls int32
	}{
		{65535, 0, "{\"id\":\"31\",\"state\":\"queued\"}\n", "", 1},
		{65536, 0, "{\"id\":\"31\",\"state\":\"queued\"}\n", "", 1},
		{65537, 2, "", "request_too_large\n", 0},
	} {
		t.Run(fmt.Sprint(tt.bytes), func(t *testing.T) {
			receiver := newSubmitReceiver(t, func(w http.ResponseWriter, r *http.Request) {
				if n, err := io.Copy(io.Discard, r.Body); err != nil || n != int64(tt.bytes) {
					t.Errorf("本文バイト数 = %d (%v); want %d", n, err, tt.bytes)
				}
				_, _ = io.WriteString(w, `{"id":"31","state":"queued"}`)
			})
			const empty = `{"type":"compile","params":{"v":""},"idempotencyKey":"test-key"}`
			encoded := tt.bytes - len(empty)
			value := strings.Repeat("\n", encoded/2) + strings.Repeat("x", encoded%2)

			runSubmit(t, submitEnv(receiver.port), append(submitArgs(), "--param", "v="+value), tt.code, tt.out, tt.err)

			receiver.requireCalls(t, tt.calls)
		})
	}
}
