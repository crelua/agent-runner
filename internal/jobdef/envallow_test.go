package jobdef_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/crelua/agent-runner/internal/jobdef"
)

func TestParseAcceptsNonSecretEnvNames(t *testing.T) {
	f := newFixture(t)
	tests := []struct {
		name  string
		names []any
	}{
		{"empty_list", []any{}},
		{"path_only", []any{"PATH"}},
		{"home_only", []any{"HOME"}},
		{"locale_and_tool", []any{"LANG", "LC_ALL", "TZ", "CLAUDE_CONFIG_DIR", "_private", "x1"}},
		{"prefix_lookalikes", []any{"AGENT_RUNNER", "AGENTRUNNER_X", "LD", "LDFLAGS", "DYLD", "ENVIRONMENT", "NODE_ENV", "BASH_ENV_X", "PYTHONPATH2"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			def := singleJob(t, f, func(j map[string]any) { j["envAllow"] = tt.names })

			got := def.EnvAllow()
			if len(got) != len(tt.names) {
				t.Fatalf("envAllow の件数が一致しない: %d", len(got))
			}
			for i, name := range tt.names {
				if got[i] != name {
					t.Errorf("envAllow[%d] が定義どおりでない", i)
				}
			}
		})
	}
}

func TestParseRejectsForbiddenEnvNames(t *testing.T) {
	f := newFixture(t)
	forbidden := []string{
		"AGENT_RUNNER_TOKEN", "agent_runner_token", "Agent_Runner_Token", "AGENT_RUNNER_", "AGENT_RUNNER_PORT",
		"LD_PRELOAD", "ld_preload", "LD_LIBRARY_PATH", "LD_",
		"DYLD_INSERT_LIBRARIES", "dyld_library_path", "DYLD_",
		"BASH_ENV", "bash_env", "ENV", "env", "Env",
		"NODE_OPTIONS", "node_options", "NODE_PATH",
		"PYTHONPATH", "PythonPath", "PYTHONHOME",
		"RUBYOPT", "RUBYLIB", "rubylib",
		"PERL5OPT", "PERL5LIB", "perl5lib",
	}

	for _, name := range forbidden {
		t.Run(name, func(t *testing.T) {
			set, err := jobdef.Parse(encode(t, map[string]any{
				"ok":  f.job(),
				"job": withEnv(f.job(), "PATH", name, "HOME"),
			}))

			if !errors.Is(err, jobdef.ErrInvalidDefinition) {
				t.Fatalf("禁止名が拒否されなかった: %v", err)
			}
			if set != nil {
				t.Error("禁止名を含む定義集合が返った")
			}
		})
	}
}

func TestParseRejectsForbiddenEnvNameRegardlessOfParentEnv(t *testing.T) {
	f := newFixture(t)
	const marker = "parent-env-marker-value"
	data := encode(t, map[string]any{"job": withEnv(f.job(), "LD_PRELOAD")})

	unsetEnv(t, "LD_PRELOAD")
	_, errUnset := jobdef.Parse(data)
	t.Setenv("LD_PRELOAD", marker)
	_, errSet := jobdef.Parse(data)

	if !errors.Is(errUnset, jobdef.ErrInvalidDefinition) {
		t.Error("親環境で未設定の禁止名が拒否されなかった")
	}
	if !errors.Is(errSet, jobdef.ErrInvalidDefinition) {
		t.Fatal("親環境で設定済みの禁止名が拒否されなかった")
	}
	if strings.Contains(errSet.Error(), marker) {
		t.Error("拒否時の診断に環境値が含まれた")
	}
}

func TestParseRejectsMalformedEnvNames(t *testing.T) {
	f := newFixture(t)
	malformed := []string{"", "1PATH", "A-B", "A B", "A=B", "PATH ", " PATH", "Ä", "Ａ", "A.B", "A\x00B", "A\nB"}

	for _, name := range malformed {
		t.Run(strings.ToValidUTF8(name, "?"), func(t *testing.T) {
			set, err := jobdef.Parse(encode(t, map[string]any{"job": withEnv(f.job(), name)}))

			if !errors.Is(err, jobdef.ErrInvalidDefinition) {
				t.Fatalf("不正な変数名が拒否されなかった: %v", err)
			}
			if set != nil {
				t.Error("不正な変数名を含む定義集合が返った")
			}
		})
	}
}

func TestParseRejectsDuplicateEnvNames(t *testing.T) {
	f := newFixture(t)

	_, err := jobdef.Parse(encode(t, map[string]any{"job": withEnv(f.job(), "PATH", "HOME", "PATH")}))

	if !errors.Is(err, jobdef.ErrInvalidDefinition) {
		t.Fatalf("重複した変数名が拒否されなかった: %v", err)
	}
}

func TestEnvAllowReturnsCopy(t *testing.T) {
	f := newFixture(t)
	def := singleJob(t, f, nil)

	got := def.EnvAllow()
	got[0] = "LD_PRELOAD"

	if def.EnvAllow()[0] != "PATH" {
		t.Error("返却した envAllow の変更が定義へ波及した")
	}
}

func withEnv(job map[string]any, names ...string) map[string]any {
	list := make([]any, len(names))
	for i, name := range names {
		list[i] = name
	}
	job["envAllow"] = list
	return job
}
