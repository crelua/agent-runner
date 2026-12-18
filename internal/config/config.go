// Package config はサブコマンドの設定を環境変数から解決する。
package config

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
)

// Config は検証済みの起動設定を保持する。認証トークンを含むため、設定全体をログに渡さない。
type Config struct {
	// ListenAddr は待受に使うホストとポートの組み合わせ。
	ListenAddr string
	// DataDir は実行データを保存する絶対パス。
	DataDir string
	// ConfigPath はジョブ定義ファイルの絶対パス。
	ConfigPath string
	// Token はローカル HTTP 認証に使うトークン。
	Token string
}

// Load は起動設定を読み取り、無効な場合は該当する環境変数名だけをエラーとして返す。
// 呼び出し元は初期化時に一度呼び出し、解決した設定を値として渡す。
func Load() (Config, error) {
	listenAddr, err := resolveListenAddr()
	if err != nil {
		return Config{}, err
	}

	dataDir := os.Getenv("AGENT_RUNNER_DATA_DIR")
	if !filepath.IsAbs(dataDir) {
		return Config{}, errors.New("AGENT_RUNNER_DATA_DIR")
	}
	configPath := os.Getenv("AGENT_RUNNER_CONFIG")
	if !filepath.IsAbs(configPath) {
		return Config{}, errors.New("AGENT_RUNNER_CONFIG")
	}
	token, err := resolveToken()
	if err != nil {
		return Config{}, err
	}

	return Config{
		ListenAddr: listenAddr,
		DataDir:    dataDir,
		ConfigPath: configPath,
		Token:      token,
	}, nil
}

// LoadSubmitTarget はサーバー起動用のパスを要求せず、ループバックの投入先と認証トークンを解決する。
func LoadSubmitTarget() (addr, token string, err error) {
	addr, err = resolveListenAddr()
	if err != nil {
		return "", "", err
	}
	token, err = resolveToken()
	if err != nil {
		return "", "", err
	}
	return addr, token, nil
}

func resolveToken() (string, error) {
	token := os.Getenv("AGENT_RUNNER_TOKEN")
	if token == "" {
		return "", errors.New("AGENT_RUNNER_TOKEN")
	}
	return token, nil
}

func resolveListenAddr() (string, error) {
	const loopback = "127.0.0.1"
	if host, set := os.LookupEnv("AGENT_RUNNER_ADDR"); set && host != loopback {
		return "", errors.New("AGENT_RUNNER_ADDR")
	}

	port, err := strconv.ParseUint(os.Getenv("AGENT_RUNNER_PORT"), 10, 16)
	if err != nil || port == 0 {
		return "", errors.New("AGENT_RUNNER_PORT")
	}
	return net.JoinHostPort(loopback, strconv.FormatUint(port, 10)), nil
}
