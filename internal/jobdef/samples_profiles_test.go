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
	for _, s := range append(slices.Clone(cliSamples), codexSubSample) {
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
			if !slices.Contains(s.stages, stage) {
				continue
			}
			jobType := s.jobType(stage)
			want = append(want, stage+"@"+s.cli+"\t"+jobType)
			if s == codexSample || s == claudeSample {
				want = append(want, jobType+"\t"+jobType)
			}
			mustLookup(t, jobs, jobType)
		}
	}
	for _, stage := range []string{"implementation", "code-review"} {
		jobType := codexSubSample.jobType(stage)
		want = append(want, stage+"@codex-sub\t"+jobType)
		mustLookup(t, jobs, jobType)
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
	baseMarkers := 0
	for _, s := range append(slices.Clone(cliSamples), codexSubSample) {
		env.executable = filepath.Join(env.root, "bin", s.cli)
		if s != codexSample {
			if err := writeExecutable(env.executable); err != nil {
				t.Fatal(err)
			}
		}
		sub := substituteMarkers(t, data, s, env)
		if sub.executable != len(s.stages) {
			t.Fatalf("%s の executable マーカーは %d 件; want %d", s.cli, sub.executable, len(s.stages))
		}
		baseMarkers += sub.baseDir
		data = sub.data
	}
	if baseMarkers != 25 {
		t.Fatalf("baseDir マーカーは %d 件; want 25", baseMarkers)
	}

	config := filepath.Join(env.root, "profiles.json")
	if err := os.WriteFile(config, data, 0o600); err != nil {
		t.Fatal(err)
	}
	candidate := filepath.Join(env.root, "candidate")
	if err := profilegen.Generate(config, candidate); err != nil {
		t.Fatal(err)
	}
	if err := profilegen.Check(config, candidate); err != nil {
		t.Fatal(err)
	}
	return candidate
}
