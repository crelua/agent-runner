package jobdef_test

import (
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// G04X: Codex CLI 7工程の定義（D07・D12）。期待値は計画の能力表からテスト側で独立に組み立てる。

// codexStage は Codex CLI の1工程の期待する固定権限。
type codexStage struct {
	stage   string
	timeout time.Duration
	// sandbox は exec --sandbox に渡すモード。実装・結合だけが workspace-write。
	sandbox string
}

var codexStages = []codexStage{
	{"pre-investigation", 900 * time.Second, "read-only"},
	{"implementation-planning", 900 * time.Second, "read-only"},
	{"plan-review", 900 * time.Second, "read-only"},
	{"implementation", 3600 * time.Second, "workspace-write"},
	{"code-review", 900 * time.Second, "read-only"},
	{"integration-test", 1800 * time.Second, "workspace-write"},
	{"security-audit", 900 * time.Second, "read-only"},
}

func (st codexStage) writable() bool { return st.sandbox == "workspace-write" }

func TestCodexSamplesCoverEachStageOnce(t *testing.T) {
	var got []string
	for _, st := range codexStages {
		got = append(got, st.stage)
	}

	if !slices.Equal(got, stages) {
		t.Errorf("期待表の工程 = %v; want %v", got, stages)
	}
}

// TestCodexSamplesPrepareFixedInvocation は、承認ポリシー never が exec より前（トップレベル）にあり、
// サンドボックスのモードが工程別の値で、最後が標準入力指定 "-" の固定 argv であることを確認する。
func TestCodexSamplesPrepareFixedInvocation(t *testing.T) {
	for _, st := range codexStages {
		t.Run(st.stage, func(t *testing.T) {
			inv, env := prepareSample(t, codexSample, st.stage)

			if inv.Executable != env.executable {
				t.Errorf("起動する実行ファイル = %q; want 置換した固定パス", inv.Executable)
			}
			if inv.Dir != filepath.Join(env.baseDir, sampleWorkDir) || inv.WorkDir != sampleWorkDir {
				t.Errorf("作業ディレクトリ = %q (%q); want 割当 Worktree", inv.Dir, inv.WorkDir)
			}
			if inv.Timeout != st.timeout {
				t.Errorf("timeout = %v; want %v", inv.Timeout, st.timeout)
			}
			if want := []string{"HOME", "CODEX_HOME", "PATH"}; !slices.Equal(inv.EnvAllow, want) {
				t.Errorf("envAllow = %v; want %v", inv.EnvAllow, want)
			}
			if len(inv.EnvRedact) != 0 {
				t.Errorf("envRedact = %v; want empty", inv.EnvRedact)
			}
			if !inv.HasStdin {
				t.Error("固定指示が標準入力で渡されない")
			}
			if want := []string{"--ask-for-approval", "never", "exec", "--sandbox", st.sandbox, "-m", "gpt-6.2-sol", "-c", "model_reasoning_effort=high", "-"}; !slices.Equal(inv.Args, want) {
				t.Errorf("argv = %q; want %q", inv.Args, want)
			}
		})
	}
}

func TestCodexSamplesStdinStatesSlotAndReportRules(t *testing.T) {
	common := []string{
		"全定義・全入口を通じて高々1件",
		"1件専有",
		"呼出元が当該実行の状態を初期化してから次件を許可する",
		"共有HOME/CODEX_HOMEの履歴・セッション・キャッシュ・自動再開状態",
		"ジョブはパスを受け取らず、状態を清掃しない",
		markerSlot + "/assignment/assignment.json",
		"判定: ESCALATE（未準備または対象不一致）",
		"`判定: ESCALATE`（依頼番号不正）",
		"外部通信・Web検索・GitHub認証/操作・Push",
		"ジョブから工程PASSや人間承認を宣言しない",
		"技術結果: 適合／工程状態: 未完了・登録引継ぎ",
	}
	writableOnly := []string{
		"固定一時ルートは " + markerSlot + "/tmp",
		"未準備・非空・専有や分離が確認できない場合",
	}
	readOnlyOnly := []string{"一時書込を付与しない"}

	for _, st := range codexStages {
		t.Run(st.stage, func(t *testing.T) {
			inv, _ := prepareSample(t, codexSample, st.stage)

			identity := []string{
				"工程: " + st.stage + "（Codex CLI 0.174.0）",
				"jobType が " + codexSample.jobType(st.stage) + "、",
			}
			assertStdinPhrases(t, inv.Stdin, slices.Concat(common, identity), true)
			assertStdinPhrases(t, inv.Stdin, writableOnly, st.writable())
			assertStdinPhrases(t, inv.Stdin, readOnlyOnly, !st.writable())
			// 読取工程には一時領域のパス自体を示さない。
			assertStdinPhrases(t, inv.Stdin, []string{markerSlot + "/tmp"}, st.writable())
		})
	}
}
