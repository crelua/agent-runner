//go:build darwin || linux

package launchd_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testToken = "0123456789aBcDeF0123456789aBcDeF0123456789aBcDeF0123456789aBcDeF"

// launchFixture はシェル本体の固定パスをテスト専用ディレクトリへ移す。
type launchFixture struct {
	wrapper, token, observation string
}

func newLaunchFixture(t *testing.T) launchFixture {
	t.Helper()

	dir := t.TempDir()
	private := filepath.Join(dir, "private path")
	if err := os.Mkdir(private, 0o700); err != nil {
		t.Fatal(err)
	}
	f := launchFixture{
		wrapper:     filepath.Join(dir, "wrapper"),
		token:       filepath.Join(private, "token"),
		observation: filepath.Join(dir, "observation"),
	}
	runner := filepath.Join(dir, "runner stub")
	const stub = `#!/bin/sh
printf '%s\n' "$$" "$AGENT_RUNNER_TOKEN" "$AGENT_RUNNER_ADDR" "$AGENT_RUNNER_PORT" \
    "$AGENT_RUNNER_DATA_DIR" "$AGENT_RUNNER_CONFIG" "$#" "$@" >> "$OBSERVATION"
`
	writeFile(t, runner, stub, 0o700)

	body, err := os.ReadFile("agent-runner-serve.sh")
	if err != nil {
		t.Fatal(err)
	}
	replacer := strings.NewReplacer(
		"'/ABSOLUTE/PATH/agent-runner/private/token'", shellLiteral(f.token),
		"'/ABSOLUTE/PATH/agent-runner/bin/agent-runner'", shellLiteral(runner),
	)
	writeFile(t, f.wrapper, replacer.Replace(string(body)), 0o700)
	return f
}

func shellLiteral(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func writeFile(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func (f launchFixture) command(t *testing.T) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, f.wrapper)
	cmd.Env = []string{
		"AGENT_RUNNER_TOKEN=inherited-token-must-be-replaced",
		"AGENT_RUNNER_ADDR=127.0.0.1",
		"AGENT_RUNNER_PORT=8080",
		"AGENT_RUNNER_DATA_DIR=/test/data",
		"AGENT_RUNNER_CONFIG=/test/jobs.json",
		"OBSERVATION=" + f.observation,
	}
	return cmd
}

func requireRejected(t *testing.T, f launchFixture, reason string) {
	t.Helper()

	output, err := f.command(t).CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || string(output) != "agent-runner launch: "+reason+"\n" {
		t.Fatalf("起動拒否の終了コードまたは固定エラーメッセージが不一致: err=%v", err)
	}
	if _, err := os.Stat(f.observation); !os.IsNotExist(err) {
		t.Fatalf("起動記録にアクセスできたか、想定外のエラーが発生: %v", err)
	}
}
