//go:build darwin || linux

package claudesub_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	resultv1 "github.com/crelua/agent-runner/examples/jobs/result-v1"
	"github.com/crelua/agent-runner/internal/runner"
)

// G02・G04（Claude 側）: 配布定義とラッパーを runner の起動経路に通し、認証・固定出力・直接の子を確認する。

var claudeSubTypes = []string{"claude-sub-implementation", "claude-sub-code-review"}

// setCredentials は serve の環境を模す。別の課金経路の値も置き、選ばれないことを判別できるようにする。
func setCredentials(t *testing.T, oauth string) {
	t.Helper()
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", oauth)
	t.Setenv("ANTHROPIC_API_KEY", apiKey)
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "synthetic-other-token")
	t.Setenv("CLAUDE_CODE_USE_BEDROCK", "1")
}

func TestClaudeSubDeliversResultToFixedFile(t *testing.T) {
	for _, jobType := range claudeSubTypes {
		t.Run(jobType, func(t *testing.T) {
			f := newFixture(t)
			setCredentials(t, oauthToken)
			f.api.respond(http.StatusOK, successEnvelope(t, strings.TrimPrefix(jobType, "claude-sub-")))

			result := f.execute(t, jobType)

			if result.ErrorCode != "" || result.ExitCode == nil || *result.ExitCode != 0 {
				t.Fatalf("実行結果 = %+v; want 成功", result)
			}
			if got := f.log(t); got != "stand-in diagnostic: [REDACTED]\n" {
				t.Errorf("ジョブログ = %q; want 伏せ字後の stderr だけ", got)
			}
			accepted, err := receive(jobType, "succeeded", *result.ExitCode, filepath.Dir(f.resultPath()))
			if err != nil || accepted.TechnicalVerdict != "PASS" || accepted.RegistrationStatus != "pending" {
				t.Errorf("受領 = %+v, %v; want PASS・pending", accepted, err)
			}
		})
	}
}

func TestClaudeSubStartsCLIWithFixedEnvironment(t *testing.T) {
	for _, jobType := range claudeSubTypes {
		t.Run(jobType, func(t *testing.T) {
			f := newFixture(t)
			setCredentials(t, oauthToken)
			inv := f.prepare(t, jobType)

			result := f.execute(t, jobType)

			if result.ErrorCode != "" {
				t.Fatalf("実行結果 = %+v", result)
			}
			got := f.observation(t)
			if !slices.Equal(got.Args[1:], withAssignedWorktree(t, inv.Args, inv.Dir)) || got.Stdin != inv.Stdin || got.Dir != inv.Dir {
				t.Error("固定引数（差込位置を除く）・固定指示・作業ディレクトリが CLI にそのまま渡っていない")
			}
			if strings.Contains(strings.Join(got.Args, "\n"), oauthToken) {
				t.Error("トークンが引数にある")
			}
			f.requireFixedEnvironment(t, got.Env)
		})
	}
}

// requireFixedEnvironment は、シェル自身が加える変数を除いた環境が固定の集合と一致することを確認する。
func (f *fixture) requireFixedEnvironment(t *testing.T, env []string) {
	t.Helper()
	got := slices.DeleteFunc(slices.Clone(env), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.Contains([]string{"PWD", "OLDPWD", "SHLVL", "_"}, name)
	})
	want := []string{
		"PATH=" + os.Getenv("PATH"),
		"CLAUDE_CODE_OAUTH_TOKEN=" + oauthToken,
		"HOME=" + f.home,
		"CLAUDE_CONFIG_DIR=" + f.home + "/.claude",
		"CLAUDE_CODE_TMPDIR=" + f.slot + "/cli-tmp",
		"CLAUDE_AGENT_SDK_DISABLE_BUILTIN_AGENTS=1",
		"CLAUDE_CODE_DISABLE_BUNDLED_SKILLS=1",
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("CLI の環境 = %q;\nwant %q", got, want)
	}
}

// TestWrapperDropsAlternativeCredentials は envAllow の誤設定で別の認証が渡った場合を直接起動で再現する。
func TestWrapperDropsAlternativeCredentials(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, f.wrapper, f.prepare(t, "claude-sub-code-review").Args...)
	cmd.Dir = f.worktree()
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "CLAUDE_CODE_OAUTH_TOKEN=" + oauthToken,
		"ANTHROPIC_API_KEY=" + apiKey, "ANTHROPIC_AUTH_TOKEN=x", "ANTHROPIC_BASE_URL=http://127.0.0.1:1",
		"CLAUDE_CODE_USE_BEDROCK=1", "CLAUDE_CODE_USE_VERTEX=1", "CLAUDE_CODE_USE_FOUNDRY=1",
	}

	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}

	f.requireFixedEnvironment(t, f.observation(t).Env)
}

// TestWrapperRunsNoCommandBeforeCLI は、トークンを継承する子プロセスを起動前の確認で作らないことを確認する。
// 空の PATH では、sh の組み込みでないコマンドの呼出しが診断または失敗として現れる。
func TestWrapperRunsNoCommandBeforeCLI(t *testing.T) {
	for _, jobType := range claudeSubTypes {
		t.Run(jobType, func(t *testing.T) {
			f := newFixture(t)
			setCredentials(t, oauthToken)
			t.Setenv("PATH", t.TempDir())

			result := f.execute(t, jobType)

			if got := f.log(t); result.ErrorCode != "" || got != "stand-in diagnostic: [REDACTED]\n" {
				t.Fatalf("実行結果 = %+v, ジョブログ = %q; want 外部コマンドなしで CLI まで到達", result, got)
			}
			f.requireFixedEnvironment(t, f.observation(t).Env)
		})
	}
}

func TestClaudeSubFailsWithoutToken(t *testing.T) {
	for _, jobType := range claudeSubTypes {
		for _, unset := range []bool{true, false} {
			t.Run(jobType+map[bool]string{true: "/unset", false: "/empty"}[unset], func(t *testing.T) {
				f := newFixture(t)
				setCredentials(t, "")
				if unset {
					if err := os.Unsetenv("CLAUDE_CODE_OAUTH_TOKEN"); err != nil {
						t.Fatal(err)
					}
				}

				result := f.execute(t, jobType)

				requireFailure(t, result)
				if got := f.log(t); got != "claude-sub launch: authentication: CLAUDE_CODE_OAUTH_TOKEN is not set\n" {
					t.Errorf("診断 = %q; want 認証が原因と分かる固定文言", got)
				}
				f.requireNotStarted(t)
				if _, err := os.Stat(f.resultPath()); !os.IsNotExist(err) {
					t.Errorf("結果ファイルが作られた: %v", err)
				}
			})
		}
	}
}

func TestClaudeSubReportsRejectedToken(t *testing.T) {
	// 2.1.345 が模擬の 401 に対して返した外包のうち、診断に使う項目。subtype は success になる。
	const rejected = `{"type":"result","subtype":"success","is_error":true,"api_error_status":401,` +
		`"result":"Failed to authenticate. API Error: 401 Invalid bearer token"}`
	for _, jobType := range claudeSubTypes {
		t.Run(jobType, func(t *testing.T) {
			f := newFixture(t)
			setCredentials(t, oauthToken)
			f.api.respond(http.StatusUnauthorized, rejected)

			result := f.execute(t, jobType)

			requireFailure(t, result)
			if got := readFile(t, f.resultPath()); got != rejected {
				t.Errorf("保存された診断 = %q; want 認証拒否の外包", got)
			}
			if strings.Contains(f.log(t), oauthToken) {
				t.Error("ジョブログにトークンがある")
			}
			f.requireOnlyBearer(t)
			for _, status := range []string{"failed", "succeeded"} {
				if got, err := receive(jobType, status, 0, filepath.Dir(f.resultPath())); err == nil {
					t.Errorf("認証拒否を %s として受領した: %+v", status, got)
				}
			}
		})
	}
}

// requireOnlyBearer は推論要求が指定したトークンの1件だけで、API キーを使っていないことを確認する。
func (f *fixture) requireOnlyBearer(t *testing.T) {
	t.Helper()
	requests := f.api.received()
	if len(requests) != 1 || requests[0].Get("Authorization") != "Bearer "+oauthToken || requests[0].Get("X-Api-Key") != "" {
		t.Errorf("認証要求が指定トークンの1件だけでない: %d 件", len(requests))
	}
}

func TestWrapperRefusesUnpreparedPlacement(t *testing.T) {
	const old = "previous result"
	tests := []struct {
		name, reason string
		breakIt      func(t *testing.T, f *fixture)
	}{
		{"existing-result", "output directory is not empty", func(t *testing.T, f *fixture) {
			writeFile(t, f.resultPath(), old, 0o600)
		}},
		{"hidden-leftover", "output directory is not empty", func(t *testing.T, f *fixture) {
			writeFile(t, filepath.Join(f.slot, "output", ".partial"), old, 0o600)
		}},
		{"dangling-link", "output directory is not empty", func(t *testing.T, f *fixture) {
			mustDo(t, os.Symlink(filepath.Join(f.root, "elsewhere"), f.resultPath()))
		}},
		{"newline-name", "output directory is not empty", func(t *testing.T, f *fixture) {
			writeFile(t, filepath.Join(f.slot, "output", "\n"), old, 0o600)
		}},
		{"dot-newline-name", "output directory is not empty", func(t *testing.T, f *fixture) {
			writeFile(t, filepath.Join(f.slot, "output", ".\n"), old, 0o600)
		}},
		{"double-dot-prefix", "output directory is not empty", func(t *testing.T, f *fixture) {
			writeFile(t, filepath.Join(f.slot, "output", "..."), old, 0o600)
		}},
		{"glob-character-name", "output directory is not empty", func(t *testing.T, f *fixture) {
			writeFile(t, filepath.Join(f.slot, "output", "*"), old, 0o600)
		}},
		{"missing-output", "output directory is not prepared", func(t *testing.T, f *fixture) {
			mustDo(t, os.Remove(filepath.Join(f.slot, "output")))
		}},
		{"linked-output", "output directory is not prepared", func(t *testing.T, f *fixture) {
			mustDo(t, os.Remove(filepath.Join(f.slot, "output")))
			mustDo(t, os.Symlink(t.TempDir(), filepath.Join(f.slot, "output")))
		}},
		{"missing-cli-tmp", "CLI temporary directory is not prepared", func(t *testing.T, f *fixture) {
			mustDo(t, os.Remove(filepath.Join(f.slot, "cli-tmp")))
		}},
		{"missing-home", "dedicated HOME is not prepared", func(t *testing.T, f *fixture) {
			mustDo(t, os.RemoveAll(f.home))
		}},
		{"saved-login", "authentication: saved login exists in dedicated HOME", func(t *testing.T, f *fixture) {
			writeFile(t, filepath.Join(f.home, ".claude", ".credentials.json"), "{}", 0o600)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			setCredentials(t, oauthToken)
			tt.breakIt(t, f)

			result := f.execute(t, "claude-sub-code-review")

			requireFailure(t, result)
			if got := f.log(t); got != "claude-sub launch: "+tt.reason+"\n" {
				t.Errorf("診断 = %q; want %q", got, tt.reason)
			}
			f.requireNotStarted(t)
			if tt.name == "existing-result" && readFile(t, f.resultPath()) != old {
				t.Error("前回の結果が変更された")
			}
		})
	}
}

// TestWrapperRefusesUninspectableOutput は、読めない枠を空と取り違えないことを、中身がある枠で確認する。
func TestWrapperRefusesUninspectableOutput(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root では権限による読取拒否を再現できないため省略")
	}
	for name, mode := range map[string]os.FileMode{"no-read": 0o300, "no-search": 0o600} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			setCredentials(t, oauthToken)
			output := filepath.Join(f.slot, "output")
			writeFile(t, filepath.Join(output, "leftover"), "previous result", 0o600)
			t.Cleanup(func() { _ = os.Chmod(output, 0o700) })
			mustDo(t, os.Chmod(output, mode))

			result := f.execute(t, "claude-sub-code-review")

			requireFailure(t, result)
			// 前に sh 自身の診断が付く場合がある。
			if got := f.log(t); !strings.HasSuffix(got, "claude-sub launch: cannot inspect output directory\n") {
				t.Errorf("診断 = %q; want 枠を確認できない旨", got)
			}
			f.requireNotStarted(t)
		})
	}
}

// TestClaudeSubStopsCLIDirectly は、取消と期限が exec 後の CLI 自身に届くことを確認する。
// ラッパーが親として残る実装では、代役のプロセスが停止後も残る。
func TestClaudeSubStopsCLIDirectly(t *testing.T) {
	for _, code := range []string{"canceled", "timeout"} {
		t.Run(code, func(t *testing.T) {
			f := newFixture(t)
			setCredentials(t, oauthToken)
			f.api.hold()
			inv := f.prepare(t, "claude-sub-implementation")
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			if code == "timeout" {
				inv.Timeout = 3 * time.Second
			}

			done := make(chan runner.Result, 1)
			go func() { done <- runner.Execute(ctx, inv, "1", f.dataDir()) }()
			// 要求の到達を同期点とし、CLI の実行中に停止させる。
			select {
			case <-f.api.arrived:
			case result := <-done:
				t.Fatalf("CLI の要求前に終了した: %+v", result)
			}
			pid := f.observation(t).PID
			if code == "canceled" {
				cancel()
			}
			result := <-done

			if !result.Started || result.ErrorCode != code || result.ExitCode != nil {
				t.Errorf("実行結果 = %+v; want %s", result, code)
			}
			if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
				t.Errorf("停止後の CLI プロセスの確認 = %v; want 回収済み", err)
				// 残った代役を後続のテストへ持ち越さない。
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		})
	}
}

// TestLegacyClaudeKeepsAPIKeyRoute は、従来の定義が API キーだけで認証要求を送ることを確認する（G04）。
func TestLegacyClaudeKeepsAPIKeyRoute(t *testing.T) {
	for _, jobType := range []string{"claude-implementation", "claude-code-review"} {
		t.Run(jobType, func(t *testing.T) {
			f := newFixture(t)
			setCredentials(t, oauthToken)
			t.Setenv("HOME", f.root)
			f.api.respond(http.StatusOK, "legacy report")

			result := f.execute(t, jobType)

			if result.ErrorCode != "" {
				t.Fatalf("実行結果 = %+v; want 成功", result)
			}
			requests := f.api.received()
			if len(requests) != 1 || requests[0].Get("X-Api-Key") != apiKey || requests[0].Get("Authorization") != "" {
				t.Errorf("認証要求が API キーの1件だけでない: %d 件", len(requests))
			}
			got := f.observation(t)
			if !slices.Contains(got.Args, "--bare") || slices.Contains(got.Env, "CLAUDE_CODE_OAUTH_TOKEN="+oauthToken) {
				t.Error("--bare がないか、サブスクリプションのトークンが渡っている")
			}
			if log := f.log(t); log != "stand-in diagnostic: [REDACTED]\nlegacy report" {
				t.Errorf("ジョブログ = %q; want 従来どおり stdout と stderr", log)
			}
		})
	}
}

func requireFailure(t *testing.T, result runner.Result) {
	t.Helper()
	if result.ErrorCode != "nonzero_exit" || result.ExitCode == nil || *result.ExitCode != 1 {
		t.Fatalf("実行結果 = %+v; want nonzero_exit・終了コード 1", result)
	}
}

func mustDo(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func successEnvelope(t *testing.T, stage string) string {
	t.Helper()
	summary := ""
	if stage == "implementation" {
		summary = "既存実装が条件を満たすため変更なし"
	}
	data, err := json.Marshal(map[string]any{
		"type": "result", "subtype": "success", "is_error": false,
		"structured_output": map[string]any{
			"version": 1, "stage": stage, "targetSha": targetSHA, "runId": "run-1",
			"technicalVerdict": "PASS", "report": "合成の報告", "unperformedChecks": []any{},
			"findings": []any{}, "resolvedFindingIds": []any{}, "changeSummary": summary, "commitMessage": "",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// receive は T01 の受領例に、当該予約の記録と固定した枠を渡す。
func receive(jobType, state string, exitCode int, dir string) (*resultv1.Accepted, error) {
	changed := false
	return resultv1.Receive(
		resultv1.Reservation{
			Assignment: resultv1.Assignment{
				ReservationID: "run-1", JobType: jobType, IssueNumber: issue, WorkDir: workDir, TargetSHA: targetSHA,
				PreparedScope: "合成の割当", Checks: []resultv1.Check{}, PriorFindings: []resultv1.PriorFinding{},
			},
			IdempotencyKey: "key-1", ObservedHEAD: targetSHA, WorktreeChanged: &changed,
		},
		resultv1.Submission{ReservationID: "run-1", JobType: jobType, WorkDir: workDir, IdempotencyKey: "key-1", JobID: "1"},
		resultv1.JobStatus{ID: "1", Type: jobType, State: state, ExitCode: &exitCode},
		resultv1.Snapshot{Dir: dir, ReservationID: "run-1", PreparedEmpty: true, Sealed: true},
	)
}
