package launchd_test

import (
	"encoding/json"
	"os/exec"
	"reflect"
	"testing"
)

func TestLaunchAgentPlist(t *testing.T) {
	const plist = "com.example.agent-runner.plist"
	if output, err := exec.CommandContext(t.Context(), "/usr/bin/plutil", "-lint", plist).CombinedOutput(); err != nil {
		t.Fatalf("plutil -lint: %v (%s)", err, output)
	}
	output, err := exec.CommandContext(t.Context(), "/usr/bin/plutil", "-convert", "json", "-o", "-", plist).Output()
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(output, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"Label":            "com.example.agent-runner",
		"ProgramArguments": []any{"/ABSOLUTE/PATH/agent-runner/bin/agent-runner-serve.sh"},
		"EnvironmentVariables": map[string]any{
			"AGENT_RUNNER_ADDR":     "127.0.0.1",
			"AGENT_RUNNER_PORT":     "8080",
			"AGENT_RUNNER_DATA_DIR": "/ABSOLUTE/PATH/agent-runner/data",
			"AGENT_RUNNER_CONFIG":   "/ABSOLUTE/PATH/agent-runner/jobs.json",
		},
		"StandardOutPath":   "/ABSOLUTE/PATH/agent-runner/logs/stdout.log",
		"StandardErrorPath": "/ABSOLUTE/PATH/agent-runner/logs/stderr.log",
		"KeepAlive":         true,
		"ExitTimeOut":       float64(30),
		"Umask":             float64(63),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("plist の起動引数、非秘密環境、ログまたは停止設定が不一致")
	}
}

func TestWrapperRejectsExtendedACL(t *testing.T) {
	f := newLaunchFixture(t)
	writeFile(t, f.token, testToken+"\n", 0o600)
	command := exec.CommandContext(t.Context(), "/bin/chmod", "+a", "everyone allow read", f.token)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("テスト用 ACL の設定: %v (%s)", err, output)
	}
	requireRejected(t, f, "token path must have no ACL")
}
