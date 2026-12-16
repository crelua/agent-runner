package config_test

import (
	"path/filepath"
	"testing"

	"github.com/crelua/agent-runner/internal/config"
)

func setValidEnv(t *testing.T) config.Config {
	t.Helper()

	dir := t.TempDir()
	cfg := config.Config{
		DataDir:    filepath.Join(dir, "runner data"),
		ConfigPath: filepath.Join(dir, "jobs.json"),
		Token:      "test-only-token",
	}

	t.Setenv("AGENT_RUNNER_ADDR", "127.0.0.1")
	t.Setenv("AGENT_RUNNER_PORT", "8080")
	t.Setenv("AGENT_RUNNER_DATA_DIR", cfg.DataDir)
	t.Setenv("AGENT_RUNNER_CONFIG", cfg.ConfigPath)
	t.Setenv("AGENT_RUNNER_TOKEN", cfg.Token)
	return cfg
}
