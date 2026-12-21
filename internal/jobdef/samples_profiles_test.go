package jobdef_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crelua/agent-runner/internal/jobdef"
	"github.com/crelua/agent-runner/tools/profilegen"
)

const sampleProfiles = repoRoot + "/examples/jobs/profiles.json"

// TestSampleProfileProjections は既存パスの配布物と公式設定の投影がバイト単位で一致することを確認する。
func TestSampleProfileProjections(t *testing.T) {
	for _, s := range cliSamples {
		t.Run(s.cli, func(t *testing.T) {
			if err := profilegen.CheckProjection(sampleProfiles, s.cli, filepath.Join(repoRoot, s.file)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestSampleProfileRoutes は全工程の既定、許可済み上書き、旧ラベルの selector を照合する。
func TestSampleProfileRoutes(t *testing.T) {
	candidate := generateSampleProfiles(t)
	data, err := os.ReadFile(filepath.Join(candidate, "routes.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := jobdef.Load(filepath.Join(candidate, "jobs.json"))
	if err != nil {
		t.Fatal(err)
	}

	var want []string
	for _, stage := range stages {
		defaultCLI := codexSample
		if stage == "plan-review" || stage == "code-review" {
			defaultCLI = claudeSample
		}
		want = append(want, stage+"\t"+defaultCLI.jobType(stage))
		for _, s := range cliSamples {
			jobType := s.jobType(stage)
			want = append(want, stage+"@"+s.cli+"\t"+jobType, jobType+"\t"+jobType)
			mustLookup(t, jobs, jobType)
		}
	}
	slices.Sort(want)
	if string(data) != strings.Join(want, "\n")+"\n" {
		t.Errorf("公式設定の routes.tsv が期待する既定・上書き・旧 selector と一致しない: %q", data)
	}
}

func generateSampleProfiles(t *testing.T) string {
	t.Helper()

	data, err := os.ReadFile(sampleProfiles)
	if err != nil {
		t.Fatal(err)
	}
	env := newSampleEnv(t, "codex")
	claude := filepath.Join(filepath.Dir(env.executable), "claude")
	if err := writeExecutable(claude); err != nil {
		t.Fatal(err)
	}
	data = substituteMarkers(t, data, codexSample, env).data
	env.executable = claude
	data = substituteMarkers(t, data, claudeSample, env).data

	config := filepath.Join(env.root, "profiles.json")
	if err := os.WriteFile(config, data, 0o600); err != nil {
		t.Fatal(err)
	}
	candidate := filepath.Join(env.root, "candidate")
	if err := profilegen.Generate(config, candidate); err != nil {
		t.Fatal(err)
	}
	return candidate
}
