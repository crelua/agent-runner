package jobdef_test

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// G04C: Claude Code 7工程の定義（D06・D12）。期待値は計画の能力表からテスト側で独立に組み立てる。

const (
	claudeAssignment = markerSlot + "/assignment"
	claudeTmp        = markerSlot + "/tmp"
)

// claudeStage は Claude Code の1工程の期待する固定権限。
type claudeStage struct {
	stage   string
	timeout time.Duration
	// writable は一時領域（実装は割当 Worktree も）へ書き込める工程か。
	writable bool
	// argv は "--add-dir" の後から "--settings" の前までの工程別要素。
	argv []string
	// settings は "--settings" に渡す JSON の期待値。
	settings map[string]any
}

var claudeCommonPrefix = []string{
	"-p", "--bare", "--restricted", "--strict-mcp-config", "--disable-slash-commands",
	"--no-session-persistence", "--permission-mode", "dontAsk", "--permission-prompts", "none", "--add-dir",
}

var claudeStages = []claudeStage{
	{"pre-investigation", 900 * time.Second, false, claudeReadOnlyArgv(), claudeReadOnlySettings()},
	{"implementation-planning", 900 * time.Second, false, claudeReadOnlyArgv(), claudeReadOnlySettings()},
	{"plan-review", 900 * time.Second, false, append(claudeReadOnlyArgv(),
		"--allowedTools",
		"Bash(python3 -I "+markerTrusted+"/development-workflow/scripts/validate-plan.py "+claudeAssignment+"/plan.json)",
	), claudeReadOnlySettings()},
	{"implementation", 3600 * time.Second, true, []string{
		claudeAssignment, claudeTmp,
		"--tools", "Read,Edit,Bash",
		"--allowedTools",
		"Edit(/**)",
		"Edit(/" + claudeTmp + "/**)",
		"Bash(go list ./...)",
		"Bash(go build ./...)",
		"Bash(CGO_ENABLED=0 go build ./...)",
		"Bash(go test -race ./...)",
		"Bash(golangci-lint config verify)",
		"Bash(golangci-lint run ./...)",
	}, claudeWritableSettings([]any{claudeAssignment})},
	{"code-review", 900 * time.Second, false, claudeReadOnlyArgv(), claudeReadOnlySettings()},
	{"integration-test", 1800 * time.Second, true, []string{
		claudeAssignment, claudeTmp,
		"--tools", "Read,Edit,Bash",
		"--allowedTools",
		"Edit(/" + claudeTmp + "/**)",
		"Bash(go list ./...)",
		"Bash(go build ./...)",
		"Bash(CGO_ENABLED=0 go build ./...)",
		"Bash(go test -race ./...)",
		"Bash(golangci-lint run ./...)",
		"Bash(go test -race -overlay " + claudeTmp + "/overlay.json ./...)",
		"--disallowedTools", "Edit(/**)",
	}, claudeWritableSettings([]any{markerWorktrees, claudeAssignment})},
	{"security-audit", 900 * time.Second, false, claudeReadOnlyArgv(), claudeReadOnlySettings()},
}

// claudeReadOnlyArgv は読取工程の共通要素。Edit を持たず、Bash は読取専用判定のコマンドに限られる。
func claudeReadOnlyArgv() []string {
	return []string{claudeAssignment, "--tools", "Read,Bash"}
}

// claudeSandbox はサンドボックス設定の共通部分。ネットワーク許可先は空で、未サンドボックス実行を許さない。
func claudeSandbox(denyWrite, denyRead []any) map[string]any {
	return map[string]any{
		"enabled":                  true,
		"failIfUnavailable":        true,
		"allowUnsandboxedCommands": false,
		"autoAllowBashIfSandboxed": false,
		"network":                  map[string]any{"allowedDomains": []any{}},
		"filesystem":               map[string]any{"denyWrite": denyWrite, "denyRead": denyRead},
	}
}

// claudeReadOnlySettings は製品・割当資料への書込みを拒否し、HOME と一時領域を読ませない。
func claudeReadOnlySettings() map[string]any {
	return map[string]any{
		"env":     map[string]any{"CLAUDE_CODE_SUBPROCESS_ENV_SCRUB": "1"},
		"sandbox": claudeSandbox([]any{markerWorktrees, claudeAssignment}, []any{"~", claudeTmp}),
	}
}

// claudeWritableSettings はビルド・テストの一時物を一時領域に固定し、モジュール取得とツールチェーン切替を禁じる。
func claudeWritableSettings(denyWrite []any) map[string]any {
	return map[string]any{
		"env": map[string]any{
			"CLAUDE_CODE_SUBPROCESS_ENV_SCRUB": "1",
			"GOCACHE":                          claudeTmp + "/go-build",
			"GOTMPDIR":                         claudeTmp,
			"GOLANGCI_LINT_CACHE":              claudeTmp + "/golangci-lint",
			"GOMODCACHE":                       markerTrusted + "/gomodcache",
			"GOFLAGS":                          "-mod=readonly",
			"GOPROXY":                          "off",
			"GOTOOLCHAIN":                      "local",
			"GOTELEMETRY":                      "off",
			"BASH_DEFAULT_TIMEOUT_MS":          "600000",
			"BASH_MAX_TIMEOUT_MS":              "1200000",
		},
		"sandbox": claudeSandbox(denyWrite, []any{"~"}),
	}
}

func TestClaudeSamplesCoverEachStageOnce(t *testing.T) {
	var got []string
	for _, st := range claudeStages {
		got = append(got, st.stage)
	}

	if !slices.Equal(got, stages) {
		t.Errorf("期待表の工程 = %v; want %v", got, stages)
	}
}

func TestClaudeSamplesPrepareFixedInvocation(t *testing.T) {
	for _, st := range claudeStages {
		t.Run(st.stage, func(t *testing.T) {
			inv, env := prepareSample(t, claudeSample, st.stage)

			if inv.Executable != env.executable {
				t.Errorf("起動する実行ファイル = %q; want 置換した固定パス", inv.Executable)
			}
			if inv.Dir != filepath.Join(env.baseDir, sampleWorkDir) || inv.WorkDir != sampleWorkDir {
				t.Errorf("作業ディレクトリ = %q (%q); want 割当 Worktree", inv.Dir, inv.WorkDir)
			}
			if inv.Timeout != st.timeout {
				t.Errorf("timeout = %v; want %v", inv.Timeout, st.timeout)
			}
			if want := []string{"HOME", "PATH", "ANTHROPIC_API_KEY"}; !slices.Equal(inv.EnvAllow, want) {
				t.Errorf("envAllow = %v; want %v", inv.EnvAllow, want)
			}
			if want := []string{"ANTHROPIC_API_KEY"}; !slices.Equal(inv.EnvRedact, want) {
				t.Errorf("envRedact = %v; want %v", inv.EnvRedact, want)
			}
			if !inv.HasStdin {
				t.Error("固定指示が標準入力で渡されない")
			}
			assertClaudeArgv(t, inv.Args, st)
		})
	}
}

// assertClaudeArgv は固定 argv を共通前置・工程別要素・--settings に分けて照合する。
// --settings の JSON は意味（値・型・配列順）で比較し、重複キーがないことも確認する。
func assertClaudeArgv(t *testing.T, args []string, st claudeStage) {
	t.Helper()

	want := slices.Concat(claudeCommonPrefix, st.argv, []string{"--model", "claude-opus-5-5", "--effort", "high", "--settings"})
	if len(args) != len(want)+1 || !slices.Equal(args[:len(want)], want) {
		t.Fatalf("argv = %q;\nwant %q + [settings]", args, want)
	}

	raw := args[len(args)-1]
	assertNoDuplicateKeys(t, []byte(raw))
	var settings map[string]any
	if err := json.Unmarshal([]byte(raw), &settings); err != nil {
		t.Fatalf("--settings が JSON でない: %v", err)
	}
	if !reflect.DeepEqual(settings, st.settings) {
		t.Errorf("--settings = %v;\nwant %v", settings, st.settings)
	}
}

// TestClaudeSamplesBashOnlyWithFixedRules は、Bash の事前許可が工程別の固定コマンドだけであり、
// 任意 Bash・ワイルドカードを許す規則がないことを確認する（D06）。
func TestClaudeSamplesBashOnlyWithFixedRules(t *testing.T) {
	for _, st := range claudeStages {
		t.Run(st.stage, func(t *testing.T) {
			inv, _ := prepareSample(t, claudeSample, st.stage)

			for _, arg := range inv.Args {
				if !strings.HasPrefix(arg, "Bash") || arg == "Bash" {
					continue
				}
				if !strings.HasPrefix(arg, "Bash(") || strings.ContainsAny(arg, "*:") {
					t.Errorf("固定コマンド以外を許す Bash 規則: %q", arg)
				}
			}
		})
	}
}

func TestClaudeSamplesStdinStatesSlotAndReportRules(t *testing.T) {
	common := []string{
		"全定義・全入口を通じて高々1件",
		"証跡の受領・初期化・次件の許可は呼出元",
		claudeAssignment + "/assignment.json",
		"共有 HOME（Claude Code の会話履歴・セッション・キャッシュ・設定・認証）",
		"`判定: ESCALATE`（分離不明）",
		"`判定: ESCALATE`（依頼番号不正）",
		"ジョブ自身で後片付けをする",
		"外部通信、GitHub への認証・登録・コメント・Push",
		"未実施・呼出元へ",
		"工程 PASS を宣言しません",
		"技術結果: 適合／工程状態: 未完了・登録引継ぎ",
	}
	writableOnly := []string{
		"一時書込は専用一時領域 `" + claudeTmp + "` だけです",
		"`判定: ESCALATE`（一時領域非空・未準備）",
	}
	readOnlyOnly := []string{"このジョブには一時書込領域を割り当てていません。"}

	for _, st := range claudeStages {
		t.Run(st.stage, func(t *testing.T) {
			inv, _ := prepareSample(t, claudeSample, st.stage)

			identity := []string{
				"固定定義 " + claudeSample.jobType(st.stage) + "）",
				"`jobType` が `" + claudeSample.jobType(st.stage) + "`",
				"工程（" + st.stage + "）",
			}
			assertStdinPhrases(t, inv.Stdin, slices.Concat(common, identity), true)
			assertStdinPhrases(t, inv.Stdin, writableOnly, st.writable)
			assertStdinPhrases(t, inv.Stdin, readOnlyOnly, !st.writable)
		})
	}
}

// assertStdinPhrases は各定型句が固定指示に含まれる（want が偽なら含まれない）ことを確認する。
func assertStdinPhrases(t *testing.T, stdin string, phrases []string, want bool) {
	t.Helper()

	for _, phrase := range phrases {
		if strings.Contains(stdin, phrase) != want {
			t.Errorf("固定指示に %q を含む = %v; want %v", phrase, !want, want)
		}
	}
}
