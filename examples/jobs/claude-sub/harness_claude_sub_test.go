//go:build darwin || linux

package claudesub_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crelua/agent-runner/internal/jobdef"
	"github.com/crelua/agent-runner/internal/runner"
	"github.com/crelua/agent-runner/tools/profilegen"
)

// 配布設定・ラッパーを一時実体へ置換し、Claude Code の代役を runner の実経路で起動するハーネス。
// 代役は認証の送り方と結果の外包だけを模す。実際の CLI の挙動は受入工程（G05）で確認する。

const (
	issue     = "141"
	workDir   = "issue-" + issue
	targetSHA = "0123456789abcdef0123456789abcdef01234567"
	// 合成値。実在の認証情報の形式にしない。
	oauthToken = "synthetic-oauth-value"
	apiKey     = "synthetic-api-key-value"
)

func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "claude" {
		os.Exit(runStandIn())
	}
	os.Exit(m.Run())
}

// observation は代役が受け取った起動情報。
type observation struct {
	PID   int
	Args  []string
	Env   []string
	Stdin string
	Dir   string
}

// runStandIn は起動情報を記録し、模擬の認証先へ1回だけ要求してから結果の外包を stdout に出す。
func runStandIn() int {
	bin := filepath.Dir(os.Args[0])
	endpoint, err := os.ReadFile(filepath.Join(bin, "endpoint"))
	if err != nil {
		return 90
	}
	stdin, err := io.ReadAll(os.Stdin)
	if err != nil {
		return 91
	}
	dir, err := os.Getwd()
	if err != nil {
		return 92
	}
	data, err := json.Marshal(observation{os.Getpid(), os.Args, os.Environ(), string(stdin), dir})
	if err != nil || os.WriteFile(filepath.Join(bin, "observation"), data, 0o600) != nil {
		return 93
	}

	request, err := http.NewRequest(http.MethodPost, string(endpoint), strings.NewReader("{}"))
	if err != nil {
		return 94
	}
	secret := os.Getenv("CLAUDE_CODE_OAUTH_TOKEN")
	if slices.Contains(os.Args, "--bare") {
		secret = os.Getenv("ANTHROPIC_API_KEY")
		request.Header.Set("X-Api-Key", secret)
	} else {
		request.Header.Set("Authorization", "Bearer "+secret)
	}
	fmt.Fprintf(os.Stderr, "stand-in diagnostic: %s\n", secret)

	client := http.Client{Timeout: time.Minute}
	response, err := client.Do(request)
	if err != nil {
		return 95
	}
	defer func() { _ = response.Body.Close() }()
	if _, err := io.Copy(os.Stdout, response.Body); err != nil {
		return 96
	}
	if response.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

type fixture struct {
	root, bin, slot, home, wrapper string
	jobs                           *jobdef.Set
	api                            *mockAPI
}

// newFixture は配布物を root 配下の実パスに置換し、呼出元が準備した空の枠と専用 HOME を用意する。
func newFixture(t *testing.T) *fixture {
	t.Helper()

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{
		root: root, bin: filepath.Join(root, "bin"), slot: filepath.Join(root, "slot"),
		home: filepath.Join(root, "sub-home"), wrapper: filepath.Join(root, "bin", "claude-sub-exec"),
		api: newMockAPI(t),
	}
	for _, dir := range []string{
		f.bin, filepath.Join(root, "worktrees", workDir), filepath.Join(f.home, ".claude"),
		filepath.Join(f.slot, "output"), filepath.Join(f.slot, "cli-tmp"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, filepath.Join(f.bin, "claude")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(f.bin, "endpoint"), f.api.url, 0o600)
	for _, unused := range []string{"codex", "copilot", "codex-sub"} {
		writeFile(t, filepath.Join(f.bin, unused), "#!/bin/sh\nexit 99\n", 0o700)
	}
	f.install(t)
	return f
}

func (f *fixture) install(t *testing.T) {
	t.Helper()

	const marker = "/ABSOLUTE/PATH/TO/"
	// 同じ位置では先の組が優先されるため、前方一致する名前は長いものから並べる。
	replacer := strings.NewReplacer(
		marker+"claude-sub-exec", f.wrapper,
		marker+"claude", filepath.Join(f.bin, "claude"),
		marker+"codex", filepath.Join(f.bin, "codex"),
		marker+"copilot", filepath.Join(f.bin, "copilot"),
		marker+"WORKTREES", filepath.Join(f.root, "worktrees"),
		marker+"AGENT-RUNNER-CLAUDE-SUB-HOME", f.home,
		marker+"AGENT-RUNNER-SLOT", f.slot,
	)
	writeFile(t, f.wrapper, replacer.Replace(readFile(t, "claude-sub-exec.sh")), 0o700)
	config := filepath.Join(f.root, "profiles.json")
	writeFile(t, config, replacer.Replace(readFile(t, "../profiles.json")), 0o600)

	candidate := filepath.Join(f.root, "candidate")
	if err := profilegen.Generate(config, candidate); err != nil {
		t.Fatal(err)
	}
	jobs, err := jobdef.Load(filepath.Join(candidate, "jobs.json"))
	if err != nil {
		t.Fatal(err)
	}
	f.jobs = jobs
}

func (f *fixture) prepare(t *testing.T, jobType string) jobdef.Invocation {
	t.Helper()
	definition, ok := f.jobs.Lookup(jobType)
	if !ok {
		t.Fatalf("定義 %s がない", jobType)
	}
	inv, err := definition.Prepare(map[string]string{"issue_number": issue}, workDir)
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

func (f *fixture) execute(t *testing.T, jobType string) runner.Result {
	t.Helper()
	return runner.Execute(t.Context(), f.prepare(t, jobType), "1", f.dataDir())
}

func (f *fixture) dataDir() string    { return filepath.Join(f.root, "data") }
func (f *fixture) worktrees() string  { return filepath.Join(f.root, "worktrees") }
func (f *fixture) worktree() string   { return filepath.Join(f.worktrees(), workDir) }
func (f *fixture) resultPath() string { return filepath.Join(f.slot, "output", "result.json") }

func (f *fixture) log(t *testing.T) string {
	t.Helper()
	return readFile(t, filepath.Join(f.dataDir(), "logs", "1.log"))
}

func (f *fixture) observation(t *testing.T) observation {
	t.Helper()
	var got observation
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(f.bin, "observation"))), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

// requireNotStarted は CLI の起動と、どの認証による要求もなかったことを確認する。
func (f *fixture) requireNotStarted(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(f.bin, "observation")); !os.IsNotExist(err) {
		t.Errorf("CLI が起動された: %v", err)
	}
	if got := f.api.received(); len(got) != 0 {
		t.Errorf("認証要求 = %d 件; want 0", len(got))
	}
}

// mockAPI は認証ヘッダーを記録する合成の推論先。
type mockAPI struct {
	url     string
	arrived chan struct{}

	mu       sync.Mutex
	requests []http.Header
	status   int
	body     string
	block    bool
}

func newMockAPI(t *testing.T) *mockAPI {
	t.Helper()
	api := &mockAPI{arrived: make(chan struct{}, 8), status: http.StatusOK, body: "{}"}
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)
	api.url = server.URL
	return api
}

func (a *mockAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// 本文を読み終えると、要求元の切断が r.Context に届く。
	_, _ = io.Copy(io.Discard, r.Body)
	a.mu.Lock()
	a.requests = append(a.requests, r.Header.Clone())
	status, body, block := a.status, a.body, a.block
	a.mu.Unlock()
	a.arrived <- struct{}{}
	if block {
		<-r.Context().Done()
		return
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func (a *mockAPI) respond(status int, body string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.status, a.body = status, body
}

func (a *mockAPI) hold() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.block = true
}

func (a *mockAPI) received() []http.Header {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.requests)
}

func writeFile(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
