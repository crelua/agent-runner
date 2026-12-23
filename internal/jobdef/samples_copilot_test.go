package jobdef_test

import (
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crelua/agent-runner/internal/jobdef"
)

func TestCopilotSamplesPrepareFixedInvocation(t *testing.T) {
	for _, stage := range stages {
		t.Run(stage, func(t *testing.T) {
			inv, env := prepareSample(t, copilotSample, stage)

			if inv.Executable != env.executable || inv.Dir != env.workDir || inv.WorkDir != "issue-46" {
				t.Error("固定実体または割当 Worktree が一致しない")
			}
			if want := copilotTimeout(stage); inv.Timeout != want {
				t.Errorf("timeout = %v; want %v", inv.Timeout, want)
			}
			wantEnv := []string{"HOME", "PATH", "COPILOT_HOME", "COPILOT_CACHE_HOME",
				"COPILOT_DISABLE_LOGIN_SHELL_ENV", "COPILOT_GITHUB_TOKEN"}
			if !slices.Equal(inv.EnvAllow, wantEnv) {
				t.Errorf("envAllow = %q; want %q", inv.EnvAllow, wantEnv)
			}
			if want := []string{"COPILOT_GITHUB_TOKEN"}; !slices.Equal(inv.EnvRedact, want) {
				t.Errorf("envRedact = %q; want %q", inv.EnvRedact, want)
			}
			// 完全一致により、Go 環境の上書きや追加の許可フラグも検出する。
			if want := copilotArgv(stage); !slices.Equal(inv.Args, want) {
				t.Errorf("argv = %q;\nwant %q", inv.Args, want)
			}
		})
	}
}

func copilotTimeout(stage string) time.Duration {
	switch stage {
	case "implementation":
		return time.Hour
	case "integration-test":
		return 30 * time.Minute
	default:
		return 15 * time.Minute
	}
}

func copilotArgv(stage string) []string {
	const assignment = markerSlot + "/assignment"
	const tmp = markerSlot + "/tmp"
	args := []string{
		"--sandbox", "--no-ask-user", "--no-auto-update", "--disallow-temp-dir",
		"--disable-builtin-mcps", "--sync-session=off", "--disable-client-telemetry",
		"--no-custom-instructions", "--secret-env-vars=COPILOT_GITHUB_TOKEN", "--add-dir", assignment,
	}
	switch stage {
	case "implementation", "integration-test":
		args = append(args, "--add-dir", tmp, "--available-tools", "view", "bash", "apply_patch",
			"--allow-tool", "shell(go:*)", "--allow-tool", "shell(golangci-lint:*)",
			"--deny-tool", "write("+assignment+")", "--deny-tool", "write("+assignment+"/**)",
			"--deny-tool", "write(.git)", "--deny-tool", "write(**/.git/**)")
		if stage == "implementation" {
			args = append(args, "--allow-tool", "write")
		} else {
			args = append(args, "--allow-tool", "write("+tmp+"/**)",
				"--deny-tool", "write("+markerWorktrees+")", "--deny-tool", "write("+markerWorktrees+"/**)")
		}
	case "plan-review":
		args = append(args, "--add-dir", markerTrusted, "--available-tools", "view", "bash",
			"--allow-tool", "shell(python3:*)")
	default:
		args = append(args, "--available-tools", "view", "bash")
	}
	return append(args, "--model", "gpt-6.2-sol", "--reasoning-effort", "medium")
}

func TestCopilotSamplesStdinContract(t *testing.T) {
	for _, stage := range stages {
		t.Run(stage, func(t *testing.T) {
			inv, _ := prepareSample(t, copilotSample, stage)

			if !inv.HasStdin {
				t.Fatal("固定指示が標準入力で渡されない")
			}
			for _, want := range []string{
				"-----BEGIN ISSUE NUMBER-----\n46\n-----END ISSUE NUMBER-----",
				"先頭ゼロなしの正の十進整数", "依頼番号不正",
				"全定義・全入口を通じて高々1件",
				markerSlot + "/assignment/assignment.json",
				"reservationId", "jobType", "issueNumber", "workDir", "targetSha", "preparedScope",
				"jobType\x60 が \x60copilot-" + stage + "\x60", "未準備または対象不一致",
				"`git rev-parse HEAD`",
				"判定: ESCALATE", "報告終端",
			} {
				if !strings.Contains(inv.Stdin, want) {
					t.Errorf("固定指示に %q がない", want)
				}
			}
			if strings.Index(inv.Stdin, "依頼番号不正") >= strings.Index(inv.Stdin, "/assignment/assignment.json") {
				t.Error("依頼番号を割当資料より先に照合していない")
			}
		})
	}
}

func TestCopilotSamplesStdinStagePermissions(t *testing.T) {
	const tmpCheck = "ls -A " + markerSlot + "/tmp"
	const validator = "python3 -I " + markerTrusted + "/development-workflow/scripts/validate-plan.py " +
		markerSlot + "/assignment/plan.json"
	obsoleteTools := regexp.MustCompile(`\b(?:create|edit)\b`)
	for _, stage := range stages {
		t.Run(stage, func(t *testing.T) {
			inv, _ := prepareSample(t, copilotSample, stage)
			stdin := inv.Stdin

			if name := obsoleteTools.FindString(stdin); name != "" {
				t.Errorf("固定指示に旧編集ツール %q が残っている", name)
			}
			for _, obsolete := range []string{".claude", ".mcp.json", "2.1.345"} {
				if strings.Contains(stdin, obsolete) {
					t.Errorf("固定指示に旧契約 %q が残っている", obsolete)
				}
			}
			writeStage := stage == "implementation" || stage == "integration-test"
			if strings.Contains(stdin, "apply_patch") != writeStage {
				t.Errorf("apply_patch の固定指示が書込工程の区分と一致しない")
			}
			if strings.Contains(stdin, tmpCheck) != writeStage {
				t.Errorf("専用一時領域の確認指示が書込工程の区分と一致しない")
			}
			if strings.Contains(stdin, validator) != (stage == "plan-review") {
				t.Errorf("固定検証コマンドの利用は計画レビューに限る")
			}
		})
	}
}

func TestCopilotSamplesStdinWriteStageScope(t *testing.T) {
	for _, tc := range []struct {
		stage string
		scope string
	}{
		{"implementation", "apply_patch で書き込めるのは割当 Worktree `issue-N`（Git 管理情報を除く）と専用一時領域"},
		{"integration-test", "apply_patch および bash で書き込めるのは専用一時領域"},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			inv, _ := prepareSample(t, copilotSample, tc.stage)

			for _, want := range []string{tc.scope, "隠し項目を含む全項目", "一時領域非空・未準備"} {
				if !strings.Contains(inv.Stdin, want) {
					t.Errorf("固定指示に %q がない", want)
				}
			}
		})
	}
}

func TestCopilotSamplesStdinPlanningDelegatesValidation(t *testing.T) {
	inv, _ := prepareSample(t, copilotSample, "implementation-planning")

	if !strings.Contains(inv.Stdin, "この工程では `python3` の実行を許可していないため") ||
		!strings.Contains(inv.Stdin, "原文 SHA-256 の計算は「未実施・呼出元へ」") {
		t.Error("計画検証の引継ぎ条件を固定指示に明記していない")
	}
}

func TestCopilotSamplesRejectNonExecutable(t *testing.T) {
	env := newSampleEnv(t, "copilot")
	data := mustSubstitute(t, copilotSample.raw(t), copilotSample, env)
	if err := os.Chmod(env.executable, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := jobdef.Parse(data); !errors.Is(err, jobdef.ErrInvalidDefinition) {
		t.Errorf("実行権限のない固定実体: err = %v; want %v", err, jobdef.ErrInvalidDefinition)
	}
}
