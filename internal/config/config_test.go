package config_test

import (
	"os"
	"testing"

	"github.com/crelua/agent-runner/internal/config"
)

func TestLoadAcceptsSettings(t *testing.T) {
	want := setValidEnv(t)
	tests := []struct {
		name     string
		host     string
		port     string
		wantAddr string
	}{
		{"missing_address", "", "8080", "127.0.0.1:8080"},
		{"explicit_loopback", "127.0.0.1", "8080", "127.0.0.1:8080"},
		{"port_minimum", "127.0.0.1", "1", "127.0.0.1:1"},
		{"port_maximum", "127.0.0.1", "65535", "127.0.0.1:65535"},
		{"port_leading_zeros", "127.0.0.1", "00080", "127.0.0.1:80"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("AGENT_RUNNER_ADDR", tt.host)
			if tt.host == "" {
				if err := os.Unsetenv("AGENT_RUNNER_ADDR"); err != nil {
					t.Fatal("AGENT_RUNNER_ADDR を解除できない")
				}
			}
			t.Setenv("AGENT_RUNNER_PORT", tt.port)

			got, err := config.Load()

			if err != nil {
				t.Fatal("有効な起動設定が拒否された")
			}
			if got.ListenAddr != tt.wantAddr {
				t.Errorf("待受先が %s に解決されなかった", tt.wantAddr)
			}
			if got.DataDir != want.DataDir || got.ConfigPath != want.ConfigPath {
				t.Error("絶対パスが入力どおりに解決されなかった")
			}
			if got.Token != want.Token {
				t.Error("認証トークンが入力どおりに解決されなかった")
			}
		})
	}
}

func TestLoadRejectsSettings(t *testing.T) {
	setValidEnv(t)
	tests := []struct {
		name  string
		key   string
		value string
		unset bool
	}{
		{"empty_address", "AGENT_RUNNER_ADDR", "", false},
		{"wildcard_address", "AGENT_RUNNER_ADDR", "0.0.0.0", false},
		{"external_address", "AGENT_RUNNER_ADDR", "192.0.2.10", false},
		{"other_ipv4_loopback", "AGENT_RUNNER_ADDR", "127.0.0.2", false},
		{"ipv6_loopback", "AGENT_RUNNER_ADDR", "::1", false},
		{"localhost_name", "AGENT_RUNNER_ADDR", "localhost", false},
		{"missing_port", "AGENT_RUNNER_PORT", "", true},
		{"empty_port", "AGENT_RUNNER_PORT", "", false},
		{"port_zero", "AGENT_RUNNER_PORT", "0", false},
		{"port_above_maximum", "AGENT_RUNNER_PORT", "65536", false},
		{"port_negative", "AGENT_RUNNER_PORT", "-1", false},
		{"port_nonnumeric", "AGENT_RUNNER_PORT", "invalid-test-value", false},
		{"missing_data_dir", "AGENT_RUNNER_DATA_DIR", "", true},
		{"empty_data_dir", "AGENT_RUNNER_DATA_DIR", "", false},
		{"relative_data_dir", "AGENT_RUNNER_DATA_DIR", "local data", false},
		{"missing_config", "AGENT_RUNNER_CONFIG", "", true},
		{"empty_config", "AGENT_RUNNER_CONFIG", "", false},
		{"relative_config", "AGENT_RUNNER_CONFIG", "jobs.json", false},
		{"missing_token", "AGENT_RUNNER_TOKEN", "", true},
		{"empty_token", "AGENT_RUNNER_TOKEN", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(tt.key, tt.value)
			if tt.unset {
				if err := os.Unsetenv(tt.key); err != nil {
					t.Fatalf("環境変数 %s を解除できない", tt.key)
				}
			}

			got, err := config.Load()

			if err == nil {
				t.Fatalf("%s の設定エラーが返らなかった", tt.key)
			}
			if err.Error() != tt.key {
				t.Errorf("設定エラーが項目名 %s だけを返さなかった", tt.key)
			}
			if got != (config.Config{}) {
				t.Error("設定エラーとともに設定値が返った")
			}
		})
	}
}

func TestLoadSubmitTargetAcceptsPortBoundariesWithoutServerPaths(t *testing.T) {
	t.Setenv("AGENT_RUNNER_ADDR", "127.0.0.1")
	t.Setenv("AGENT_RUNNER_DATA_DIR", "")
	t.Setenv("AGENT_RUNNER_CONFIG", "")
	t.Setenv("AGENT_RUNNER_TOKEN", "test-token")

	for _, port := range []string{"1", "65535"} {
		t.Run(port, func(t *testing.T) {
			t.Setenv("AGENT_RUNNER_PORT", port)

			addr, token, err := config.LoadSubmitTarget()

			if err != nil || addr != "127.0.0.1:"+port || token != "test-token" {
				t.Error("submit の接続設定を解決できない")
			}
		})
	}
}
