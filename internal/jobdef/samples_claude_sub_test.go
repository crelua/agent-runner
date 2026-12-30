package jobdef_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// G02: サブスクリプション用 Claude 定義の固定引数・環境・固定指示。期待値は計画 D01〜D03・D05 から独立に組み立てる。

const (
	// markerAssignedWorktree はラッパーが起動時の割当 Worktree の実パスに置き換える差込位置（配置後も残る）。
	markerAssignedWorktree  = "@AGENT-RUNNER-ASSIGNED-WORKTREE@"
	markerUserHome          = "/ABSOLUTE/PATH/TO/USER-HOME"
	markerRunnerHome        = "/ABSOLUTE/PATH/TO/AGENT-RUNNER-HOME"
	markerCodexSubHome      = "/ABSOLUTE/PATH/TO/CODEX-SUB-HOME"
	markerCodexSubCodexHome = "/ABSOLUTE/PATH/TO/CODEX-SUB-CODEX-HOME"
	markerGitCommonDir      = "/ABSOLUTE/PATH/TO/GIT-COMMON-DIR"
	claudeSubOutput         = markerSlot + "/output"
)

func TestClaudeSubSamplesPrepareFixedInvocation(t *testing.T) {
	timeouts := map[string]time.Duration{"implementation": 3600 * time.Second, "code-review": 900 * time.Second}
	for _, stage := range claudeSubSample.stages {
		t.Run(stage, func(t *testing.T) {
			inv, env := prepareSample(t, claudeSubSample, stage)

			if inv.Executable != env.executable || inv.WorkDir != sampleWorkDir || inv.Timeout != timeouts[stage] || !inv.HasStdin {
				t.Errorf("起動情報 = %q %q %v stdin=%v", inv.Executable, inv.WorkDir, inv.Timeout, inv.HasStdin)
			}
			// HOME は親環境から受け取らず、ラッパーが専用の値に固定する。
			if want := []string{"PATH", "CLAUDE_CODE_OAUTH_TOKEN"}; !slices.Equal(inv.EnvAllow, want) {
				t.Errorf("envAllow = %v; want %v", inv.EnvAllow, want)
			}
			if want := []string{"CLAUDE_CODE_OAUTH_TOKEN"}; !slices.Equal(inv.EnvRedact, want) {
				t.Errorf("envRedact = %v; want %v", inv.EnvRedact, want)
			}
		})
	}
}

func TestClaudeSubSamplesFixArguments(t *testing.T) {
	// 固定指示が求める読取用コマンドを明示する。CLAUDE_CODE_SUBPROCESS_ENV_SCRUB で権限モードが
	// default に変わり、読取専用の自動判定だけには頼れないため（REQ-0011-IT07）。
	readOnly := []string{
		"Bash(git rev-parse HEAD)", "Bash(git status)", "Bash(git status *)", "Bash(git log *)",
		"Bash(git show *)", "Bash(git diff *)", "Bash(grep *)", "Bash(cat *)", "Bash(ls)", "Bash(ls *)",
	}
	capability := map[string][]string{
		"implementation": slices.Concat([]string{
			claudeAssignment, claudeTmp,
			"--tools", "Read,Edit,Bash",
			"--allowedTools",
			"Edit(/**)",
			"Edit(/" + claudeTmp + "/**)",
			readOnly[0], "Bash(git branch --show-current)",
		}, readOnly[1:], []string{
			"Bash(go list ./...)",
			"Bash(go build ./...)",
			"Bash(CGO_ENABLED=0 go build ./...)",
			"Bash(go test -race ./...)",
			"Bash(golangci-lint config verify)",
			// 共有の一時領域の書込拒否でロックを作れないため、並行実行の確認を省く（REQ-0011-IT08）。
			"Bash(golangci-lint run --allow-parallel-runners ./...)",
		}),
		"code-review": slices.Concat(claudeReadOnlyArgv(), []string{"--allowedTools"}, readOnly),
	}
	for _, stage := range claudeSubSample.stages {
		t.Run(stage, func(t *testing.T) {
			inv, _ := prepareSample(t, claudeSubSample, stage)

			schemaAt := slices.Index(inv.Args, "--json-schema") + 1
			if schemaAt == 0 || schemaAt >= len(inv.Args) {
				t.Fatal("--json-schema がない")
			}
			assertResultSchema(t, inv.Args[schemaAt])

			want := slices.Concat([]string{
				"-p", "--safe-mode", "--restricted", "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`,
				"--disable-slash-commands", "--no-session-persistence", "--permission-mode", "dontAsk",
				"--permission-prompts", "none", "--output-format", "json", "--json-schema", inv.Args[schemaAt], "--add-dir",
			}, capability[stage], []string{"--model", "claude-opus-5-6", "--effort", "high", "--settings"})
			if len(inv.Args) != len(want)+1 || !slices.Equal(inv.Args[:len(want)], want) {
				t.Errorf("argv = %q;\nwant %q + [settings]", inv.Args, want)
			}
		})
	}
}

// assertResultSchema は定義に埋め込んだスキーマが、結果 v1 の正本と同じ内容であることを確認する。
func assertResultSchema(t *testing.T, embedded string) {
	t.Helper()

	canonical, err := os.ReadFile(filepath.Join(repoRoot, "examples/jobs/result-v1/result.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	if err := json.Unmarshal([]byte(embedded), &got); err != nil {
		t.Fatalf("--json-schema が JSON でない: %v", err)
	}
	if err := json.Unmarshal(canonical, &want); err != nil {
		t.Fatal(err)
	}
	assertNoDuplicateKeys(t, []byte(embedded))
	if !reflect.DeepEqual(got, want) {
		t.Error("--json-schema が結果 v1 の正本と一致しない")
	}
}

func TestClaudeSubSamplesFixSettings(t *testing.T) {
	for _, stage := range claudeSubSample.stages {
		t.Run(stage, func(t *testing.T) {
			inv, _ := prepareSample(t, claudeSubSample, stage)

			raw := []byte(inv.Args[len(inv.Args)-1])
			assertNoDuplicateKeys(t, raw)
			var got map[string]any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("--settings が JSON でない: %v", err)
			}
			if want := claudeSubSettings(stage); !reflect.DeepEqual(got, want) {
				t.Errorf("--settings = %v;\nwant %v", got, want)
			}
		})
	}
}

// claudeSubSettings は Bash（sandbox）と Read・Edit（permissions）の両方に保護先を適用した期待値。
func claudeSubSettings(stage string) map[string]any {
	denyRead := []any{
		"~", markerUserHome, markerRunnerHome, markerCodexSubHome, markerCodexSubCodexHome,
		claudeSubOutput, "/Library/Keychains", markerWorktrees,
	}
	denyWrite := []any{
		"~", markerGitCommonDir, claudeAssignment, claudeSubOutput,
		"/tmp", "/private/tmp", "/var/tmp", "/private/var/tmp",
	}
	env := claudeWritableSettings(nil)["env"]
	if stage == "code-review" {
		denyRead = append(denyRead, claudeTmp)
		denyWrite = append(denyWrite, markerWorktrees, claudeTmp)
		env = claudeReadOnlySettings()["env"]
	}
	sandbox := claudeSandbox(denyWrite, denyRead)
	// Worktree 群を塞いだうえで、起動時の割当 Worktree だけを読めるように戻す。設定ファイル以外から
	// 渡した "." は作業ディレクトリを指さないため、ラッパーが実パスを差し込む（REQ-0011-IT10）。
	sandbox["filesystem"].(map[string]any)["allowRead"] = []any{markerAssignedWorktree}
	return map[string]any{
		"env": env,
		"permissions": map[string]any{"deny": []any{
			"Read(~/**)", "Edit(~/**)",
			"Read(/" + markerUserHome + "/**)", "Edit(/" + markerUserHome + "/**)",
			"Read(/" + markerRunnerHome + "/**)", "Edit(/" + markerRunnerHome + "/**)",
			"Read(/" + markerCodexSubHome + "/**)", "Edit(/" + markerCodexSubHome + "/**)",
			"Read(/" + markerCodexSubCodexHome + "/**)", "Edit(/" + markerCodexSubCodexHome + "/**)",
			"Read(/" + claudeSubOutput + "/**)", "Edit(/" + claudeSubOutput + "/**)",
			"Edit(.git)", "Edit(.git/**)",
		}},
		"sandbox": sandbox,
	}
}

func TestClaudeSubSamplesStdinStatesResultContract(t *testing.T) {
	common := []string{
		claudeAssignment + "/assignment.json",
		"`checks`・`priorFindings` です。",
		"照合が一致した後に、Read ツールで作業ディレクトリの `AGENTS.md`",
		"`owner` が `caller` の検証は、このジョブの必須検証ではありません。",
		"SKILL の判定規則は、`owner` が `job` の検証だけに適用します。",
		"未登録であることだけを理由に `REVISE`・`ESCALATE` にしません。",
		"空文字列や空白だけにしません。",
		"`caller` の検証は必ず全件を含めます。",
		"`runId` は割当の `reservationId`",
		// 追跡ファイルへの書込拒否による終了コード 1 は、条件を満たす場合に限り成功とみなす（REQ-0011-IT08）。
		"`operation not permitted: /tmp/claude-<数字>/cwd-<英数字>`",
		"失敗を示す表示がこの追跡ファイルへの書込拒否の 1 行だけであり、必要な出力がそろっていることを確認できた場合に限り",
		"それ以外の非ゼロ終了、ほかの失敗表示がある場合、成功か失敗か判別できない場合は、成功として扱いません。",
		"`git rev-parse HEAD`・",
		"`cd`・`git -C`・`git --no-pager` などの前置きや `$?` などの展開を付けません",
	}
	review := []string{
		"`REVISE` には `blocking` が 1 件以上必要です。",
		"先頭の `./`、末尾の `/`",
		"ディレクトリを指す場合や、特定のファイルに結び付かない場合は `null` とします。",
		"同じ `id` の `continued` として返します。",
		"`resolvedFindingIds` に含め、その理由を `report` に書きます。",
		"レビューでは両方とも空文字列にします。",
	}
	implementation := []string{
		"`git branch --show-current`",
		"`golangci-lint run --allow-parallel-runners ./...`",
		"実装では常に `[]` です。",
		"`changeSummary` に変更しなかった理由を書き、`commitMessage` は空文字列にします。",
	}
	// 旧定義の報告形式を持ち込むと、登録待ちが ESCALATE と混同される。
	legacy := []string{"登録待ち", "工程 PASS を宣言しません", "未実施・呼出元へ", "CLI が読取専用と判定するコマンド", "`golangci-lint run ./...`"}

	for _, stage := range claudeSubSample.stages {
		t.Run(stage, func(t *testing.T) {
			inv, _ := prepareSample(t, claudeSubSample, stage)

			identity := []string{"`jobType` が `claude-sub-" + stage + "`", "`stage` は `" + stage + "`"}
			assertStdinPhrases(t, inv.Stdin, slices.Concat(common, identity), true)
			assertStdinPhrases(t, inv.Stdin, review, stage == "code-review")
			assertStdinPhrases(t, inv.Stdin, implementation, stage == "implementation")
			assertStdinPhrases(t, inv.Stdin, legacy, false)
		})
	}
}

// TestClaudeSubSampleContainsNoCredential は配布物に環境変数名だけがあり、値の形をした文字列がないことを確認する。
func TestClaudeSubSampleContainsNoCredential(t *testing.T) {
	raw := string(claudeSubSample.raw(t))

	for _, secret := range []string{"sk-ant-", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN="} {
		if strings.Contains(raw, secret) {
			t.Errorf("配布定義に %q がある", secret)
		}
	}
}
