package jobdef_test

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crelua/agent-runner/internal/jobdef"
	"github.com/crelua/agent-runner/internal/runner"
)

var codexSubSample = &cliSample{
	cli:        "codex-sub",
	file:       "examples/jobs/codex-sub.json",
	execMarker: "/ABSOLUTE/PATH/TO/codex-sub",
	stages:     []string{"implementation", "code-review"},
}

// TestCodexSubInvocation は配布投影を直接子として起動し、固定引数、環境分離、失敗の伝達を確認する。
func TestCodexSubInvocation(t *testing.T) {
	for _, stage := range []string{"implementation", "code-review"} {
		t.Run(stage, func(t *testing.T) {
			inv, root := prepareCodexSubSample(t, stage)
			requireCodexSubArgs(t, inv, stage)
			requireCodexSubPrompt(t, inv.Stdin, stage)

			result := runner.Execute(t.Context(), inv, "1", root)
			if !result.Started || result.ExitCode == nil || *result.ExitCode != 17 ||
				result.ErrorCode != "nonzero_exit" || result.LogRef == nil || result.Truncated {
				t.Fatalf("CLI 代役の終了を取得できない: %+v", result)
			}
			log, err := os.ReadFile(filepath.Join(root, *result.LogRef))
			if err != nil {
				t.Fatal(err)
			}
			if want := "fixture\n" + strings.Join(inv.Args, "\n") + "\n"; string(log) != want {
				t.Errorf("CLI 代役の引数または環境が不正: %q", log)
			}
		})
	}
}

func TestCodexSubCommandsUseDedicatedHome(t *testing.T) {
	config, err := os.ReadFile(filepath.Join(repoRoot, "examples/jobs/codex-sub-settings/config.toml"))
	if err != nil {
		t.Fatal(err)
	}

	// 配布テンプレートの固定形式から、対象テーブルにある HOME の代入をすべて拾う。
	var homes []string
	var inShellEnvSet bool
	for rawLine := range strings.SplitSeq(string(config), "\n") {
		line, _, _ := strings.Cut(rawLine, "#")
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			inShellEnvSet = line == "[shell_environment_policy.set]"
			continue
		}
		if !inShellEnvSet {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		switch strings.TrimSpace(key) {
		case "HOME", `"HOME"`, `'HOME'`:
			if ok {
				homes = append(homes, strings.TrimSpace(value))
			}
		}
	}

	want := []string{strconv.Quote(markerCodexSubHome)}
	if !slices.Equal(homes, want) {
		t.Errorf("shell_environment_policy.set の HOME = %q; want %q", homes, want)
	}
}

func prepareCodexSubSample(t *testing.T, stage string) (jobdef.Invocation, string) {
	t.Helper()
	env := newSampleEnv(t, codexSubSample.cli)
	data := substituteMarkers(t, codexSubSample.raw(t), codexSubSample, env)
	if data.executable != 2 || data.baseDir != 2 {
		t.Fatalf("配布投影のパスマーカー件数が不正: executable=%d baseDir=%d", data.executable, data.baseDir)
	}

	for name, value := range map[string]string{
		"HOME":               filepath.Join(env.root, "home"),
		"CODEX_HOME":         filepath.Join(env.root, "codex-home"),
		"PATH":               "/usr/bin:/bin",
		"OPENAI_API_KEY":     "fixture-api-key",
		"ANTHROPIC_API_KEY":  "fixture-anthropic-key",
		"GITHUB_TOKEN":       "fixture-github-token",
		"AGENT_RUNNER_TOKEN": "fixture-runner-token",
	} {
		t.Setenv(name, value)
	}
	// 意図的な非ゼロ終了。環境の不一致は別の終了値を返す。
	const executable = `#!/bin/sh
case "$HOME:$CODEX_HOME:$PATH" in
  *'/home:'*'/codex-home:/usr/bin:/bin') ;;
  *) exit 91 ;;
esac
[ -z "${OPENAI_API_KEY+x}${ANTHROPIC_API_KEY+x}${GITHUB_TOKEN+x}${AGENT_RUNNER_TOKEN+x}" ] || exit 92
printf 'fixture\n' >&2
printf '%s\n' "$@" >&2
exit 17
`
	if err := os.WriteFile(env.executable, []byte(executable), 0o700); err != nil {
		t.Fatal(err)
	}
	jobs, err := jobdef.Parse(data.data)
	if err != nil {
		t.Fatal(err)
	}
	def := mustLookup(t, jobs, codexSubSample.jobType(stage))
	inv, err := def.Prepare(map[string]string{"issue_number": sampleIssue}, sampleWorkDir)
	if err != nil {
		t.Fatal(err)
	}
	if inv.Executable != env.executable || inv.Dir != env.workDir {
		t.Fatalf("配布定義の実体または作業ディレクトリが不正: %q, %q", inv.Executable, inv.Dir)
	}
	return inv, filepath.Join(env.root, "state")
}

func requireCodexSubArgs(t *testing.T, inv jobdef.Invocation, stage string) {
	t.Helper()
	want := []string{
		"--ask-for-approval", "never", "-c", `default_permissions="` + stage + `"`,
		"exec", "--strict-config", "--ephemeral",
		"--output-schema", "/ABSOLUTE/PATH/TO/AGENT-RUNNER-TRUSTED/result-v1/result.schema.json",
		"--output-last-message", "/ABSOLUTE/PATH/TO/AGENT-RUNNER-SLOT/output/result.json",
		"-m", "gpt-6.2-sol", "-c", "model_reasoning_effort=high", "-",
	}
	if !slices.Equal(inv.Args, want) {
		t.Errorf("固定引数 = %q; want %q", inv.Args, want)
	}
	if !slices.Equal(inv.EnvAllow, []string{"HOME", "CODEX_HOME", "PATH"}) || len(inv.EnvRedact) != 0 {
		t.Errorf("CLI 環境の許可設定が不正: allow=%q redact=%q", inv.EnvAllow, inv.EnvRedact)
	}
}

func requireCodexSubPrompt(t *testing.T, prompt, stage string) {
	t.Helper()
	required := []string{
		"-----BEGIN ISSUE NUMBER-----\n46\n-----END ISSUE NUMBER-----",
		"jobType が codex-sub-" + stage,
		"owner=job の項目に工程 SKILL の必須検証と未実施時の判定を適用",
		"owner=caller は呼出元の後続検証",
		"必須文字列は後述の例外を除いて空や空白だけにしない",
	}
	switch stage {
	case "implementation":
		required = append(required, "findings と resolvedFindingIds は []", "差分がなければ空文字列")
	case "code-review":
		required = append(required,
			"changeSummary と commitMessage は空文字列",
			"先頭の ./ と末尾の / を付けない",
			"ディレクトリやファイルを特定できない場合は null",
			"前回指摘が誤りと確認した場合も解消",
			"ESCALATE とする場合は同じ id の continued",
		)
	}
	for _, fragment := range required {
		if !strings.Contains(prompt, fragment) {
			t.Errorf("固定指示文に %q がない", fragment)
		}
	}
}
