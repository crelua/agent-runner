package worker_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crelua/agent-runner/internal/jobdef"
	"github.com/crelua/agent-runner/internal/queue"
	"github.com/crelua/agent-runner/internal/worker"
)

const (
	logParam  = "g03-param-marker"
	logStdin  = "g03-stdin-marker"
	logEnv    = "g03-env-value-marker"
	logEnvKey = "WORKER_G03_ENV"
	logKey    = "g03-idempotency-marker"
	logDir    = "g03-workdir-marker"
)

func logFixture(t *testing.T) (*fixture, *store, queue.Job) {
	t.Helper()
	t.Setenv(logEnvKey, logEnv)
	f := newFixture(t)
	if err := os.Mkdir(filepath.Join(f.baseDir, logDir), 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"jobs": map[string]any{testType: map[string]any{
		"executable": f.executable, "baseDir": f.baseDir,
		"args": []string{"{{code}}"}, "parameters": map[string][]string{"code": {logParam}},
		"stdinTemplate": logStdin, "envAllow": []string{logEnvKey}, "timeoutSeconds": 60,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	f.defs, err = jobdef.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	f.def, _ = f.defs.Lookup(testType)
	s := newStore(t, f.dataDir)
	submission := queue.Submission{
		Type: testType, Params: map[string]string{"code": logParam},
		WorkDir: logDir, DefinitionDigest: f.def.Digest(), IdempotencyKey: ptr(logKey),
	}
	res, err := s.Enqueue(t.Context(), submission)
	if err != nil {
		t.Fatal(err)
	}
	job := getJob(t, s, res.Job.ID)
	if job.Params["code"] != logParam || deref(job.IdempotencyKey) != logKey || job.WorkDir != logDir {
		t.Fatal("キューの取得対象に目印が入っていない")
	}
	return f, s, job
}

func withLogBuffer(out *bytes.Buffer) workerOption {
	return func(o *worker.Options) { o.Logger = slog.New(slog.NewJSONHandler(out, nil)) }
}

type logEvent map[string]any

func assertLogInvocation(t *testing.T, inv jobdef.Invocation, dir string) {
	t.Helper()
	if !slices.Equal(inv.Args, []string{logParam}) || !inv.HasStdin || inv.Stdin != logStdin ||
		!slices.Equal(inv.EnvAllow, []string{logEnvKey}) || os.Getenv(logEnvKey) != logEnv || inv.Dir != dir {
		t.Fatal("runner の起動情報に目印が入っていない")
	}
}

func finishedLog(id string, state queue.State, code *string) logEvent {
	event := logEvent{"event": "job_finished", "job_id": id, "state": string(state), "cause": nil, "error_code": nil}
	if code != nil {
		event["error_code"] = *code
	}
	return event
}

func assertLog(t *testing.T, raw string, want ...logEvent) {
	t.Helper()
	for _, marker := range []string{logParam, logStdin, logEnv, logKey} {
		if strings.Contains(raw, marker) {
			t.Errorf("ワーカーログに入力の目印 %q が出た", marker)
		}
	}

	var got []logEvent
	for line := range strings.Lines(raw) {
		var event logEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("ログを読み取れない: %v", err)
		}
		got = append(got, event)
	}
	if len(got) != len(want) {
		t.Fatalf("イベント件数 = %d, want %d\n%s", len(got), len(want), raw)
	}
	for i, event := range got {
		assertLogEvent(t, event, want[i])
	}
}

func assertLogEvent(t *testing.T, event, want logEvent) {
	t.Helper()
	for key, value := range want {
		got, exists := event[key]
		if exists != (value != nil) || got != value {
			t.Errorf("イベント %v の %s = %v (存在 %t), want %v", event["event"], key, got, exists, value)
		}
	}
	for key, value := range event {
		if key != "cause" && (strings.Contains(key, logDir) || strings.Contains(stringifyJSON(t, value), logDir)) {
			t.Errorf("イベント %v の %s に作業ディレクトリが出た", event["event"], key)
		}
	}
}

func stringifyJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
