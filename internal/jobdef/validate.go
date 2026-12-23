package jobdef

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const maxTimeoutSeconds = 86400

var (
	// namePattern はパラメータ名と環境変数名に共通する ASCII 識別子の形式。
	namePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// placeholderPattern は {{name}} 形式のプレースホルダ。これ以外の波括弧は文字どおり扱う。
	placeholderPattern = regexp.MustCompile(`\{\{([A-Za-z_][A-Za-z0-9_]*)\}\}`)
)

// 子プロセスの起動時のコード読込やランナーの秘密を変えうる環境変数名。ASCII 大文字化して照合する。
var (
	forbiddenEnvPrefixes = []string{"AGENT_RUNNER_", "LD_", "DYLD_"}
	forbiddenEnvNames    = []string{
		"BASH_ENV", "ENV", "NODE_OPTIONS", "NODE_PATH", "PYTHONPATH", "PYTHONHOME",
		"RUBYOPT", "RUBYLIB", "PERL5OPT", "PERL5LIB",
	}
)

// parameter は1つの宣言済みパラメータ。free が真なら任意の文字列、偽なら values のいずれか。
type parameter struct {
	free   bool
	values []string
}

// argument は引数配列の1要素。param が空でなければ要素丸ごとを列挙値で置換する。
type argument struct {
	literal string
	param   string
}

// template は標準入力テンプレートを文字列片とプレースホルダの列に分解したもの。
// 展開は1回の走査で行い、置換後の値を再走査しない。
type template struct {
	segments []argument
}

func buildDefinition(jobType string, raw rawJob) (*Definition, error) {
	if !isAbsPath(raw.executable) {
		return nil, fieldError(jobType, fieldExecutable, "既存の実行可能な通常ファイルの絶対パスでない")
	}
	executable, err := resolveExecutable(raw.executable)
	if err != nil {
		return nil, fieldError(jobType, fieldExecutable, "既存の実行可能な通常ファイルの絶対パスでない")
	}
	if !isAbsPath(raw.baseDir) {
		return nil, fieldError(jobType, fieldBaseDir, "既存ディレクトリの絶対パスでない")
	}
	baseDir, err := resolveBaseDir(raw.baseDir)
	if err != nil {
		return nil, fieldError(jobType, fieldBaseDir, "既存ディレクトリの絶対パスでない")
	}

	params, err := buildParameters(raw.parameters)
	if err != nil {
		return nil, fieldError(jobType, fieldParameters, err.Error())
	}
	args, err := buildArgs(raw.args, params)
	if err != nil {
		return nil, fieldError(jobType, fieldArgs, err.Error())
	}
	var stdin *template
	if raw.stdinTemplate != nil {
		t, err := parseTemplate(*raw.stdinTemplate, params)
		if err != nil {
			return nil, fieldError(jobType, fieldStdinTemplate, err.Error())
		}
		stdin = &t
	}
	if err := validateEnvAllow(raw.envAllow); err != nil {
		return nil, fieldError(jobType, fieldEnvAllow, err.Error())
	}
	if err := validateEnvRedact(raw.envRedact, raw.envAllow); err != nil {
		return nil, fieldError(jobType, fieldEnvRedact, err.Error())
	}
	if raw.timeoutSeconds < 1 || raw.timeoutSeconds > maxTimeoutSeconds {
		return nil, fieldError(jobType, fieldTimeoutSeconds, "1 から 86400 の範囲外")
	}

	return &Definition{
		jobType:              jobType,
		configuredExecutable: raw.executable,
		executable:           executable,
		configuredBaseDir:    raw.baseDir,
		baseDir:              baseDir,
		args:                 args,
		stdin:                stdin,
		parameters:           params,
		envAllow:             slices.Clone(raw.envAllow),
		envRedact:            append([]string(nil), raw.envRedact...),
		timeout:              time.Duration(raw.timeoutSeconds) * time.Second,
		digest:               computeDigest(executable, baseDir, raw),
	}, nil
}

func isAbsPath(path string) bool {
	return !strings.ContainsRune(path, 0) && filepath.IsAbs(path)
}

// resolveEntity は path を字句上の簡約（filepath.Clean・filepath.Join）を経ずに解決し、
// OS がそのパスで参照する実体の絶対パスを返す。".." は直前の要素の実体（リンク先）に対して
// 適用されるため、字句上の親とは異なり得る。途中の要素が存在しない・ディレクトリでない場合は
// 失敗する。解決したパスが、OS が元のパスで参照する実体と同一であることも確認する。
// 返すエラーは OS エラーの内容を含めない。
func resolveEntity(path string) (string, fs.FileInfo, error) {
	want, err := os.Stat(path)
	if err != nil {
		return "", nil, errors.New("実体を解決できない")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", nil, errors.New("実体を解決できない")
	}
	got, err := os.Stat(resolved)
	if err != nil || !os.SameFile(want, got) {
		return "", nil, errors.New("解決した実体が一致しない")
	}
	return resolved, got, nil
}

// resolveExecutable は固定実行ファイルを実体へ解決し、通常ファイルであって runner の
// 実行ユーザーが実行できることを確認する。実行可否はモードビットではなく exec.LookPath
// （Unix では実効ユーザーでの実行アクセス判定）で判定する。
func resolveExecutable(path string) (string, error) {
	resolved, info, err := resolveEntity(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("通常ファイルでない")
	}
	if _, err := exec.LookPath(resolved); err != nil {
		return "", errors.New("実行できない")
	}
	return resolved, nil
}

// resolveBaseDir は基底ディレクトリを実体へ解決し、ディレクトリであることを確認する。
func resolveBaseDir(path string) (string, error) {
	resolved, info, err := resolveEntity(path)
	if err != nil || !info.IsDir() {
		return "", errors.New("ディレクトリでない")
	}
	return resolved, nil
}

func buildParameters(raw map[string][]string) (map[string]parameter, error) {
	params := make(map[string]parameter, len(raw))
	for name, values := range raw {
		if !namePattern.MatchString(name) {
			return nil, errors.New("パラメータ名の形式が不正")
		}
		if values == nil {
			params[name] = parameter{free: true}
			continue
		}
		if len(values) == 0 {
			return nil, errors.New("許可値の列挙が空")
		}
		if slices.ContainsFunc(values, containsNUL) {
			return nil, errors.New("許可値に NUL を含む")
		}
		params[name] = parameter{values: slices.Clone(values)}
	}
	return params, nil
}

// buildArgs は引数配列を検証する。可変の要素は列挙パラメータの単一プレースホルダに限り、
// その許可値はすべて空でなく先頭が '-' でないことを要求する（可変引数がオプションとして解釈される形を拒否する）。
func buildArgs(raw []string, params map[string]parameter) ([]argument, error) {
	args := make([]argument, len(raw))
	for i, arg := range raw {
		if containsNUL(arg) {
			return nil, errors.New("引数に NUL を含む")
		}
		matches := placeholderPattern.FindAllStringSubmatchIndex(arg, -1)
		if len(matches) == 0 {
			args[i] = argument{literal: arg}
			continue
		}
		if len(matches) != 1 || matches[0][0] != 0 || matches[0][1] != len(arg) {
			return nil, errors.New("プレースホルダは引数要素の全体に1つだけ置ける")
		}

		name := arg[matches[0][2]:matches[0][3]]
		param, ok := params[name]
		if !ok {
			return nil, errors.New("未宣言のパラメータを参照している")
		}
		if param.free {
			return nil, errors.New("自由文字列のパラメータは引数に置けない")
		}
		if slices.ContainsFunc(param.values, isOptionLike) {
			return nil, errors.New("引数に置く許可値が空または '-' で始まる")
		}
		args[i] = argument{param: name}
	}
	return args, nil
}

func isOptionLike(value string) bool {
	return value == "" || strings.HasPrefix(value, "-")
}

func containsNUL(s string) bool {
	return strings.ContainsRune(s, 0)
}

func parseTemplate(text string, params map[string]parameter) (template, error) {
	if containsNUL(text) {
		return template{}, errors.New("NUL を含む")
	}

	var t template
	last := 0
	for _, m := range placeholderPattern.FindAllStringSubmatchIndex(text, -1) {
		name := text[m[2]:m[3]]
		if _, ok := params[name]; !ok {
			return template{}, errors.New("未宣言のパラメータを参照している")
		}
		t.segments = append(t.segments, argument{literal: text[last:m[0]]}, argument{param: name})
		last = m[1]
	}
	t.segments = append(t.segments, argument{literal: text[last:]})
	return t, nil
}

// validateEnvAllow は名前の形式と禁止名を検証する。親環境での設定有無は判定に使わない。
func validateEnvAllow(names []string) error {
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		if !namePattern.MatchString(name) {
			return errors.New("環境変数名の形式が不正")
		}
		if isForbiddenEnv(name) {
			return errors.New("禁止された環境変数名を含む")
		}
		if _, dup := seen[name]; dup {
			return errors.New("環境変数名が重複している")
		}
		seen[name] = struct{}{}
	}
	return nil
}

// validateEnvRedact は検証済みの envAllow との完全一致と、名前の重複がないことを確認する。
func validateEnvRedact(names, allowed []string) error {
	if len(names) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(allowed))
	for _, name := range allowed {
		seen[name] = false
	}
	for _, name := range names {
		used, ok := seen[name]
		if !ok {
			return errors.New("envAllow にない環境変数名を含む")
		}
		if used {
			return errors.New("環境変数名が重複している")
		}
		seen[name] = true
	}
	return nil
}

// isForbiddenEnv は ASCII 識別子として検証済みの名前を大文字化して禁止名と照合する。
func isForbiddenEnv(name string) bool {
	upper := strings.ToUpper(name)
	if slices.Contains(forbiddenEnvNames, upper) {
		return true
	}
	return slices.ContainsFunc(forbiddenEnvPrefixes, func(prefix string) bool {
		return strings.HasPrefix(upper, prefix)
	})
}

// digestInput はダイジェスト計算用の正規化表現。encoding/json は map のキーを整列して出力するため、
// 定義ファイルのキー順・空白に依存しない。stdinTemplate の有無と自由文字列（null）を区別する。
// Executable は記載パス（子の起動名）、ResolvedExecutable はその実体のパス。
type digestInput struct {
	Executable         string              `json:"executable"`
	ResolvedExecutable string              `json:"resolvedExecutable"`
	BaseDir            string              `json:"baseDir"`
	Args               []string            `json:"args"`
	StdinTemplate      *string             `json:"stdinTemplate"`
	Parameters         map[string][]string `json:"parameters"`
	EnvAllow           []string            `json:"envAllow"`
	TimeoutSeconds     int                 `json:"timeoutSeconds"`
	// EnvRedact の省略と空配列では、既存のダイジェスト入力を維持する。
	EnvRedact []string `json:"envRedact,omitempty"`
}

func computeDigest(resolvedExecutable, baseDir string, raw rawJob) string {
	data, err := json.Marshal(digestInput{
		Executable:         raw.executable,
		ResolvedExecutable: resolvedExecutable,
		BaseDir:            baseDir,
		Args:               raw.args,
		StdinTemplate:      raw.stdinTemplate,
		Parameters:         raw.parameters,
		EnvAllow:           raw.envAllow,
		TimeoutSeconds:     raw.timeoutSeconds,
		EnvRedact:          raw.envRedact,
	})
	if err != nil {
		// 文字列・整数・それらの配列と map だけで構成されるため、失敗は起こりえない。
		panic("jobdef: ダイジェスト入力を符号化できない")
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
