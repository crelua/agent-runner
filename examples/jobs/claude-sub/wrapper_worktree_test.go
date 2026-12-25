//go:build darwin || linux

package claudesub_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crelua/agent-runner/internal/runner"
)

// REQ-0011-IT10: ラッパーが割当 Worktree の実パスを --settings の差込位置1か所だけに入れ、
// 作業ディレクトリが割当 Worktree でない場合や差込位置が1か所でない場合は CLI を起動しないことを確認する。

// assignedWorktreeMarker は定義の sandbox.filesystem.allowRead に置く差込位置。製品側の定数を参照せず独立に持つ。
const assignedWorktreeMarker = "@AGENT-RUNNER-ASSIGNED-WORKTREE@"

const notAssigned = "claude-sub launch: working directory is not an assigned worktree\n"

// withAssignedWorktree は、--settings の値にある差込位置だけを dir に置き換えた期待値を返す。
func withAssignedWorktree(t *testing.T, args []string, dir string) []string {
	t.Helper()
	at := slices.Index(args, "--settings") + 1
	if at == 0 || at >= len(args) || strings.Count(args[at], assignedWorktreeMarker) != 1 {
		t.Fatalf("定義の --settings に差込位置が1か所ない")
	}
	want := slices.Clone(args)
	want[at] = strings.Replace(args[at], assignedWorktreeMarker, dir, 1)
	return want
}

// runWrapper は runner を介さずにラッパーを dir で起動し、終了コードと stderr を返す。
func runWrapper(t *testing.T, wrapper, dir string, args []string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, wrapper, args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "CLAUDE_CODE_OAUTH_TOKEN=" + oauthToken}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, stderr.String()
	case errors.As(err, &exit):
		return exit.ExitCode(), stderr.String()
	default:
		t.Fatal(err)
		return -1, ""
	}
}

func TestWrapperPlacesAssignedWorktreeInSettings(t *testing.T) {
	for _, jobType := range claudeSubTypes {
		t.Run(jobType, func(t *testing.T) {
			f := newFixture(t)
			setCredentials(t, oauthToken)
			inv := f.prepare(t, jobType)

			result := f.execute(t, jobType)

			if result.ErrorCode != "" {
				t.Fatalf("実行結果 = %+v", result)
			}
			got := f.observation(t).Args[1:]
			if !slices.Equal(got, withAssignedWorktree(t, inv.Args, f.worktree())) {
				t.Fatalf("CLI の引数 = %q; want 差込位置だけを割当 Worktree に置換", got)
			}
			var settings struct {
				Sandbox struct {
					Filesystem struct {
						AllowRead []string `json:"allowRead"`
						DenyRead  []string `json:"denyRead"`
					} `json:"filesystem"`
				} `json:"sandbox"`
			}
			if err := json.Unmarshal([]byte(got[slices.Index(got, "--settings")+1]), &settings); err != nil {
				t.Fatalf("置換後の --settings が JSON でない: %v", err)
			}
			if fs := settings.Sandbox.Filesystem; !slices.Equal(fs.AllowRead, []string{f.worktree()}) || !slices.Contains(fs.DenyRead, f.worktrees()) {
				t.Errorf("allowRead = %q, denyRead = %q; want 割当 Worktree の1件だけを Worktree 群の拒否から戻す", fs.AllowRead, fs.DenyRead)
			}
		})
	}
}

// TestWrapperKeepsOtherArgumentsByteForByte は、差込位置以外の引数を空文字列・改行・展開文字を含めて変えないことを確認する。
func TestWrapperKeepsOtherArgumentsByteForByte(t *testing.T) {
	f := newFixture(t)
	args := []string{
		"", " ", "x\n", "\n", "*", "-e", "-n", `\`, "$HOME", "`id`", "a b", "--settings=" + "plain",
		"--settings", `{"sandbox":{"filesystem":{"allowRead":["` + assignedWorktreeMarker + `"]}}}`, "--settings", "tail\n",
	}

	code, stderr := runWrapper(t, f.wrapper, f.worktree(), args)

	if code != 0 || stderr != "stand-in diagnostic: "+oauthToken+"\n" {
		t.Fatalf("終了コード %d, stderr %q; want CLI まで到達", code, stderr)
	}
	if got := f.observation(t).Args[1:]; !slices.Equal(got, withAssignedWorktree(t, args, f.worktree())) {
		t.Errorf("CLI の引数 = %q;\nwant %q", got, withAssignedWorktree(t, args, f.worktree()))
	}
}

func TestWrapperRefusesUnassignedWorkingDirectory(t *testing.T) {
	tests := []struct {
		name string
		dir  func(t *testing.T, f *fixture) string
	}{
		{"worktrees-root", func(_ *testing.T, f *fixture) string { return f.worktrees() }},
		{"zero", func(t *testing.T, f *fixture) string { return f.mkdir(t, "issue-0") }},
		{"leading-zero", func(t *testing.T, f *fixture) string { return f.mkdir(t, "issue-0141") }},
		{"no-number", func(t *testing.T, f *fixture) string { return f.mkdir(t, "issue-") }},
		{"non-digit", func(t *testing.T, f *fixture) string { return f.mkdir(t, "issue-14a") }},
		{"negative", func(t *testing.T, f *fixture) string { return f.mkdir(t, "issue--1") }},
		{"other-name", func(t *testing.T, f *fixture) string { return f.mkdir(t, "pr-141") }},
		{"prefix-only", func(t *testing.T, f *fixture) string { return f.mkdir(t, "xissue-141") }},
		{"nested", func(t *testing.T, f *fixture) string { return f.mkdir(t, workDir+"/calc") }},
		{"outside", func(_ *testing.T, f *fixture) string { return f.root }},
		{"sibling-root", func(t *testing.T, f *fixture) string {
			// 文字列の前方一致では通ってしまう兄弟ディレクトリ。
			dir := filepath.Join(f.root, "worktrees2", workDir)
			mustDo(t, os.MkdirAll(dir, 0o700))
			return dir
		}},
		{"link-to-outside", func(t *testing.T, f *fixture) string {
			link := filepath.Join(f.worktrees(), "issue-9")
			mustDo(t, os.Symlink(t.TempDir(), link))
			return link
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			dir := tt.dir(t, f)

			code, stderr := runWrapper(t, f.wrapper, dir, f.prepare(t, "claude-sub-code-review").Args)

			if code != 1 || stderr != notAssigned {
				t.Errorf("終了コード %d, stderr %q; want 1, %q", code, stderr, notAssigned)
			}
			f.requireNotStarted(t)
			if _, err := os.Stat(f.resultPath()); !os.IsNotExist(err) {
				t.Errorf("結果ファイルが作られた: %v", err)
			}
		})
	}
}

// TestClaudeSubRefusesBaseDirThroughRunner は、runner の起動経路で作業ディレクトリが基底のときに起動しないことを確認する。
func TestClaudeSubRefusesBaseDirThroughRunner(t *testing.T) {
	f := newFixture(t)
	setCredentials(t, oauthToken)
	definition, ok := f.jobs.Lookup("claude-sub-code-review")
	if !ok {
		t.Fatal("定義がない")
	}
	inv, err := definition.Prepare(map[string]string{"issue_number": issue}, "")
	if err != nil {
		t.Fatal(err)
	}

	result := runner.Execute(t.Context(), inv, "1", f.dataDir())

	requireFailure(t, result)
	if got := f.log(t); got != notAssigned {
		t.Errorf("診断 = %q; want %q", got, notAssigned)
	}
	f.requireNotStarted(t)
}

func TestWrapperRefusesUnsafeWorktreePath(t *testing.T) {
	for name, base := range map[string]string{"quote": `wt"q`, "backslash": `wt\q`, "newline": "wt\nq", "tab": "wt\tq"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			worktrees := filepath.Join(f.root, base)
			dir := filepath.Join(worktrees, "issue-7")
			mustDo(t, os.MkdirAll(dir, 0o700))
			wrapper := filepath.Join(f.bin, "claude-sub-exec-unsafe")
			body := strings.Replace(readFile(t, f.wrapper), "worktrees='"+f.worktrees()+"'", "worktrees='"+worktrees+"'", 1)
			if body == readFile(t, f.wrapper) {
				t.Fatal("ラッパーの worktrees を置き換えられない")
			}
			writeFile(t, wrapper, body, 0o700)

			code, stderr := runWrapper(t, wrapper, dir, f.prepare(t, "claude-sub-code-review").Args)

			if want := "claude-sub launch: assigned worktree path cannot be placed in settings\n"; code != 1 || stderr != want {
				t.Errorf("終了コード %d, stderr %q; want 1, %q", code, stderr, want)
			}
			f.requireNotStarted(t)
		})
	}
}

func TestWrapperRequiresSingleSettingsMarker(t *testing.T) {
	const (
		once       = "claude-sub launch: settings marker must appear exactly once\n"
		onlyInSets = "claude-sub launch: settings marker must appear only in the --settings value\n"
		settings   = `{"sandbox":{"filesystem":{"allowRead":["` + assignedWorktreeMarker + `"]}}}`
	)
	tests := []struct {
		name, want string
		args       []string
	}{
		{"none", once, []string{"-p", "--settings", `{"sandbox":{"filesystem":{"allowRead":["."]}}}`}},
		{"no-settings", once, []string{"-p"}},
		{"twice-in-value", once, []string{"--settings", `{"allowRead":["` + assignedWorktreeMarker + `","` + assignedWorktreeMarker + `"]}`}},
		{"two-settings", once, []string{"--settings", settings, "--settings", settings}},
		{"other-argument", onlyInSets, []string{"--add-dir", assignedWorktreeMarker, "--settings", settings}},
		{"before-settings", onlyInSets, []string{assignedWorktreeMarker, "--settings", "{}"}},
		{"flag-itself", onlyInSets, []string{"--settings" + assignedWorktreeMarker, "{}"}},
		{"inline-settings", onlyInSets, []string{"--settings=" + settings}},
		{"value-after-value", onlyInSets, []string{"--settings", "{}", settings}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)

			code, stderr := runWrapper(t, f.wrapper, f.worktree(), tt.args)

			if code != 1 || stderr != tt.want {
				t.Errorf("終了コード %d, stderr %q; want 1, %q", code, stderr, tt.want)
			}
			f.requireNotStarted(t)
		})
	}
}

func (f *fixture) mkdir(t *testing.T, rel string) string {
	t.Helper()
	dir := filepath.Join(f.worktrees(), rel)
	mustDo(t, os.MkdirAll(dir, 0o700))
	return dir
}
