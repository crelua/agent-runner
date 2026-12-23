// Package jobdef は運用者が登録したジョブ定義を読み込んで検証し、
// HTTP 入力を固定実行ファイル・引数配列・標準入力・作業ディレクトリへ安全に展開する。
//
// 可変の値が引数配列へ入るのは、運用者が宣言した列挙値を要素丸ごと置換する場合に限る。
// 自由文字列は標準入力テンプレートにだけ展開し、本パッケージはシェルを経由する起動情報を作らない。
//
// 本パッケージが検証するのは、プレースホルダの位置、列挙値・自由文字列の配置、可変引数の
// 空値・オプション形の拒否といった定義の構造上の制約である。展開後の値を対象 CLI が
// どう解釈するか（シェル・インタープリタへのコード渡しや応答ファイル指定などの再解釈先に
// 当たらないか）は、定義を承認する運用者が確認する。
package jobdef

import (
	"errors"
	"os"
	"slices"
	"time"
)

// ErrInvalidDefinition は定義ファイル全体を起動時に拒否する原因を表す。
// 診断には種別名と項目名だけを含め、パラメータ値・環境値・ファイルパスを含めない。
var ErrInvalidDefinition = errors.New("jobdef: ジョブ定義が不正")

// ErrInvalidParams は投入パラメータの過不足・許可外の値・NUL を表す。
var ErrInvalidParams = errors.New("jobdef: パラメータが不正")

// ErrInvalidWorkDir は作業ディレクトリの指定が不正または基底ディレクトリ外であることを表す。
var ErrInvalidWorkDir = errors.New("jobdef: 作業ディレクトリが不正")

// ErrDefinitionUnavailable は読込後に固定実行ファイルまたは基底ディレクトリの実体が
// 定義と一致しなくなったことを表す。
var ErrDefinitionUnavailable = errors.New("jobdef: 定義の実体が利用できない")

// Set は検証済みのジョブ定義の集合を保持する。読込後は変更しないため並行利用できる。
type Set struct {
	jobs map[string]*Definition
}

// Lookup は種別名と完全一致する定義を返す。
func (s *Set) Lookup(jobType string) (*Definition, bool) {
	def, ok := s.jobs[jobType]
	return def, ok
}

// Definition は検証済みの1種別のジョブ定義を保持する。読込後は変更しない。
type Definition struct {
	jobType string
	// configuredExecutable は定義に記載された固定実行ファイルのパス（簡約しない）。
	// 実行前の再解決と、子の起動に使う起動名（Invocation.Executable）に使う。
	configuredExecutable string
	// executable は読込時に configuredExecutable を実体へ解決した絶対パス。
	executable string
	// configuredBaseDir は定義に記載された基底ディレクトリ（簡約しない）。実行前の再解決に使う。
	configuredBaseDir string
	// baseDir は読込時に configuredBaseDir を実体へ解決した絶対パス。
	baseDir    string
	args       []argument
	stdin      *template
	parameters map[string]parameter
	envAllow   []string
	envRedact  []string
	timeout    time.Duration
	digest     string
}

// Type は定義の種別名を返す。
func (d *Definition) Type() string { return d.jobType }

// Executable は読込時に実体へ解決した固定実行ファイルの絶対パスを返す。
// 子の起動には実体のパスではなく、記載パスを保持する Invocation.Executable を使う。
func (d *Definition) Executable() string { return d.executable }

// BaseDir は読込時に実体へ正規化した基底ディレクトリの絶対パスを返す。
func (d *Definition) BaseDir() string { return d.baseDir }

// EnvAllow は子プロセスへ引き継ぎを許可する検証済み環境変数名を定義順の複製で返す。
func (d *Definition) EnvAllow() []string { return slices.Clone(d.envAllow) }

// Timeout は実行の制限時間を返す。
func (d *Definition) Timeout() time.Duration { return d.timeout }

// Digest は正規化した当該ジョブ定義だけの SHA-256 を16進文字列で返す。
// 固定実行ファイルは記載パス（起動名）と実体へ解決したパスの両方、基底ディレクトリは
// 実体へ解決したパスで計算する。同じ実体へ向く別名への変更も、起動名が変わるため識別する。
// 他の定義の追加・変更では変化しない。
func (d *Definition) Digest() string { return d.digest }

// Load は定義ファイルを読み込み、全定義を検証する。1件でも不正なら全体を拒否する。
func Load(path string) (*Set, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		// OS エラーは絶対パスを含むため、分類だけを返す。
		return nil, fileError("定義ファイルを読み込めない")
	}
	return Parse(data)
}

// Parse は定義ファイルの内容を検証する。固定実行ファイルと基底ディレクトリの実体も確認する。
// 1件でも不正なら全体を拒否する。
func Parse(data []byte) (*Set, error) {
	raws, err := decodeFile(data)
	if err != nil {
		return nil, err
	}

	set := &Set{jobs: make(map[string]*Definition, len(raws))}
	for _, jobType := range sortedKeys(raws) {
		def, err := buildDefinition(jobType, raws[jobType])
		if err != nil {
			return nil, err
		}
		set.jobs[jobType] = def
	}
	return set, nil
}
