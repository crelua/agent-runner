package jobdef

import (
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Invocation は検証済みの入力から展開した子プロセスの起動情報を表す。
type Invocation struct {
	// Executable はシェルを経由せず直接起動する固定実行ファイルの絶対パス。
	Executable string
	// Args は argv[0] を除く引数配列。各要素はそのまま1つの argv 要素になる。
	Args []string
	// Stdin は標準入力へ渡す展開済みテンプレート。HasStdin が偽なら標準入力は即 EOF とする。
	Stdin    string
	HasStdin bool
	// Dir は実体へ正規化した作業ディレクトリの絶対パス。
	Dir string
	// WorkDir は基底ディレクトリからの正規化済み相対パス（基底自身は "."）。
	// 投入時に保存し、起動直前に Prepare へ再度渡して境界を再検証する。
	WorkDir string
	// EnvAllow は子プロセスへ引き継ぎを許可する検証済み環境変数名。
	EnvAllow []string
	// Timeout は実行の制限時間。
	Timeout time.Duration
	// Digest は展開に使った定義のダイジェスト。
	Digest string
}

// Prepare は投入パラメータと作業ディレクトリを検証して起動情報へ展開する。
// workDir が空なら基底ディレクトリを使う。受付時と起動直前の双方で呼び出し、
// 固定実行ファイル・基底ディレクトリ・作業ディレクトリの実体を毎回確認する。
//
// 失敗時は ErrInvalidParams、ErrDefinitionUnavailable、ErrInvalidWorkDir のいずれかを返し、
// 診断に入力値・パスを含めない。
func (d *Definition) Prepare(params map[string]string, workDir string) (Invocation, error) {
	if !d.acceptsParams(params) {
		return Invocation{}, ErrInvalidParams
	}
	executable, err := resolveExecutable(d.configuredExecutable)
	if err != nil || executable != d.executable {
		return Invocation{}, ErrDefinitionUnavailable
	}
	baseDir, err := resolveBaseDir(d.configuredBaseDir)
	if err != nil || baseDir != d.baseDir {
		return Invocation{}, ErrDefinitionUnavailable
	}
	rel, dir, ok := resolveWorkDir(baseDir, workDir)
	if !ok {
		return Invocation{}, ErrInvalidWorkDir
	}

	inv := Invocation{
		Executable: d.executable,
		Args:       d.expandArgs(params),
		Dir:        dir,
		WorkDir:    rel,
		EnvAllow:   slices.Clone(d.envAllow),
		Timeout:    d.timeout,
		Digest:     d.digest,
	}
	if d.stdin != nil {
		inv.Stdin = d.stdin.expand(params)
		inv.HasStdin = true
	}
	return inv, nil
}

// acceptsParams は宣言済みの全パラメータが過不足なく、NUL を含まず、列挙値なら許可値と
// 完全一致することを確認する。
func (d *Definition) acceptsParams(params map[string]string) bool {
	if len(params) != len(d.parameters) {
		return false
	}
	for name, value := range params {
		param, ok := d.parameters[name]
		if !ok || containsNUL(value) {
			return false
		}
		if !param.free && !slices.Contains(param.values, value) {
			return false
		}
	}
	return true
}

func (d *Definition) expandArgs(params map[string]string) []string {
	args := make([]string, len(d.args))
	for i, arg := range d.args {
		if arg.param != "" {
			args[i] = params[arg.param]
		} else {
			args[i] = arg.literal
		}
	}
	return args
}

func (t *template) expand(params map[string]string) string {
	var b strings.Builder
	for _, s := range t.segments {
		if s.param != "" {
			b.WriteString(params[s.param])
		} else {
			b.WriteString(s.literal)
		}
	}
	return b.String()
}

// resolveWorkDir は基底相対の作業ディレクトリを実体へ解決し、解決後のパスが基底自身または
// その配下であることを要素単位で確認する。入力は簡約せずに基底へ連結して解決するため、
// シンボリックリンクの後の ".." はリンク先の親を指し、途中の要素が存在しない・ディレクトリで
// ない入力は拒否される。文字列の前方一致では兄弟（例: base と base2）を誤って許可するため
// 使わない。返す相対パスはシンボリックリンクと ".." を含まない。
func resolveWorkDir(baseDir, workDir string) (rel, dir string, ok bool) {
	if workDir == "" {
		workDir = "."
	}
	if containsNUL(workDir) || filepath.IsAbs(workDir) {
		return "", "", false
	}

	// filepath.Join は連結時に ".." を字句上で簡約するため使わない。
	resolved, info, err := resolveEntity(baseDir + string(filepath.Separator) + workDir)
	if err != nil || !info.IsDir() {
		return "", "", false
	}

	rel, err = filepath.Rel(baseDir, resolved)
	if err != nil || !filepath.IsLocal(rel) {
		return "", "", false
	}
	return rel, resolved, true
}
