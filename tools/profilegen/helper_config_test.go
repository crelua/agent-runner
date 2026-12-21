package profilegen

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const stageDefinition = `{"executable":"/fixtures/cli","baseDir":"/fixtures/worktrees","argsBefore":["run"],"argsAfter":["-"],"envAllow":["PATH"],"timeoutSeconds":900,"stdinTemplate":"依頼 {{issue_number}}\n"}`

const configFixture = `{
  "version":1,
  "agents":{
    "alpha":{"stages":{"review":` + stageDefinition + `}},
    "beta":{"stages":{"review":` + stageDefinition + `}},
    "gamma":{"stages":{"verify":` + stageDefinition + `}}
  },
  "profiles":{
    "alpha-small":{"agent":"alpha","args":["--model","a-small","--effort","low"]},
    "beta-small":{"agent":"beta","args":["--model","b-small","--effort","medium"]},
    "gamma-small":{"agent":"gamma","args":["--model","g-small","--effort","high"]}
  },
  "routes":{
    "review":{"default":"beta-small","allow":{"alpha-small":"alpha-review","beta-small":"beta-review"},"legacy":{"old--review":"alpha-small"}},
    "verify":{"default":"gamma-small","allow":{"gamma-small":"gamma-verify"}}
  }
}`

func replaceConfig(t *testing.T, data, old, replacement string) string {
	t.Helper()
	if !strings.Contains(data, old) {
		t.Fatalf("フィクスチャに %q がない", old)
	}
	return strings.Replace(data, old, replacement, 1)
}

func expectInvalidConfig(t *testing.T, data, want string) {
	t.Helper()
	config, err := decodeConfig([]byte(data))
	if config != nil || err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("設定は %q を理由に拒否されるべき: 設定あり=%t, err=%v", want, config != nil, err)
	}
}

func writeConfigFixture(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "profiles.json")
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
