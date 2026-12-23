//go:build unix

package main_test

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestServeEnvRedaction(t *testing.T) {
	const secret = "synthetic-g03-secret=marker"
	for _, tc := range []struct {
		name    string
		enabled bool
		want    string
	}{
		{"specified", true, "out-g03:[REDACTED]:allowed-value"},
		{"omitted", false, "out-g03:" + secret + ":allowed-value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnvWithJob(t, func(job map[string]any) {
				job["args"] = []string{childArg, "redact"}
				job["parameters"] = map[string]any{"label": nil}
				job["envAllow"] = []string{"G03_SECRET", "G07_ALLOWED"}
				if tc.enabled {
					job["envRedact"] = []string{"G03_SECRET"}
				}
			})
			e.vars["G03_SECRET"] = secret
			inst := start(t, e)

			status, body := inst.request(t, http.MethodPost, "/jobs", `{"type":"g07","params":{"label":"g03"}}`, nil)
			if status != http.StatusCreated || bytes.Contains(body, []byte(secret)) {
				t.Fatalf("POST /jobs = %d、または応答に合成値が残った", status)
			}
			id := decode[jobView](t, body).ID
			inst.awaitState(t, id, "succeeded")
			status, body = inst.request(t, http.MethodGet, "/jobs/"+id, "", nil)
			if status != http.StatusOK || bytes.Contains(body, []byte(secret)) {
				t.Fatalf("GET /jobs = %d、または応答に合成値が残った", status)
			}
			assertRedactionJobResult(t, e, decode[jobView](t, body), tc.want)
			if code := inst.signal(t, syscall.SIGTERM); code != 0 || strings.Contains(inst.stderr.String(), secret) {
				t.Fatalf("serve 終了コード = %d、または本体ログに合成値が残った", code)
			}
		})
	}
}

func assertRedactionJobResult(t *testing.T, e *testEnv, job jobView, want string) {
	t.Helper()
	if job.State != "succeeded" || job.ExitCode == nil || *job.ExitCode != 0 ||
		job.ErrorCode != nil || job.FinishedAt == nil || job.LogRef == nil || job.Truncated {
		t.Fatalf("ジョブ結果 = %+v", job)
	}
	data, err := os.ReadFile(filepath.Join(e.dataDir, *job.LogRef))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); got != want {
		t.Fatalf("ジョブログ = %q, want %q", got, want)
	}
}
