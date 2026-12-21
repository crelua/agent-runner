package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crelua/agent-runner/internal/jobdef"
)

const fixture = `{
  "version": 1,
  "agents": {
    "first": {"stages": {"review": BASE}},
    "other": {"stages": {"review": BASE, "check": CHECK_BASE}}
  },
  "profiles": {
    "fast": {"agent":"first","args":["--model","small","--effort","low"]},
    "deep": {"agent":"first","args":["--model","large","--effort","high"]},
    "alternate": {"agent":"other","args":["-m","other model"]}
  },
  "routes": {
    "review": {
      "default":"fast",
      "allow":{"fast":"first-review","deep":"deep-review","alternate":"other-review"},
      "legacy":{"old-review":"fast"}
    },
    "check": {"default":"alternate","allow":{"alternate":"other-check"}}
  }
}`

func runFixture(t *testing.T) (string, string, string) {
	t.Helper()
	root := t.TempDir()
	executable := filepath.Join(root, "cli")
	writeFixture(t, executable, "#!/bin/sh\nexit 0\n", 0o700)
	definition, err := json.Marshal(map[string]any{
		"executable": executable, "baseDir": root,
		"argsBefore": []string{"run", "literal $HOME"}, "argsAfter": []string{"-"},
		"envAllow": []string{"PATH", "HOME"}, "timeoutSeconds": 987,
		"stdinTemplate": "assignment.jobType = {{job_type}}\nissue: {{issue_number}}\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(root, "config.json")
	checkDefinition := strings.Replace(string(definition), `"run"`, `"check-only"`, 1)
	data := strings.NewReplacer("CHECK_BASE", checkDefinition, "BASE", string(definition)).Replace(fixture)
	writeFixture(t, config, data, 0o600)
	return config, root, executable
}

func writeFixture(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func readFixture(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func runOK(t *testing.T, args ...string) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := run(args, &out); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestGenerateAndCheck(t *testing.T) {
	config, root, _ := runFixture(t)
	candidate := filepath.Join(root, "candidate")
	second := filepath.Join(root, "second")
	runOK(t, "generate", "-config", config, "-dir", candidate)
	runOK(t, "generate", "-config", config, "-dir", second)
	runOK(t, "check", "-config", config, "-dir", candidate)

	for _, name := range []string{"jobs.json", "routes.tsv"} {
		a := readFixture(t, filepath.Join(candidate, name))
		b := readFixture(t, filepath.Join(second, name))
		if !bytes.Equal(a, b) {
			t.Errorf("%s の再生成結果が一致しない", name)
		}
	}
	want := "check\tother-check\ncheck@alternate\tother-check\nold-review\tfirst-review\n" +
		"review\tfirst-review\nreview@alternate\tother-review\nreview@deep\tdeep-review\nreview@fast\tfirst-review\n"
	if got := string(readFixture(t, filepath.Join(candidate, "routes.tsv"))); got != want {
		t.Errorf("routes.tsv = %q, want %q", got, want)
	}
	jobs := decodeJobs(t, readFixture(t, filepath.Join(candidate, "jobs.json")))
	for _, line := range strings.Split(strings.TrimSuffix(want, "\n"), "\n") {
		_, jobType, _ := strings.Cut(line, "\t")
		if _, exists := jobs[jobType]; !exists {
			t.Errorf("認可行の種別 %q がジョブ定義にない", jobType)
		}
	}
	if !bytes.Contains(jobs["other-check"], []byte(`"check-only"`)) {
		t.Error("check 工程が自身の固定 argv を使っていない")
	}
}

func TestGeneratedJobsPreserveStageContract(t *testing.T) {
	config, root, executable := runFixture(t)
	candidate := filepath.Join(root, "candidate")
	runOK(t, "generate", "-config", config, "-dir", candidate)
	jobs, err := jobdef.Load(filepath.Join(candidate, "jobs.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, model, effort string }{
		{"first-review", "small", "low"}, {"deep-review", "large", "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			def, ok := jobs.Lookup(tc.name)
			if !ok {
				t.Fatalf("種別 %q がない", tc.name)
			}
			issue := "815{{job_type}}"
			inv, err := def.Prepare(map[string]string{"issue_number": issue}, ".")
			if err != nil {
				t.Fatal(err)
			}

			wantArgs := []string{"run", "literal $HOME", "--model", tc.model, "--effort", tc.effort, "-"}
			if !reflect.DeepEqual(inv.Args, wantArgs) {
				t.Errorf("argv = %q, want %q", inv.Args, wantArgs)
			}
			wantStdin := "assignment.jobType = " + tc.name + "\nissue: " + issue + "\n"
			if !inv.HasStdin || inv.Stdin != wantStdin {
				t.Errorf("stdin = %q, want %q", inv.Stdin, wantStdin)
			}
			info, err := os.Stat(inv.Dir)
			if err != nil {
				t.Fatal(err)
			}
			base, err := os.Stat(root)
			if err != nil {
				t.Fatal(err)
			}
			if inv.Executable != executable || !os.SameFile(info, base) || inv.Timeout != 987*time.Second ||
				!reflect.DeepEqual(inv.EnvAllow, []string{"PATH", "HOME"}) {
				t.Errorf("共有工程の起動契約が異なる: %+v", inv)
			}
		})
	}
}

func TestProjectAgent(t *testing.T) {
	config, root, _ := runFixture(t)
	candidate := filepath.Join(root, "candidate")
	runOK(t, "generate", "-config", config, "-dir", candidate)
	full := decodeJobs(t, readFixture(t, filepath.Join(candidate, "jobs.json")))

	for _, tc := range []struct {
		agent string
		types []string
	}{
		{"first", []string{"first-review", "deep-review"}},
		{"other", []string{"other-check", "other-review"}},
	} {
		t.Run(tc.agent, func(t *testing.T) {
			projection := runOK(t, "generate", "-config", config, "-agent", tc.agent)
			got := decodeJobs(t, projection)
			want := make(map[string]json.RawMessage)
			for _, name := range tc.types {
				want[name] = full[name]
			}
			if !reflect.DeepEqual(got, want) {
				t.Error("agent 別投影が統合版の同名定義と一致しない")
			}
			file := filepath.Join(root, tc.agent+".json")
			writeFixture(t, file, string(projection), 0o600)
			runOK(t, "check", "-config", config, "-agent", tc.agent, "-file", file)
			writeFixture(t, file, string(projection)+"\n", 0o600)
			if err := run([]string{"check", "-config", config, "-agent", tc.agent, "-file", file}, &bytes.Buffer{}); err == nil {
				t.Error("投影の差分を拒否しなかった")
			}
		})
	}
}

func TestProjectionDoesNotRequireInstalledPaths(t *testing.T) {
	config, root, executable := runFixture(t)
	data := strings.ReplaceAll(string(readFixture(t, config)), executable, "/ABSOLUTE/PATH/TO/cli")
	writeFixture(t, config, data, 0o600)
	projection := runOK(t, "generate", "-config", config, "-agent", "first")
	if !bytes.Contains(projection, []byte("/ABSOLUTE/PATH/TO/cli")) {
		t.Error("配布サンプルのパスマーカーが保持されていない")
	}
	err := run([]string{"generate", "-config", config, "-dir", filepath.Join(root, "candidate")}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "executable") {
		t.Errorf("実行パスが存在しない配備候補の判定 = %v", err)
	}
}

func decodeJobs(t *testing.T, data []byte) map[string]json.RawMessage {
	t.Helper()
	var file struct{ Jobs map[string]json.RawMessage }
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	return file.Jobs
}

func TestGenerateRejectsInvalidConfigWithoutCandidate(t *testing.T) {
	for _, tc := range []struct{ name, from, to, reason string }{
		{"invalid route", `"default":"fast"`, `"default":"missing"`, "default"},
		{"unsafe env", `"HOME"`, `"BASH_ENV"`, "envAllow"},
		{"issue in argv", "literal $HOME", "{{issue_number}}", "args"},
		{"lost stdin argument", "issue: {{issue_number}}", "issue: fixed", "stdinTemplate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config, root, _ := runFixture(t)
			data := strings.ReplaceAll(string(readFixture(t, config)), tc.from, tc.to)
			writeFixture(t, config, data, 0o600)
			candidate := filepath.Join(root, "candidate")

			err := run([]string{"generate", "-config", config, "-dir", candidate}, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("拒否理由 = %v, want %q", err, tc.reason)
			}
			if _, err := os.Lstat(candidate); !os.IsNotExist(err) {
				t.Errorf("不正な設定で候補が存在する: %v", err)
			}
		})
	}
}

func TestGenerateRejectsExistingDestination(t *testing.T) {
	config, root, _ := runFixture(t)
	candidate := filepath.Join(root, "candidate")
	if err := os.Mkdir(candidate, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := run([]string{"generate", "-config", config, "-dir", candidate}, &bytes.Buffer{}); err == nil {
		t.Fatal("既存ディレクトリを受理した")
	}
	entries, err := os.ReadDir(candidate)
	if err != nil || len(entries) != 0 {
		t.Errorf("既存ディレクトリに変更がある: %v, %v", entries, err)
	}
	assertNoStagingDir(t, root)
}

func TestConcurrentGeneratePublishesOneCandidate(t *testing.T) {
	config, root, _ := runFixture(t)
	candidate := filepath.Join(root, "candidate")
	args := []string{"generate", "-config", config, "-dir", candidate}
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			results <- run(args, &bytes.Buffer{})
		}()
	}
	close(start)
	first, second := <-results, <-results
	if (first == nil) == (second == nil) {
		t.Fatalf("生成は一方のみ成功する必要がある: %v, %v", first, second)
	}
	runOK(t, "check", "-config", config, "-dir", candidate)
	assertNoStagingDir(t, root)
}

func assertNoStagingDir(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(entries, func(entry os.DirEntry) bool {
		return strings.HasPrefix(entry.Name(), ".profilegen-")
	}) {
		t.Error("一時ディレクトリが残っている")
	}
}

func TestCheckRejectsPairDrift(t *testing.T) {
	for _, name := range []string{"jobs.json", "routes.tsv"} {
		t.Run(name, func(t *testing.T) {
			config, root, _ := runFixture(t)
			candidate := filepath.Join(root, "candidate")
			runOK(t, "generate", "-config", config, "-dir", candidate)
			path := filepath.Join(candidate, name)
			data := append(readFixture(t, path), '\n')
			writeFixture(t, path, string(data), 0o600)

			err := run([]string{"check", "-config", config, "-dir", candidate}, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("差分のある %s の検出結果 = %v", name, err)
			}
			if !bytes.Equal(readFixture(t, path), data) {
				t.Errorf("照合で %s が変わった", name)
			}
		})
	}
}
