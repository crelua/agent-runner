// Package profilegen は管理者が編集するプロファイル設定を読み込み、検証する。
package profilegen

import (
	"errors"
	"os"
)

// Config は検証済みの JSON v1 設定を表す。
type Config struct {
	Version  int
	Agents   map[string]Agent
	Profiles map[string]Profile
	Routes   map[string]Route
}

// Agent は CLI の工程別実行定義を保持する。
type Agent struct {
	Stages map[string]Stage
}

// Stage は同一 CLI の複数プロファイルが共有する工程定義を表す。
type Stage struct {
	Executable     string
	BaseDir        string
	ArgsBefore     []string
	ArgsAfter      []string
	EnvAllow       []string
	EnvRedact      []string
	TimeoutSeconds int
	StdinTemplate  string
}

// Profile は CLI の参照と挿入する固定 argv 片を表す。
type Profile struct {
	Agent string
	Args  []string
}

// Route は工程の既定、許可プロファイルと具体 type、および旧名を保持する。
type Route struct {
	Default string
	Allow   map[string]string
	// Legacy は旧 selector から同じ工程の許可プロファイルへの参照。
	Legacy map[string]string
}

// LoadConfig は管理者の設定ファイルを読み込み、検証済みの設定を返す。
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("プロファイル設定ファイルを読み込めない")
	}
	return decodeConfig(data)
}
