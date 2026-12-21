package jobdef_test

import (
	"errors"
	"os"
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
		args = append(args, "--add-dir", tmp, "--available-tools", "view", "bash", "create", "edit",
			"--allow-tool", "shell(go:*)", "--allow-tool", "shell(golangci-lint:*)",
			"--deny-tool", "write("+assignment+")", "--deny-tool", "write("+assignment+"/**)",
			"--deny-tool", "write(.git)", "--deny-tool", "write(**/.git/**)")
		if stage == "implementation" {
			args = append(args, "--allow-tool", "write")
		} else {
			args = append(args, "--allow-tool", "write("+tmp+"/**)",
				"--deny-tool", "write("+markerWorktrees+")", "--deny-tool", "write("+markerWorktrees+"/**)")
		}
	default:
		args = append(args, "--available-tools", "view", "bash")
		if stage == "plan-review" {
			args = append(args, "--allow-tool", "shell(python3:*)")
		}
	}
	return append(args, "--model", "gpt-5.4", "--reasoning-effort", "medium")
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
