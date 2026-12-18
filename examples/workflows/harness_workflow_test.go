//go:build unix

// Package workflows_test は examples/workflows の実テンプレートと実認可スクリプトを、
// 実際の agent-runner submit と観測用の受信先で駆動して検証する。
package workflows_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	workflowFile = "agent-runner-submit.yml"
	scriptFile   = "agent-runner-authorize.sh"

	// テンプレートに書かれた導入先の固定値。テストでは実ファイル・実バイナリ・受信先へ置き換える。
	installedScript = "/opt/agent-runner/libexec/agent-runner-authorize.sh"
	installedBinary = "/opt/agent-runner/bin/agent-runner"
	templatePort    = "8080"

	testToken = "test-only-workflow-token"
	runWait   = 15 * time.Second
)

// submitBinary は TestMain でビルドした実 agent-runner のパス。
var submitBinary string

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "agent-runner-g03-bin-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "一時ディレクトリを作成できない:", err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()

	submitBinary = filepath.Join(dir, "agent-runner")
	build := exec.Command("go", "build", "-o", submitBinary, "github.com/crelua/agent-runner/cmd/agent-runner")
	build.Stdout, build.Stderr = os.Stderr, os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "agent-runner をビルドできない:", err)
		return 1
	}
	return m.Run()
}

// envEntry はステップの env の1行（YAML 上の順序を保つ）。
type envEntry struct {
	key, value string
}

// workflowStep はテンプレートのステップのうち本テストが扱う項目。
type workflowStep struct {
	name, id, shell, run, cond string
	hasCond                    bool
	env                        []envEntry
}

// envValue は env の値を返す。存在しなければ ok=false。
func (s workflowStep) envValue(key string) (string, bool) {
	for _, e := range s.env {
		if e.key == key {
			return e.value, true
		}
	}
	return "", false
}

// workflow はテンプレートの原文と、固定書式から読み取ったステップ・選択肢。
type workflow struct {
	lines   []string
	steps   []workflowStep
	options []string
}

// step は名前でステップを探す。
func (w workflow) step(t *testing.T, name string) workflowStep {
	t.Helper()
	for _, s := range w.steps {
		if s.name == name {
			return s
		}
	}
	t.Fatalf("ステップ %q がない", name)
	return workflowStep{}
}

const (
	stepIndent = "      - name: "
	keyIndent  = "        "
	envIndent  = "          "
)

// loadWorkflow はテンプレートを固定書式（インデント2の単純なブロック形式）として読む。
// 想定外のキーや書式は構造の変更として失敗にし、検査漏れを防ぐ。
func loadWorkflow(t *testing.T) workflow {
	t.Helper()
	data, err := os.ReadFile(workflowFile)
	if err != nil {
		t.Fatalf("テンプレートを読めない: %v", err)
	}
	w := workflow{lines: strings.Split(string(data), "\n")}
	w.options = readDispatchOptions(t, w.lines)

	start := indexOf(w.lines, "    steps:")
	if start < 0 {
		t.Fatal("steps がない")
	}
	inEnv := false
	for _, line := range w.lines[start+1:] {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "" || strings.HasPrefix(trimmed, "#"):
			continue
		case strings.HasPrefix(line, stepIndent):
			w.steps = append(w.steps, workflowStep{name: strings.TrimPrefix(line, stepIndent)})
			inEnv = false
		case len(w.steps) == 0:
			t.Fatalf("ステップ外の行: %q", line)
		case inEnv && strings.HasPrefix(line, envIndent):
			key, value, ok := strings.Cut(strings.TrimPrefix(line, envIndent), ": ")
			if !ok {
				t.Fatalf("env の書式が不正: %q", line)
			}
			current := &w.steps[len(w.steps)-1]
			current.env = append(current.env, envEntry{key: key, value: unquote(value)})
		case strings.HasPrefix(line, keyIndent):
			inEnv = setStepKey(t, &w.steps[len(w.steps)-1], strings.TrimPrefix(line, keyIndent))
		default:
			t.Fatalf("想定外の行: %q", line)
		}
	}
	return w
}

// setStepKey はステップ直下のキーを設定し、env ブロックの開始なら true を返す。
func setStepKey(t *testing.T, s *workflowStep, line string) bool {
	t.Helper()
	if line == "env:" {
		return true
	}
	key, value, ok := strings.Cut(line, ": ")
	if !ok {
		t.Fatalf("ステップのキーの書式が不正: %q", line)
	}
	switch key {
	case "id":
		s.id = value
	case "shell":
		s.shell = value
	case "run":
		s.run = value
	case "if":
		s.cond, s.hasCond = value, true
	default:
		t.Fatalf("想定外のステップのキー: %q", key)
	}
	return false
}

func readDispatchOptions(t *testing.T, lines []string) []string {
	t.Helper()
	start := indexOf(lines, "        options:")
	if start < 0 {
		t.Fatal("job_type の options がない")
	}
	var options []string
	for _, line := range lines[start+1:] {
		option, ok := strings.CutPrefix(line, "          - ")
		if !ok {
			break
		}
		options = append(options, option)
	}
	return options
}

func indexOf(lines []string, want string) int {
	for i, line := range lines {
		if line == want {
			return i
		}
	}
	return -1
}

func unquote(value string) string {
	if len(value) >= 2 && value[0] == '\'' && value[len(value)-1] == '\'' {
		return value[1 : len(value)-1]
	}
	return value
}

var expressionPattern = regexp.MustCompile(`^\$\{\{ ([A-Za-z0-9_.]+) \}\}$`)

// expression は env の値が単一の Actions 式ならその式を返す。
func expression(value string) (string, bool) {
	match := expressionPattern.FindStringSubmatch(value)
	if match == nil {
		return "", false
	}
	return match[1], true
}

// event は Actions がテンプレートの式を評価した結果に相当する値（式 → 文字列）。
// null のプロパティは Actions と同じく空文字列で表す。
type event map[string]string

func (e event) with(overrides map[string]string) event {
	merged := make(event, len(e)+len(overrides))
	for k, v := range e {
		merged[k] = v
	}
	for k, v := range overrides {
		merged[k] = v
	}
	return merged
}

const (
	testRepositoryID = "9001"
	testRunID        = "777"
	testSenderID     = "4242"
	testActor        = "octo-human"
)

func baseEvent() event {
	return event{
		"github.ref":                           "refs/heads/main",
		"github.actor":                         testActor,
		"github.actor_id":                      testSenderID,
		"github.triggering_actor":              testActor,
		"github.event.sender.type":             "User",
		"github.event.sender.id":               testSenderID,
		"github.repository_id":                 testRepositoryID,
		"github.run_id":                        testRunID,
		"github.event.action":                  "",
		"github.event.label.name":              "",
		"github.event.issue.number":            "",
		"inputs.job_type":                      "",
		"inputs.issue_number":                  "",
		"vars.AGENT_RUNNER_ALLOWED_SENDER_IDS": "",
		"secrets.AGENT_RUNNER_TOKEN":           testToken,
	}
}

// dispatchEvent は main 上の人間による workflow_dispatch を表す。
func dispatchEvent(jobType, issueNumber string) event {
	return baseEvent().with(map[string]string{
		"github.event_name":   "workflow_dispatch",
		"inputs.job_type":     jobType,
		"inputs.issue_number": issueNumber,
	})
}

// labelEvent は許可表に含まれる人間による issues.labeled を表す。
func labelEvent(label, issueNumber string) event {
	return baseEvent().with(map[string]string{
		"github.event_name":                    "issues",
		"github.event.action":                  "labeled",
		"github.event.label.name":              label,
		"github.event.issue.number":            issueNumber,
		"vars.AGENT_RUNNER_ALLOWED_SENDER_IDS": "17 " + testSenderID + " 99",
	})
}

// receivedRequest は観測用受信先が受け取った1件の要求。
type receivedRequest struct {
	method, path, auth, contentType string
	body                            []byte
}

// receiver は submit の送信先として動く観測用の HTTP サーバー。
type receiver struct {
	port      string
	mu        sync.Mutex
	requests  []receivedRequest
	responses []response
}

type response struct {
	status int
	body   string
}

var acceptedResponse = response{status: http.StatusCreated, body: `{"id":"5","state":"queued"}`}

// newReceiver は 127.0.0.1 で待ち受ける受信先を起動する。responses を順に返し、尽きたら最後の応答を繰り返す。
func newReceiver(t *testing.T, responses ...response) *receiver {
	t.Helper()
	if len(responses) == 0 {
		responses = []response{acceptedResponse}
	}
	r := &receiver{responses: responses}
	server := httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(server.Close)
	host, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil || host != "127.0.0.1" {
		t.Fatal("IPv4 ループバックの受信先を用意できない")
	}
	r.port = port
	return r
}

func (r *receiver) serve(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	index := min(len(r.requests), len(r.responses)-1)
	r.requests = append(r.requests, receivedRequest{
		method: req.Method, path: req.URL.Path, auth: req.Header.Get("Authorization"),
		contentType: req.Header.Get("Content-Type"), body: body,
	})
	resp := r.responses[index]
	r.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.status)
	_, _ = io.WriteString(w, resp.body)
}

func (r *receiver) received() []receivedRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]receivedRequest(nil), r.requests...)
}

// stepResult は1ステップ分のスクリプト実行結果。
type stepResult struct {
	code           int
	stdout, stderr string
}

// runResult は workflow 1回分（認可→送信）の結果。
type runResult struct {
	authorize stepResult
	outputs   string
	submitted bool
	submit    stepResult
}

// runWorkflow はテンプレートの2ステップを Actions と同じ順で実行する。送信ステップは if を持たないため
// （TestWorkflowSubmitStepDependsOnAuthorize で確認）、既定の success() に従い認可が成功した場合だけ実行する。
func runWorkflow(t *testing.T, w workflow, ev event, recv *receiver) runResult {
	t.Helper()
	var result runResult
	outputFile := filepath.Join(t.TempDir(), "github_output")
	if err := os.WriteFile(outputFile, nil, 0o600); err != nil {
		t.Fatalf("GITHUB_OUTPUT を用意できない: %v", err)
	}

	auth := w.step(t, "Authorize event")
	env := append(resolveEnv(t, auth, ev, recv), "GITHUB_OUTPUT="+outputFile)
	result.authorize = runStep(t, auth, env)
	outputs, err := os.ReadFile(outputFile)
	if err != nil {
		t.Fatalf("GITHUB_OUTPUT を読めない: %v", err)
	}
	result.outputs = string(outputs)
	if result.authorize.code != 0 {
		return result
	}

	submitEvent := ev.with(parseOutputs(t, auth.id, result.outputs))
	submit := w.step(t, "Submit job")
	result.submitted = true
	result.submit = runStep(t, submit, resolveEnv(t, submit, submitEvent, recv))
	return result
}

// parseOutputs は GITHUB_OUTPUT の name=value 行を steps.<id>.outputs.<name> の式の値へ変換する。
func parseOutputs(t *testing.T, stepID, outputs string) map[string]string {
	t.Helper()
	values := make(map[string]string)
	scanner := bufio.NewScanner(strings.NewReader(outputs))
	for scanner.Scan() {
		name, value, ok := strings.Cut(scanner.Text(), "=")
		if !ok {
			t.Fatalf("GITHUB_OUTPUT の行が不正: %q", scanner.Text())
		}
		values["steps."+stepID+".outputs."+name] = value
	}
	return values
}

// resolveEnv はステップの env を評価する。式は ev から、導入先固有の固定値はテスト用の実体へ置き換える。
// 未知の式や固定値は失敗にし、テンプレートとテスト入力の対応漏れを防ぐ。
func resolveEnv(t *testing.T, s workflowStep, ev event, recv *receiver) []string {
	t.Helper()
	literals := map[string]string{installedBinary: submitBinary}
	if recv != nil {
		literals[templatePort] = recv.port
	}
	env := make([]string, 0, len(s.env))
	for _, e := range s.env {
		if expr, ok := expression(e.value); ok {
			value, known := ev[expr]
			if !known {
				t.Fatalf("ステップ %q の式 %q に対応する入力がない", s.name, expr)
			}
			env = append(env, e.key+"="+value)
			continue
		}
		value, known := literals[e.value]
		if !known {
			t.Fatalf("ステップ %q の固定値 %s=%q を置き換えられない", s.name, e.key, e.value)
		}
		env = append(env, e.key+"="+value)
	}
	return env
}

// runStep はステップの run 行（exec /bin/sh <設置パス> <モード>）を、設置パスをリポジトリ内の実スクリプトに
// 置き換えて実行する。PATH を含む他の環境は渡さず、スクリプトが外部コマンドに依存しないことも確かめる。
func runStep(t *testing.T, s workflowStep, env []string) stepResult {
	t.Helper()
	mode, ok := strings.CutPrefix(s.run, "exec /bin/sh "+installedScript+" ")
	if !ok {
		t.Fatalf("ステップ %q の run 行が想定外: %q", s.name, s.run)
	}
	script, err := filepath.Abs(scriptFile)
	if err != nil {
		t.Fatalf("スクリプトのパスを解決できない: %v", err)
	}
	return runScript(t, env, script, mode)
}

func runScript(t *testing.T, env []string, args ...string) stepResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), runWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", args...)
	// nil は親プロセスの環境（CI の GITHUB_OUTPUT 等）の継承を意味するため、常に非 nil の明示した環境だけを渡す。
	cmd.Env = append(make([]string, 0, len(env)), env...)
	cmd.Dir = t.TempDir()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr

	code := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if ctx.Err() != nil || !errors.As(err, &exit) {
			t.Fatalf("スクリプトを実行できない: %v", err)
		}
		code = exit.ExitCode()
	}
	return stepResult{code: code, stdout: stdout.String(), stderr: stderr.String()}
}
