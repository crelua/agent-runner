//go:build unix

package main_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// waitFor は非同期の観測を待つ上限。
const waitFor = 30 * time.Second

// childArg はテストバイナリを観測用の子として起動する固定引数。
const childArg = "g07-child"

// serveBinary は TestMain でビルドした実バイナリのパス。
var serveBinary string

func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == childArg {
		os.Exit(runChild(os.Args[2]))
	}
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "agent-runner-g07-bin-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "一時ディレクトリを作成できない:", err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()

	serveBinary = filepath.Join(dir, "agent-runner")
	build := exec.Command("go", "build", "-o", serveBinary, "github.com/crelua/agent-runner/cmd/agent-runner")
	build.Stdout, build.Stderr = os.Stderr, os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "agent-runner をビルドできない:", err)
		return 1
	}
	return m.Run()
}

// runChild はジョブの直接子として動作する。標準入力のラベルと pid・環境の観測結果を作業ディレクトリの
// runs.log へ1行追記し、出力を書いてからモードに応じて終了する。
func runChild(mode string) int {
	label, err := io.ReadAll(os.Stdin)
	if err != nil {
		return 90
	}
	record := childRecord{
		Label:      string(label),
		PID:        os.Getpid(),
		Allowed:    os.Getenv("G07_ALLOWED"),
		DeniedSeen: hasEnv("G07_DENIED"),
		RunnerSeen: hasEnvPrefix("AGENT_RUNNER_"),
	}
	line, err := json.Marshal(record)
	if err != nil {
		return 91
	}
	file, err := os.OpenFile("runs.log", os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return 92
	}
	if _, err := file.Write(append(line, '\n')); err != nil {
		return 93
	}
	if err := file.Close(); err != nil {
		return 94
	}
	if _, err := fmt.Fprint(os.Stdout, "out-"+record.Label); err != nil {
		return 95
	}

	switch mode {
	case "exit0":
		return 0
	case "redact":
		if _, err := fmt.Fprint(os.Stderr, ":"+os.Getenv("G03_SECRET")+":"+record.Allowed); err != nil {
			return 95
		}
		return 0
	case "exit3":
		return 3
	case "block":
		// 停止されなかった場合でも残留しないよう上限を設ける。
		time.Sleep(2 * time.Minute)
		return 97
	default:
		return 96
	}
}

func hasEnv(name string) bool {
	_, ok := os.LookupEnv(name)
	return ok
}

func hasEnvPrefix(prefix string) bool {
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, prefix) {
			return true
		}
	}
	return false
}

// childRecord は子が1回の起動ごとに記録する観測結果。
type childRecord struct {
	Label      string `json:"label"`
	PID        int    `json:"pid"`
	Allowed    string `json:"allowed"`
	DeniedSeen bool   `json:"deniedSeen"`
	RunnerSeen bool   `json:"runnerSeen"`
}

// testToken は秘密値の流出検査に使うマーカーを兼ねる認証トークン。
const testToken = "g07-secret-token-4f9c2e"

// testEnv は1つの serve 構成（隔離した port・DB・定義・基底ディレクトリ）を表す。
type testEnv struct {
	port       int
	dataDir    string
	configPath string
	baseDir    string
	vars       map[string]string
}

// newEnv は隔離した構成を作成する。データディレクトリは serve が作成する。
func newEnv(t *testing.T) *testEnv {
	t.Helper()
	return newEnvWithJob(t, nil)
}

func newEnvWithJob(t *testing.T, configure func(map[string]any)) *testEnv {
	t.Helper()
	root := t.TempDir()
	baseDir := filepath.Join(root, "base")
	if err := os.Mkdir(baseDir, 0o700); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		t.Fatal(err)
	}

	job := map[string]any{
		"executable":     executable,
		"baseDir":        baseDir,
		"args":           []string{childArg, "{{mode}}"},
		"stdinTemplate":  "{{label}}",
		"parameters":     map[string]any{"mode": []string{"exit0", "exit3", "block"}, "label": nil},
		"envAllow":       []string{"G07_ALLOWED"},
		"timeoutSeconds": 120,
	}
	if configure != nil {
		configure(job)
	}
	definitions := map[string]any{"jobs": map[string]any{"g07": job}}
	data, err := json.Marshal(definitions)
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "jobs.json")
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatal(err)
	}

	e := &testEnv{
		port:       freePort(t),
		dataDir:    filepath.Join(root, "data"),
		configPath: configPath,
		baseDir:    baseDir,
	}
	e.vars = map[string]string{
		"AGENT_RUNNER_PORT":     strconv.Itoa(e.port),
		"AGENT_RUNNER_DATA_DIR": e.dataDir,
		"AGENT_RUNNER_CONFIG":   configPath,
		"AGENT_RUNNER_TOKEN":    testToken,
		"G07_ALLOWED":           "allowed-value",
		"G07_DENIED":            "denied-value",
	}
	return e
}

// freePort は一時的に空いているループバックのポートを返す。
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

// instance は起動した serve プロセスを表す。
type instance struct {
	env           *testEnv
	cmd           *exec.Cmd
	stderr        *lockedBuffer
	done          chan struct{}
	code          int
	secretMarkers []string
}

// lockedBuffer はプロセスの標準エラーを並行に読めるよう保護する。
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// launch は serve を起動する。親の環境は引き継がず、構成の変数だけを渡す。
// テスト終了時にまだ動いていれば強制終了して回収する。
func launch(t *testing.T, e *testEnv) *instance {
	t.Helper()
	cmd := exec.Command(serveBinary, "serve")
	for name, value := range e.vars {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	inst := &instance{env: e, cmd: cmd, stderr: &lockedBuffer{}, done: make(chan struct{})}
	cmd.Stdout = io.Discard
	cmd.Stderr = inst.stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = cmd.Wait()
		inst.code = cmd.ProcessState.ExitCode()
		close(inst.done)
	}()
	t.Cleanup(inst.terminate)
	return inst
}

// terminate はテスト終了時にまだ動いている serve を SIGTERM で停止し、直接子を回収させる。
// 停止しなければ強制終了する。強制終了では直接子が残り得るため、通常は SIGTERM で終わらせる。
func (i *instance) terminate() {
	select {
	case <-i.done:
		return
	default:
	}
	_ = i.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-i.done:
	case <-time.After(waitFor):
		_ = i.cmd.Process.Kill()
		<-i.done
	}
}

// start は serve を起動し、healthz が応答するまで待つ。
func start(t *testing.T, e *testEnv) *instance {
	t.Helper()
	inst := launch(t, e)
	inst.awaitReady(t)
	return inst
}

func (i *instance) awaitReady(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(waitFor)
	for {
		select {
		case <-i.done:
			t.Fatalf("serve が起動前に終了した: code %d\n%s", i.code, i.stderr.String())
		default:
		}
		// 起動確認の接続が後続テストの接続枠を占有しないようにする。
		status, _ := i.request(t, http.MethodGet, "/healthz", "", func(r *http.Request) {
			r.Close = true
		})
		if status == http.StatusOK {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve の起動を待ちきれない\n%s", i.stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// signal はシグナルを送り、終了コードを返す。
func (i *instance) signal(t *testing.T, sig syscall.Signal) int {
	t.Helper()
	if err := i.cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
	return i.awaitExit(t)
}

func (i *instance) awaitExit(t *testing.T) int {
	t.Helper()
	select {
	case <-i.done:
		return i.code
	case <-time.After(waitFor):
		t.Fatalf("serve の終了を待ちきれない\n%s", i.stderr.String())
		return -1
	}
}

// request は認証済みの要求を送る。mutate で宛先・資格情報を書き換えられる。
// 接続できない場合は状態 0 を返す。
func (i *instance) request(t *testing.T, method, path, body string, mutate func(*http.Request)) (int, []byte) {
	t.Helper()
	url := "http://127.0.0.1:" + strconv.Itoa(i.env.port) + path
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testToken)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if mutate != nil {
		mutate(req)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, data
}

// jobView は API のジョブ表現。
type jobView struct {
	ID              string  `json:"id"`
	Type            string  `json:"type"`
	State           string  `json:"state"`
	StartedAt       *string `json:"startedAt"`
	FinishedAt      *string `json:"finishedAt"`
	ExitCode        *int    `json:"exitCode"`
	ErrorCode       *string `json:"errorCode"`
	LogRef          *string `json:"logRef"`
	Truncated       bool    `json:"truncated"`
	CancelRequested bool    `json:"cancelRequested"`
}

type errorView struct {
	Error struct {
		Code string `json:"code"`
		ID   string `json:"id"`
	} `json:"error"`
}

func submitBody(t *testing.T, mode, label, key string) string {
	t.Helper()
	body := map[string]any{"type": "g07", "params": map[string]string{"mode": mode, "label": label}}
	if key != "" {
		body["idempotencyKey"] = key
	}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// submit はジョブを投入し、期待した状態で受理されたジョブを返す。
// 投入したパラメータと冪等キーはログ漏洩検査の目印として記録する。
func (i *instance) submit(t *testing.T, mode, label, key string, want int) jobView {
	t.Helper()
	if label != "" {
		i.secretMarkers = append(i.secretMarkers, label)
	}
	if key != "" {
		i.secretMarkers = append(i.secretMarkers, key)
	}
	status, data := i.request(t, http.MethodPost, "/jobs", submitBody(t, mode, label, key), nil)
	if status != want {
		t.Fatalf("POST /jobs = %d %s, want %d", status, data, want)
	}
	return decode[jobView](t, data)
}

func (i *instance) get(t *testing.T, id string) jobView {
	t.Helper()
	status, data := i.request(t, http.MethodGet, "/jobs/"+id, "", nil)
	if status != http.StatusOK {
		t.Fatalf("GET /jobs/%s = %d %s", id, status, data)
	}
	return decode[jobView](t, data)
}

func (i *instance) cancel(t *testing.T, id string, want int) jobView {
	t.Helper()
	status, data := i.request(t, http.MethodPost, "/jobs/"+id+"/cancel", "", nil)
	if status != want {
		t.Fatalf("POST /jobs/%s/cancel = %d %s, want %d", id, status, data, want)
	}
	return decode[jobView](t, data)
}

// awaitState はジョブが指定状態になるまで API で照会する。
func (i *instance) awaitState(t *testing.T, id, state string) jobView {
	t.Helper()
	deadline := time.Now().Add(waitFor)
	for {
		job := i.get(t, id)
		if job.State == state {
			return job
		}
		if time.Now().After(deadline) {
			t.Fatalf("ジョブ %s の状態 = %s, want %s", id, job.State, state)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func decode[T any](t *testing.T, data []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatalf("応答を解釈できない: %v: %s", err, data)
	}
	return v
}

// runs は子の起動記録を返す。
func (e *testEnv) runs(t *testing.T) []childRecord {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(e.baseDir, "runs.log"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var records []childRecord
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		records = append(records, decode[childRecord](t, scanner.Bytes()))
	}
	return records
}

// awaitRuns は子の起動記録が n 件になるまで待つ。子の記録の到達を同期点とし、
// 以後の操作が実行中の子に対して行われることを保証する。
func (e *testEnv) awaitRuns(t *testing.T, n int) []childRecord {
	t.Helper()
	deadline := time.Now().Add(waitFor)
	for {
		records := e.runs(t)
		if len(records) >= n {
			return records
		}
		if time.Now().After(deadline) {
			t.Fatalf("子の起動記録 = %d 件, want %d", len(records), n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// labelCount は指定ラベルの起動回数を返す。
func labelCount(records []childRecord, label string) int {
	n := 0
	for _, r := range records {
		if r.Label == label {
			n++
		}
	}
	return n
}

// alive はプロセスが存在するかを返す。
func alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// awaitGone はプロセスが消えるまで待つ。
func awaitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(waitFor)
	for alive(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("プロセス %d が残留している", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// killOrphan は serve の強制終了で残った直接子を回収対象として登録し、直ちに停止する。
func killOrphan(t *testing.T, pid int) {
	t.Helper()
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		t.Fatal(err)
	}
	awaitGone(t, pid)
}

// logEvents は serve の標準エラーを JSON 行として解釈し、全行が構造化され秘密値・入力値を含まないことを確認する。
func (i *instance) logEvents(t *testing.T) []map[string]any {
	t.Helper()
	text := i.stderr.String()
	if strings.Contains(text, testToken) {
		t.Fatalf("サービスログに認証トークンが含まれる:\n%s", text)
	}
	if strings.Contains(text, "denied-value") || strings.Contains(text, "allowed-value") {
		t.Fatalf("サービスログに環境変数の値が含まれる:\n%s", text)
	}
	for _, marker := range i.secretMarkers {
		if strings.Contains(text, marker) {
			t.Fatalf("サービスログに入力値（%q）が含まれる:\n%s", marker, text)
		}
	}
	var events []map[string]any
	for line := range strings.Lines(text) {
		event := decode[map[string]any](t, []byte(line))
		if _, ok := event["event"].(string); !ok {
			t.Fatalf("event 項目のないログ行: %s", line)
		}
		events = append(events, event)
	}
	return events
}

// findEvent は指定イベントの最初のログ行を返す。
func findEvent(events []map[string]any, name string) (map[string]any, bool) {
	for _, e := range events {
		if e["event"] == name {
			return e, true
		}
	}
	return nil, false
}

func (i *instance) requireEvent(t *testing.T, name string) map[string]any {
	t.Helper()
	event, ok := findEvent(i.logEvents(t), name)
	if !ok {
		t.Fatalf("ログにイベント %s がない:\n%s", name, i.stderr.String())
	}
	return event
}
