package jobdef_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/crelua/agent-runner/internal/jobdef"
)

// 配布サンプル（examples/jobs）を本物のパーサで検証するためのハーネス。
// 配布原文をバイト列のまま読み、executable・baseDir の値に置かれたパスマーカーだけを
// 一時実体のパスへ置換する。生成し直したフィクスチャや map への再符号化を経由しないため、
// 配布物の重複キー・未知項目・誤記をそのまま製品パーサへ渡せる。

// repoRoot はテスト実行時の作業ディレクトリ（internal/jobdef）からのリポジトリルート。
const repoRoot = "../.."

// 配布サンプルに記載されたパスマーカー。仕様（D05）で固定された値をテスト側で独立に持つ。
const (
	markerWorktrees = "/ABSOLUTE/PATH/TO/WORKTREES"
	markerSlot      = "/ABSOLUTE/PATH/TO/AGENT-RUNNER-SLOT"
	markerTrusted   = "/ABSOLUTE/PATH/TO/AGENT-RUNNER-TRUSTED"
)

// sampleIssue は Prepare に渡す依頼番号と、事前に作成する割当 Worktree 名。
const (
	sampleIssue   = "46"
	sampleWorkDir = "issue-46"
)

// stages は配布サンプルの全7工程。
var stages = []string{
	"pre-investigation",
	"implementation-planning",
	"plan-review",
	"implementation",
	"code-review",
	"integration-test",
	"security-audit",
}

// cliSample は1つの CLI の配布サンプルとその置換対象マーカーを表す。
type cliSample struct {
	cli        string
	file       string
	execMarker string
	// stages は当該サンプルが定義する工程。サブスクリプション用の定義は全工程を持たない。
	stages []string
}

var (
	claudeSample    = &cliSample{"claude", "examples/jobs/claude.json", "/ABSOLUTE/PATH/TO/claude", stages}
	codexSample     = &cliSample{"codex", "examples/jobs/codex.json", "/ABSOLUTE/PATH/TO/codex", stages}
	copilotSample   = &cliSample{"copilot", "examples/jobs/copilot.json", "/ABSOLUTE/PATH/TO/copilot", stages}
	claudeSubSample = &cliSample{
		"claude-sub", "examples/jobs/claude-sub.json", "/ABSOLUTE/PATH/TO/claude-sub-exec",
		[]string{"implementation", "code-review"},
	}
	cliSamples = []*cliSample{claudeSample, codexSample, copilotSample, claudeSubSample}
)

// jobType は工程に対応する当該 CLI の種別名を返す。
func (s *cliSample) jobType(stage string) string { return s.cli + "-" + stage }

// raw は配布サンプルの原文をバイト列のまま読む。
func (s *cliSample) raw(t *testing.T) []byte {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(repoRoot, s.file))
	if err != nil {
		t.Fatalf("配布サンプル %s を読めない: %v", s.file, err)
	}
	return data
}

// sampleEnv は置換先となる一時実体（固定実行ファイルのスタブと Worktree 群の基底）を表す。
type sampleEnv struct {
	root       string
	executable string
	baseDir    string
	// workDir は事前に作成した割当 Worktree（baseDir/issue-46）の絶対パス。
	workDir string
}

// newSampleEnv は root/bin/<cli>（実行権限付きスタブ）、root/worktrees/issue-46（割当 Worktree）、
// root/outside（基底外）を作成する。t.TempDir により終了時に削除される。
func newSampleEnv(t *testing.T, cli string) sampleEnv {
	t.Helper()

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal("一時ディレクトリを正規化できない")
	}
	env := sampleEnv{
		root:       root,
		executable: filepath.Join(root, "bin", cli),
		baseDir:    filepath.Join(root, "worktrees"),
	}
	env.workDir = filepath.Join(env.baseDir, sampleWorkDir)
	for _, dir := range []string{env.workDir, filepath.Join(root, "outside"), filepath.Join(root, "bin")} {
		mustMkdirAll(t, dir)
	}
	if err := writeExecutable(env.executable); err != nil {
		t.Fatal("一時実行ファイルを作成できない")
	}
	return env
}

// substitution は置換結果と、置換した executable・baseDir の件数を表す。
type substitution struct {
	data       []byte
	executable int
	baseDir    int
}

// substituteMarkers は "executable" / "baseDir" キーの値として JSON 文字列の全体に置かれた
// マーカーだけを、一時実体のパスを JSON 文字列として符号化した値へ置換する。
// 引数・標準入力テンプレート内のマーカー（--settings 内のエスケープされた文字列を含む）は、
// キーと値の組として現れないため置換されない。件数の妥当性は呼び出し側が判定する。
func substituteMarkers(t *testing.T, data []byte, s *cliSample, env sampleEnv) substitution {
	t.Helper()

	execPattern := markerValuePattern("executable", s.execMarker)
	basePattern := markerValuePattern("baseDir", markerWorktrees)
	out := substitution{
		executable: len(execPattern.FindAllIndex(data, -1)),
		baseDir:    len(basePattern.FindAllIndex(data, -1)),
	}
	out.data = execPattern.ReplaceAll(data, keyValueReplacement(t, "executable", env.executable))
	out.data = basePattern.ReplaceAll(out.data, keyValueReplacement(t, "baseDir", env.baseDir))
	return out
}

// markerValuePattern は `"key": "marker"` の形（コロン前後の空白は任意）に一致する。
func markerValuePattern(key, marker string) *regexp.Regexp {
	return regexp.MustCompile(`"` + regexp.QuoteMeta(key) + `"(\s*):(\s*)"` + regexp.QuoteMeta(marker) + `"`)
}

// keyValueReplacement は空白を保ったまま値だけを JSON 文字列として符号化したパスに差し替える
// 置換テンプレートを返す。パスに含まれる '$' がテンプレート展開されないようエスケープする。
func keyValueReplacement(t *testing.T, key, path string) []byte {
	t.Helper()

	encoded, err := json.Marshal(path)
	if err != nil {
		t.Fatal("一時パスを JSON 文字列に符号化できない")
	}
	escaped := bytes.ReplaceAll(encoded, []byte("$"), []byte("$$"))
	return append([]byte(`"`+key+`"${1}:${2}`), escaped...)
}

// mustSubstitute は定義数と同じ件数の executable・baseDir マーカーを置換できたことを確認する。
// 置換を元に戻すと原文と一致することも確認し、マーカー以外を変更していないことを保証する。
func mustSubstitute(t *testing.T, data []byte, s *cliSample, env sampleEnv) []byte {
	t.Helper()

	sub := substituteMarkers(t, data, s, env)
	if sub.executable != len(s.stages) || sub.baseDir != len(s.stages) {
		t.Fatalf("%s: 置換したマーカー数 executable=%d baseDir=%d; want %d ずつ",
			s.file, sub.executable, sub.baseDir, len(s.stages))
	}
	if !bytes.Equal(restoreMarkers(t, sub.data, s, env), data) {
		t.Fatalf("%s: 置換を戻した結果が原文と一致しない（マーカー以外が変化した）", s.file)
	}
	return sub.data
}

// restoreMarkers は substituteMarkers の逆変換を行う。
func restoreMarkers(t *testing.T, data []byte, s *cliSample, env sampleEnv) []byte {
	t.Helper()

	restored := data
	for _, r := range []struct{ key, path, marker string }{
		{"executable", env.executable, s.execMarker},
		{"baseDir", env.baseDir, markerWorktrees},
	} {
		encoded, err := json.Marshal(r.path)
		if err != nil {
			t.Fatal("一時パスを JSON 文字列に符号化できない")
		}
		pattern := regexp.MustCompile(`"` + r.key + `"(\s*):(\s*)` + regexp.QuoteMeta(string(encoded)))
		restored = pattern.ReplaceAll(restored, []byte(`"`+r.key+`"${1}:${2}"`+r.marker+`"`))
	}
	return restored
}

// parseSample は配布原文を置換して製品パーサで読み込む。
func parseSample(t *testing.T, s *cliSample, env sampleEnv) *jobdef.Set {
	t.Helper()

	set, err := jobdef.Parse(mustSubstitute(t, s.raw(t), s, env))
	if err != nil {
		t.Fatalf("%s: 配布サンプルが製品パーサに拒否された: %v", s.file, err)
	}
	return set
}

// prepareSample は配布サンプルの当該工程を、依頼番号と事前作成済みの割当 Worktree で展開する。
func prepareSample(t *testing.T, s *cliSample, stage string) (jobdef.Invocation, sampleEnv) {
	t.Helper()

	env := newSampleEnv(t, s.cli)
	def := mustLookup(t, parseSample(t, s, env), s.jobType(stage))
	inv, err := def.Prepare(map[string]string{"issue_number": sampleIssue}, sampleWorkDir)
	if err != nil {
		t.Fatalf("%s: 正規の入力で Prepare が失敗した: %v", s.jobType(stage), err)
	}
	return inv, env
}

// jobKeys は製品パーサを使わずに、jobs オブジェクト直下のキーを原文の出現順で返す。
// 重複キーもそのまま返すため、件数と重複の判定に使える。
func jobKeys(t *testing.T, data []byte) []string {
	t.Helper()

	dec := json.NewDecoder(bytes.NewReader(data))
	expectDelim(t, dec, '{')
	if key := nextToken(t, dec); key != "jobs" {
		t.Fatalf("最上位の先頭キー = %v; want jobs", key)
	}
	expectDelim(t, dec, '{')

	var keys []string
	for dec.More() {
		key, ok := nextToken(t, dec).(string)
		if !ok {
			t.Fatal("jobs のキーが文字列でない")
		}
		keys = append(keys, key)
		skipValue(t, dec)
	}
	return keys
}

// assertNoDuplicateKeys は JSON 文字列（--settings の値など）のどのオブジェクトにも
// 重複キーがないことを確認する。encoding/json の map デコードは重複を後勝ちで隠すため別途確認する。
func assertNoDuplicateKeys(t *testing.T, data []byte) {
	t.Helper()

	dec := json.NewDecoder(bytes.NewReader(data))
	if err := walkUnique(dec); err != nil {
		t.Errorf("JSON に重複キーまたは形式の誤りがある: %v", err)
		return
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		t.Error("JSON 値の後に余分なデータがある")
	}
}

func walkUnique(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	seen := make(map[string]bool)
	for dec.More() {
		if delim == '{' {
			keyTok, err := dec.Token()
			if err != nil {
				return err
			}
			key, _ := keyTok.(string)
			if seen[key] {
				return errors.New("重複キー " + key)
			}
			seen[key] = true
		}
		if err := walkUnique(dec); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}

func expectDelim(t *testing.T, dec *json.Decoder, want json.Delim) {
	t.Helper()

	if tok := nextToken(t, dec); tok != want {
		t.Fatalf("JSON の区切り = %v; want %v", tok, want)
	}
}

func nextToken(t *testing.T, dec *json.Decoder) json.Token {
	t.Helper()

	tok, err := dec.Token()
	if err != nil {
		t.Fatalf("JSON を読めない: %v", err)
	}
	return tok
}

func skipValue(t *testing.T, dec *json.Decoder) {
	t.Helper()

	var discard json.RawMessage
	if err := dec.Decode(&discard); err != nil {
		t.Fatalf("JSON の値を読み飛ばせない: %v", err)
	}
}
