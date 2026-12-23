package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/crelua/agent-runner/internal/jobdef"
)

type observation struct {
	Args  []string
	Stdin string
	Env   []string
	Dir   string
}

func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "runner-test-interpreter" {
		os.Exit(observeChild())
	}
	if len(os.Args) >= 3 && os.Args[1] == "runner-test-child" {
		os.Exit(runChild(os.Args[2:]))
	}
	os.Exit(m.Run())
}

func runChild(args []string) int {
	switch args[0] {
	case "redact":
		return runRedactionChild(args[1])
	case "observe":
		return observeChild()
	case "observe-diagnostics":
		if _, err := fmt.Fprint(os.Stderr, "diagnostic-child-output"); err != nil {
			return 94
		}
		return observeChild()
	case "exit":
		code, err := strconv.Atoi(args[1])
		if err != nil {
			return 90
		}
		return code
	case "signal":
		process, err := os.FindProcess(os.Getpid())
		if err != nil {
			return 99
		}
		if err := process.Kill(); err != nil {
			return 99
		}
		return 99
	case "output":
		size, err := strconv.Atoi(args[1])
		if err != nil {
			return 91
		}
		if _, err := os.Stdout.Write(bytes.Repeat([]byte("x"), size/2)); err != nil {
			return 92
		}
		if _, err := os.Stderr.Write(bytes.Repeat([]byte("y"), size-size/2)); err != nil {
			return 93
		}
		return 0
	case "block":
		if _, err := fmt.Fprint(os.Stdout, "ready"); err != nil {
			return 94
		}
		for {
			time.Sleep(time.Hour)
		}
	default:
		return 95
	}
}

func observeChild() int {
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		return 96
	}
	dir, err := os.Getwd()
	if err != nil {
		return 97
	}
	if err := json.NewEncoder(os.Stdout).Encode(observation{
		Args: os.Args, Stdin: string(input), Env: os.Environ(), Dir: dir,
	}); err != nil {
		return 98
	}
	return 0
}

type fixture struct {
	dataDir string
	baseDir string
	exe     string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := fixture{
		dataDir: filepath.Join(root, "data"),
		baseDir: filepath.Join(root, "work"),
		exe:     filepath.Join(root, "launch-alias"),
	}
	mustMkdir(t, f.baseDir)
	if err := os.Symlink(exe, f.exe); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f fixture) invocation(t *testing.T, args ...string) jobdef.Invocation {
	t.Helper()
	return f.prepare(t, map[string]any{
		"executable": f.exe, "baseDir": f.baseDir,
		"args":       append([]string{"runner-test-child"}, args...),
		"parameters": map[string]any{}, "envAllow": []string{}, "timeoutSeconds": 10,
	}, nil, "")
}

func (f fixture) interpreter(t *testing.T, allow []string) jobdef.Invocation {
	t.Helper()
	bin := filepath.Join(f.baseDir, "bin")
	mustMkdir(t, bin)
	if err := os.Symlink(f.exe, filepath.Join(bin, "runner-test-interpreter")); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(f.baseDir, "cli")
	if err := os.WriteFile(script, []byte("#!/usr/bin/env runner-test-interpreter\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("HOME", f.baseDir)
	return f.prepare(t, map[string]any{
		"executable": script, "baseDir": f.baseDir, "args": []string{},
		"parameters": map[string]any{}, "envAllow": allow, "timeoutSeconds": 10,
	}, nil, "")
}

func (f fixture) prepare(t *testing.T, job map[string]any, params map[string]string, dir string) jobdef.Invocation {
	t.Helper()
	data, err := json.Marshal(map[string]any{"jobs": map[string]any{"test": job}})
	if err != nil {
		t.Fatal(err)
	}
	set, err := jobdef.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	def, ok := set.Lookup("test")
	if !ok {
		t.Fatal("missing definition")
	}
	inv, err := def.Prepare(params, dir)
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

func (f fixture) log(t *testing.T, result Result) []byte {
	t.Helper()
	if result.LogRef == nil || *result.LogRef != "logs/1.log" {
		t.Fatalf("log reference = %v", result.LogRef)
	}
	data, err := os.ReadFile(filepath.Join(f.dataDir, filepath.FromSlash(*result.LogRef)))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func (f fixture) observation(t *testing.T, result Result) observation {
	t.Helper()
	requireSuccess(t, result)
	var got observation
	if err := json.Unmarshal(f.log(t, result), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func requireSuccess(t *testing.T, result Result) {
	t.Helper()
	if !result.Started || result.ExitCode == nil || *result.ExitCode != 0 || result.ErrorCode != "" {
		t.Fatalf("result = %+v", result)
	}
}

func requireEnv(t *testing.T, got, want []string) {
	t.Helper()
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("child env = %q, want %q", got, want)
	}
}

func mustMkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

func unsetEnv(t *testing.T, key string) {
	t.Helper()
	t.Setenv(key, "")
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
}

type testOutput struct {
	io.WriteCloser
	write    func([]byte) (int, error)
	closeErr error
	closed   bool
}

func (o *testOutput) Write(p []byte) (int, error) { return o.write(p) }

func (o *testOutput) Close() error {
	o.closed = true
	err := o.WriteCloser.Close()
	if err != nil {
		return err
	}
	return o.closeErr
}

func wrapLog(t *testing.T, output **testOutput, write func(io.Writer, []byte) (int, error), closeErr error) logOpener {
	t.Helper()
	return func(dataDir, id string) (io.WriteCloser, string, error) {
		file, ref, err := openLog(dataDir, id)
		if err != nil {
			return nil, "", err
		}
		wrapped := &testOutput{WriteCloser: file, closeErr: closeErr}
		wrapped.write = func(p []byte) (int, error) { return write(file, p) }
		*output = wrapped
		return wrapped, ref, nil
	}
}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	return ctx
}

type actionWriter struct {
	kind   string
	cancel context.CancelFunc
}

func (w actionWriter) Write(p []byte) (int, error) {
	if w.kind == "log_io" {
		return 0, errors.New("simulated write failure")
	}
	if w.kind == "canceled" {
		w.cancel()
	}
	return len(p), nil
}
