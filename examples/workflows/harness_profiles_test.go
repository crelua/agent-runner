//go:build unix

package workflows_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crelua/agent-runner/internal/jobdef"
	"github.com/crelua/agent-runner/tools/profilegen"
)

const generatedIssue = "842"

type generatedCandidate struct {
	root     string
	routes   string
	jobs     *jobdef.Set
	issueDir string
}

func generateWorkflowCandidate(t *testing.T) generatedCandidate {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	worktrees := filepath.Join(root, "worktrees")
	issueDir := filepath.Join(worktrees, "issue-"+generatedIssue)
	if err := os.MkdirAll(issueDir, 0o700); err != nil {
		t.Fatal(err)
	}
	config := writeWorkflowProfiles(t, root, worktrees)

	dir := filepath.Join(root, "candidate")
	if err := profilegen.Generate(config, dir); err != nil {
		t.Fatalf("配布設定から候補を生成できない: %v", err)
	}
	jobs, err := jobdef.Load(filepath.Join(dir, "jobs.json"))
	if err != nil {
		t.Fatalf("同じ候補の jobs.json を読み込めない: %v", err)
	}
	return generatedCandidate{root: root, routes: filepath.Join(dir, "routes.tsv"), jobs: jobs, issueDir: issueDir}
}

func writeWorkflowProfiles(t *testing.T, root, worktrees string) string {
	t.Helper()
	data, err := os.ReadFile("../jobs/profiles.json")
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]string{"/ABSOLUTE/PATH/TO/WORKTREES": worktrees}
	for _, cli := range []string{"claude", "codex", "copilot", "claude-sub-exec", "codex-sub"} {
		executable := filepath.Join(root, cli)
		if err := os.WriteFile(executable, []byte("#!/bin/sh\nexit 99\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		paths["/ABSOLUTE/PATH/TO/"+cli] = executable
	}
	// Load/Prepare が実体を照合するパスに一時実体を与える。CLI は起動しないため、
	// テンプレート内の配備パスを実環境へ結び付ける必要はない。
	var replacements []string
	for marker, path := range paths {
		encoded, err := json.Marshal(path)
		if err != nil {
			t.Fatal(err)
		}
		replacements = append(replacements, `"`+marker+`"`, string(encoded))
	}
	config := filepath.Join(root, "profiles.json")
	configData := strings.NewReplacer(replacements...).Replace(string(data))
	if err := os.WriteFile(config, []byte(configData), 0o600); err != nil {
		t.Fatal(err)
	}
	return config
}

// requireCandidateInvocation は送信された値で、同じ生成候補の定義を実行直前の形まで展開する。
func requireCandidateInvocation(t *testing.T, candidate generatedCandidate, body []byte, wantType string) {
	t.Helper()
	var request struct {
		Type    string            `json:"type"`
		Params  map[string]string `json:"params"`
		WorkDir string            `json:"workDir"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatalf("投入要求を読めない: %v", err)
	}
	definition, ok := candidate.jobs.Lookup(request.Type)
	if !ok {
		t.Fatalf("送信された type %q が候補の jobs.json にない", request.Type)
	}
	inv, err := definition.Prepare(request.Params, request.WorkDir)
	if err != nil {
		t.Fatalf("送信された値で %q を展開できない: %v", request.Type, err)
	}
	cli, _, _ := strings.Cut(wantType, "-")
	if strings.HasPrefix(wantType, "claude-sub-") {
		cli = "claude-sub-exec"
	}
	if strings.HasPrefix(wantType, "codex-sub-") {
		cli = "codex-sub"
	}
	if want := filepath.Join(candidate.root, cli); inv.Executable != want {
		t.Errorf("実行ファイル = %q; want %q", inv.Executable, want)
	}
	if inv.Dir != candidate.issueDir {
		t.Errorf("作業ディレクトリ = %q; want %q", inv.Dir, candidate.issueDir)
	}
	wantIssue := "-----BEGIN ISSUE NUMBER-----\n" + generatedIssue + "\n-----END ISSUE NUMBER-----\n"
	if !inv.HasStdin || !strings.Contains(inv.Stdin, wantIssue) {
		t.Error("候補定義の stdin に、送信された Issue 番号が区切り線付きで展開されていない")
	}
}
