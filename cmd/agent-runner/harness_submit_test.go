//go:build unix

package main_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"
)

const submitTestToken = "test-only-submit-token"

func submitArgs() []string {
	return []string{"--type", "compile", "--idempotency-key", "test-key"}
}

func submitEnv(port string) []string {
	return []string{"AGENT_RUNNER_PORT=" + port, "AGENT_RUNNER_TOKEN=" + submitTestToken}
}

func runSubmit(t *testing.T, env, args []string, wantCode int, wantOut, wantErr string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, serveBinary, append([]string{"submit"}, args...)...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr

	code := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if ctx.Err() != nil || !errors.As(err, &exit) {
			t.Fatalf("submit プロセスを実行できない: %v", err)
		}
		code = exit.ExitCode()
	}

	if code != wantCode || stdout.String() != wantOut || stderr.String() != wantErr {
		t.Errorf("終了コード/標準出力/標準エラー = %d/%q/%q; want %d/%q/%q",
			code, stdout.String(), stderr.String(), wantCode, wantOut, wantErr)
	}
}

type submitReceiver struct {
	url   string
	port  string
	calls atomic.Int32
}

func newSubmitReceiver(t *testing.T, handler http.HandlerFunc) *submitReceiver {
	t.Helper()
	receiver := new(submitReceiver)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receiver.calls.Add(1)
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	host, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil || host != "127.0.0.1" {
		t.Fatal("IPv4 ループバックの受信先を用意できない")
	}
	receiver.url, receiver.port = server.URL, port
	return receiver
}

func (r *submitReceiver) requireCalls(t *testing.T, want int32) {
	t.Helper()
	if got := r.calls.Load(); got != want {
		t.Errorf("受信回数 = %d; want %d", got, want)
	}
}
