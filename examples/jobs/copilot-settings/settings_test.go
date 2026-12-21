package copilotsettings

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"reflect"
	"testing"
)

func TestFilesystemPolicy(t *testing.T) {
	cases := []struct {
		template  string
		readonly  []string
		readwrite []string
		denyTmp   bool
	}{
		{"read-only", []string{"checkout", "slot/assignment", "trusted"}, []string{}, true},
		{"implementation", []string{"slot/assignment", "trusted"}, []string{"checkout", "slot/tmp"}, false},
		{"integration-test", []string{"checkout", "slot/assignment", "trusted"}, []string{"slot/tmp"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.template, func(t *testing.T) {
			root := t.TempDir()
			readOnly := underRoot(root, tc.readonly)
			readWrite := underRoot(root, tc.readwrite)
			denied := underRoot(root, []string{"cli-home", "copilot-home", "runner-private", "managed-settings"})
			if tc.denyTmp {
				denied = append(denied, filepath.Join(root, "slot", "tmp"))
			}

			var settings struct {
				Sandbox struct {
					UserPolicy struct {
						Filesystem map[string][]string
					}
				}
			}
			readSettings(t, tc.template, root, &settings)

			want := map[string][]string{"readonlyPaths": readOnly, "readwritePaths": readWrite, "deniedPaths": denied}
			if got := settings.Sandbox.UserPolicy.Filesystem; !reflect.DeepEqual(got, want) {
				t.Errorf("filesystem = %v, want %v", got, want)
			}
		})
	}
}

func TestSandboxRestrictions(t *testing.T) {
	for _, template := range []string{"read-only", "implementation", "integration-test"} {
		t.Run(template, func(t *testing.T) {
			var settings struct {
				Sandbox map[string]json.RawMessage
			}
			readSettings(t, template, t.TempDir(), &settings)

			assertSettings(t, settings.Sandbox, map[string]any{
				"enabled":                    true,
				"allowBypass":                false,
				"allowDevToolAccess":         false,
				"addCurrentWorkingDirectory": false,
				"auth":                       map[string]bool{"git": false, "gh": false},
				"userPolicy":                 nil, // 詳細は下で検証する。
			})
			var policy map[string]json.RawMessage
			if err := json.Unmarshal(settings.Sandbox["userPolicy"], &policy); err != nil {
				t.Fatalf("decode userPolicy: %v", err)
			}
			assertSettings(t, policy, map[string]any{
				"network":    map[string]bool{"allowOutbound": false, "allowLocalNetwork": false},
				"filesystem": nil, // パスは TestFilesystemPolicy で検証する。
			})
		})
	}
}

func TestGoEnvironment(t *testing.T) {
	for _, template := range []string{"read-only", "implementation", "integration-test"} {
		t.Run(template, func(t *testing.T) {
			root := t.TempDir()
			tmp := filepath.Join(root, "slot", "tmp")
			var settings map[string]json.RawMessage
			readSettings(t, template, root, &settings)

			envJSON, present := settings["env"]
			if template == "read-only" {
				if present {
					t.Error("read-only settings must omit env")
				}
				return
			}

			var env map[string]string
			if err := json.Unmarshal(envJSON, &env); err != nil {
				t.Fatalf("decode required env: %v", err)
			}
			want := map[string]string{
				"GOCACHE":             filepath.Join(tmp, "go-build"),
				"GOTMPDIR":            tmp,
				"GOLANGCI_LINT_CACHE": filepath.Join(tmp, "golangci-lint"),
				"GOMODCACHE":          filepath.Join(root, "trusted", "gomodcache"),
				"GOFLAGS":             "-mod=readonly",
				"GOPROXY":             "off",
				"GOTOOLCHAIN":         "local",
				"GOTELEMETRY":         "off",
			}
			if !maps.Equal(env, want) {
				t.Errorf("env = %v, want %v", env, want)
			}
		})
	}
}
