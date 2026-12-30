//go:build darwin || linux

package launchd_test

import (
	"os"
	"slices"
	"testing"

	"github.com/crelua/agent-runner/internal/jobdef"
	"github.com/crelua/agent-runner/internal/runner"
)

// TestUsageServeDouble は起動ラッパーの先で、実ジョブ定義と runner を使って CLI の代役だけを実行する。
func TestUsageServeDouble(t *testing.T) {
	if os.Getenv("AR_TEST_SERVE") != "1" || os.Getenv("AR_TEST_ROOT") == "" {
		return
	}
	f := usageFixture{root: os.Getenv("AR_TEST_ROOT"), mode: os.Getenv("AR_SUB_PROFILES")}
	if !slices.Equal(os.Args[len(os.Args)-2:], []string{"--", "serve"}) {
		t.Fatal("serve として起動されていない")
	}
	f.checkServeEnv(t)

	jobs, err := jobdef.Parse([]byte(readUsageFile(t, f.path("prefix/etc/jobs.json"))))
	if err != nil {
		t.Fatal(err)
	}
	for i, stage := range []string{"implementation", "code-review"} {
		if f.mode != usageClaude {
			f.runCLIDouble(t, jobs, usageCodex, stage, []string{"1", "3"}[i])
		}
		if f.mode != usageCodex {
			f.runCLIDouble(t, jobs, usageClaude, stage, []string{"2", "4"}[i])
		}
	}
	t.Logf("serve-double: %s complete", f.mode)
}

func (f usageFixture) checkServeEnv(t *testing.T) {
	t.Helper()
	want := map[string]string{
		"AGENT_RUNNER_ADDR":     "127.0.0.1",
		"AGENT_RUNNER_PORT":     "8080",
		"AGENT_RUNNER_CONFIG":   f.path("prefix/etc/jobs.json"),
		"AGENT_RUNNER_DATA_DIR": f.path("state/data"),
		"AGENT_RUNNER_TOKEN":    testToken,
		"PATH":                  usagePath,
		"HOME":                  f.path("usual home"),
	}
	if f.mode != usageClaude {
		want["HOME"] = f.path("codex-home")
		want["CODEX_HOME"] = f.path("codex-config")
	} else if _, ok := os.LookupEnv("CODEX_HOME"); ok {
		t.Error("Claude 単独起動に CODEX_HOME がある")
	}
	if f.mode != usageCodex {
		want["CLAUDE_CODE_OAUTH_TOKEN"] = usageOAuth
	} else if _, ok := os.LookupEnv("CLAUDE_CODE_OAUTH_TOKEN"); ok {
		t.Error("Codex 単独起動に Claude のトークンがある")
	}
	for name, value := range want {
		if os.Getenv(name) != value {
			t.Errorf("起動環境の %s が不一致", name)
		}
	}
}

func (f usageFixture) runCLIDouble(t *testing.T, jobs *jobdef.Set, cli, stage, id string) {
	t.Helper()
	jobType := cli + "-" + stage
	def, ok := jobs.Lookup(jobType)
	if !ok {
		t.Fatalf("定義がない: %s", jobType)
	}
	inv, err := def.Prepare(map[string]string{"issue_number": "1"}, "issue-1")
	if err != nil {
		t.Fatalf("%s: %v", jobType, err)
	}
	wantEnv := []string{"HOME", "CODEX_HOME", "PATH"}
	if cli == usageClaude {
		wantEnv = []string{"PATH", "CLAUDE_CODE_OAUTH_TOKEN"}
	}
	if !slices.Equal(inv.EnvAllow, wantEnv) {
		t.Fatalf("%s の envAllow が不一致: %v", jobType, inv.EnvAllow)
	}

	result := runner.Execute(t.Context(), inv, id, f.path("state"))
	if !result.Started || result.ExitCode == nil || *result.ExitCode != 0 || result.LogRef == nil {
		t.Fatalf("%s の代役が失敗: %+v", jobType, result)
	}
	// ログ参照はデータディレクトリからの相対パス。
	filename, want := f.path("state/"+*result.LogRef), "codex-double\n"
	if cli == usageClaude {
		filename, want = f.path("slot/output/result.json"), "claude-double\n"
	}
	if got := readUsageFile(t, filename); got != want {
		t.Fatalf("%s の代役の記録が不一致", jobType)
	}
	if cli == usageClaude {
		if err := os.Remove(filename); err != nil {
			t.Fatal(err)
		}
	}
}
