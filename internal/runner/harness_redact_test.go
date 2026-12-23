package runner

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/crelua/agent-runner/internal/jobdef"
)

func testRedactingLog(saved *bytes.Buffer, values ...string) *redactingLog {
	env := make([]string, 0, len(values))
	names := make([]string, 0, len(values))
	for i, value := range values {
		name := fmt.Sprintf("T02_%d", i)
		env = append(env, name+"="+value)
		names = append(names, name)
	}
	return &redactingLog{dst: &cappedLog{dst: saved}, values: newRedactValues(env, names)}
}

func requireRedactedChunks(t *testing.T, values []string, want string, chunks ...string) {
	t.Helper()
	var saved bytes.Buffer
	log := testRedactingLog(&saved, values...)
	for _, chunk := range chunks {
		writeRedactionChunk(t, log, chunk)
	}
	log.finish()
	if got := saved.String(); got != want {
		t.Fatalf("分割 %q: 保存結果 = %q, want %q", chunks, got, want)
	}
}

func writeRedactionChunk(t *testing.T, log *redactingLog, chunk string) {
	t.Helper()
	if n, err := log.Write([]byte(chunk)); err != nil || n != len(chunk) {
		t.Fatalf("Write = %d, %v, want %d, nil", n, err, len(chunk))
	}
}

func (f fixture) redactInvocation(t *testing.T, args ...string) jobdef.Invocation {
	t.Helper()
	t.Setenv("T02_KEY", "synthetic=key")
	t.Setenv("T02_LONG", "synthetic=key-plus")
	return f.prepare(t, map[string]any{
		"executable": f.exe, "baseDir": f.baseDir,
		"args":       append([]string{"runner-test-child"}, args...),
		"parameters": map[string]any{}, "timeoutSeconds": 10,
		"envAllow":  []string{"T02_KEY", "T02_LONG"},
		"envRedact": []string{"T02_KEY", "T02_LONG"},
	}, nil, "")
}

func runRedactionChild(mode string) int {
	key := os.Getenv("T02_KEY")
	if key != "synthetic=key" || os.Getenv("T02_LONG") != "synthetic=key-plus" {
		return 90
	}
	if mode == "split" {
		if _, err := fmt.Fprint(os.Stdout, "ready:"+key[:5]); err != nil {
			return 91
		}
		if _, err := fmt.Fprint(os.Stderr, key[5:]+":done"); err != nil {
			return 92
		}
		return 0
	}

	// 1回の書込みで、保存可能な部分と終了まで判定できない末尾をパイプに渡す。
	if _, err := fmt.Fprint(os.Stdout, "ready:"+key[:5]+":"+key); err != nil {
		return 93
	}
	switch mode {
	case "nonzero":
		return 23
	case "block":
		time.Sleep(20 * time.Second)
	case "grandchild":
		return holdRedactionPipe()
	}
	return 0
}

func holdRedactionPipe() int {
	// 親テストが書込み端を閉じるまで cat が出力パイプを保持する。
	input := os.NewFile(3, "grandchild-lifetime")
	defer func() { _ = input.Close() }()
	cmd := exec.Command("/bin/cat")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = input, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return 94
	}
	if err := cmd.Process.Release(); err != nil {
		return 95
	}
	return 0
}

func redactionLifetimePipe(t *testing.T) *os.File {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = write.Close()
		_ = read.Close()
	})
	return read
}

func requireRedactedTail(t *testing.T, f fixture, result Result) {
	t.Helper()
	if got := string(f.log(t, result)); got != "ready:synth:[REDACTED]" || result.Truncated {
		t.Fatalf("ログ = %q, truncated = %v", got, result.Truncated)
	}
}
