//go:build darwin || linux

package launchd_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/crelua/agent-runner/tools/profilegen"
)

const (
	usageJobs        = "../../examples/jobs/"
	usageDoc         = "../../docs/usage.md"
	usageSlot        = "/ABSOLUTE/PATH/TO/AGENT-RUNNER-SLOT"
	usageCodexHome   = "/ABSOLUTE/PATH/TO/CODEX-SUB-HOME"
	usageCodexConfig = "/ABSOLUTE/PATH/TO/CODEX-SUB-CODEX-HOME"
	usageOAuth       = "fixture-claude-oauth"
	usageBoth        = "both"
	usageClaude      = "claude-sub"
	usageCodex       = "codex-sub"
	usagePath        = "/usr/bin:/bin"
)

type usageFixture struct {
	root, mode string
}

func newUsageFixture(t *testing.T, mode string) usageFixture {
	t.Helper()
	// macOS の一時ディレクトリには /var などのリンクを含む場合がある。
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := usageFixture{root: root, mode: mode}
	for _, dir := range []string{"prefix/bin", "prefix/etc", "prefix/libexec", "state/private", "usual home", "worktrees/issue-1", "trusted", "git-common", "result-archive", "codex release"} {
		if err := os.MkdirAll(f.path(dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f usageFixture) path(rel string) string {
	return filepath.Join(f.root, rel)
}

func (f usageFixture) prepare(t *testing.T, shell string) {
	t.Helper()
	f.requireStep(t, shell, "prepare-slot")
	f.requireStep(t, shell, "prepare-codex-homes")
	if f.mode != usageCodex {
		f.requireStep(t, shell, "prepare-claude-home")
		f.install(t, usageJobs+"claude-sub/claude-sub-exec.sh", "prefix/libexec/claude-sub-exec.sh", 0o700)
		writeFile(t, f.path("prefix/bin/claude"), usageClaudeDouble, 0o700)
		writeFile(t, f.path("state/private/claude-oauth-token"), usageOAuth+"\n", 0o600)
	}
	if f.mode != usageClaude {
		writeFile(t, f.path("codex release/codex"), usageCodexDouble, 0o700)
		f.requireStep(t, shell, "codex-login")
		f.install(t, usageJobs+"codex-sub-settings/config.toml", "codex-config/config.toml", 0o400)
	}
	writeFile(t, f.path("state/private/token"), testToken+"\n", 0o600)
	f.install(t, "agent-runner-serve.sh", "prefix/libexec/agent-runner-serve.sh", 0o700)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, f.path("prefix/bin/agent-runner"), "#!/bin/sh\nAR_TEST_SERVE=1 exec "+shellLiteral(exe)+" -test.v -test.run='^TestUsageServeDouble$' -- \"$@\"\n", 0o700)
	f.generate(t)
}

func (f usageFixture) generate(t *testing.T) {
	t.Helper()
	source := readUsageFile(t, usageJobs+"profiles.json")
	var config struct {
		Version  int                        `json:"version"`
		Agents   map[string]json.RawMessage `json:"agents"`
		Profiles map[string]json.RawMessage `json:"profiles"`
		Routes   map[string]usageRoute      `json:"routes"`
	}
	if err := json.Unmarshal([]byte(source), &config); err != nil {
		t.Fatal(err)
	}
	for name := range config.Profiles {
		if (name == usageClaude && f.mode != usageCodex) || (name == usageCodex && f.mode != usageClaude) {
			continue
		}
		delete(config.Profiles, name)
		delete(config.Agents, name)
	}
	f.selectRoutes(config.Routes)

	body, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, f.path("profiles.json"), f.replace(string(body)), 0o600)
	if err := profilegen.Generate(f.path("profiles.json"), f.path("candidate")); err != nil {
		t.Fatal(err)
	}
	if err := profilegen.Check(f.path("profiles.json"), f.path("candidate")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"jobs.json", "routes.tsv"} {
		writeFile(t, f.path("prefix/etc/"+name), readUsageFile(t, f.path("candidate/"+name)), 0o400)
	}
}

type usageRoute struct {
	Default string            `json:"default"`
	Allow   map[string]string `json:"allow"`
	Legacy  map[string]string `json:"legacy,omitempty"`
}

func (f usageFixture) selectRoutes(routes map[string]usageRoute) {
	for stage, route := range routes {
		if stage != "implementation" && stage != "code-review" {
			delete(routes, stage)
			continue
		}
		for name := range route.Allow {
			if name != usageClaude && name != usageCodex || name == usageCodex && f.mode == usageClaude || name == usageClaude && f.mode == usageCodex {
				delete(route.Allow, name)
			}
		}
		route.Default = usageCodex
		if f.mode == usageClaude {
			route.Default = usageClaude
		}
		route.Legacy = nil
		routes[stage] = route
	}
}

func readUsageFile(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func (f usageFixture) install(t *testing.T, from, to string, mode os.FileMode) {
	t.Helper()
	writeFile(t, f.path(to), f.replace(readUsageFile(t, from)), mode)
}

func (f usageFixture) markers() map[string]string {
	return map[string]string{
		"/ABSOLUTE/PATH/TO/claude-sub-exec":              "prefix/libexec/claude-sub-exec.sh",
		"/ABSOLUTE/PATH/TO/claude":                       "prefix/bin/claude",
		"/ABSOLUTE/PATH/TO/codex-sub":                    "codex release/codex",
		"/ABSOLUTE/PATH/TO/WORKTREES":                    "worktrees",
		usageSlot:                                        "slot",
		"/ABSOLUTE/PATH/TO/AGENT-RUNNER-TRUSTED":         "trusted",
		"/ABSOLUTE/PATH/TO/AGENT-RUNNER-CLAUDE-SUB-HOME": "claude-home",
		"/ABSOLUTE/PATH/TO/AGENT-RUNNER-HOME":            "state",
		"/ABSOLUTE/PATH/TO/USER-HOME":                    "usual home",
		"/ABSOLUTE/PATH/TO/GIT-COMMON-DIR":               "git-common",
		usageCodexHome:                                   "codex-home",
		usageCodexConfig:                                 "codex-config",
		"/ABSOLUTE/PATH/TO/ASSIGNED-WORKTREE":            "worktrees/issue-1",
		"/ABSOLUTE/PATH/TO/ASSIGNED-GITDIR":              "git-common/worktrees/issue-1",
		"/ABSOLUTE/PATH/TO/GIT-COMMON":                   "git-common",
		"/ABSOLUTE/PATH/TO/USUAL-HOME":                   "usual home",
		"/ABSOLUTE/PATH/TO/RUNNER-STATE":                 "state",
		"/ABSOLUTE/PATH/TO/RESULT-ARCHIVE":               "result-archive",
		"/ABSOLUTE/PATH/TO/CODEX-CLI-RELEASE":            "codex release",
		"/ABSOLUTE/PATH/agent-runner/private/token":      "state/private/token",
		"/ABSOLUTE/PATH/agent-runner/bin/agent-runner":   "prefix/bin/agent-runner",
		"EDIT-SCOPE":                                     "tracked",
	}
}

var usageMarker = regexp.MustCompile(`/ABSOLUTE/PATH/TO/[A-Za-z0-9-]+|/ABSOLUTE/PATH(?:/[A-Za-z0-9_.-]+)*|EDIT-SCOPE`)

func (f usageFixture) replace(body string) string {
	markers := f.markers()
	return usageMarker.ReplaceAllStringFunc(body, func(marker string) string {
		rel, ok := markers[marker]
		if !ok {
			return marker
		}
		if marker == "EDIT-SCOPE" {
			return rel
		}
		return f.path(rel)
	})
}

func usageBlock(t *testing.T, id string) string {
	t.Helper()
	re := regexp.MustCompile("(?m)^([ \t]*)<!-- usage-4.11: " + regexp.QuoteMeta(id) + " -->[ \t]*\n[ \t]*```sh\n([\\s\\S]*?)^[ \t]*```[ \t]*$")
	doc := readUsageFile(t, usageDoc)
	matches := re.FindAllStringSubmatch(doc, -1)
	if len(matches) != 1 || strings.Count(doc, "<!-- usage-4.11: "+id+" -->") != 1 {
		t.Fatalf("§4.11 %s のコマンドを一意に特定できない", id)
	}
	indent := matches[0][1]
	lines := strings.Split(matches[0][2], "\n")
	for i := range lines {
		lines[i] = strings.TrimPrefix(lines[i], indent)
	}
	return strings.Join(lines, "\n")
}

type usageOutcome struct {
	code   int
	output string
}

func (f usageFixture) run(t *testing.T, shell, id string, override ...string) usageOutcome {
	t.Helper()
	script := usageBlock(t, id)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, shell, "-c", script)
	cmd.Dir = f.root
	cmd.Env = append([]string{
		"PATH=" + usagePath,
		"HOME=" + f.path("usual home"),
		"ZDOTDIR=" + f.root,
		"LC_ALL=C",
		"AR_PREFIX=" + f.path("prefix"),
		"AR_SLOT=" + f.path("slot"),
		"AR_HOME=" + f.path("state"),
		"AR_USUAL_HOME=" + f.path("usual home"),
		"AR_CLAUDE_SUB_HOME=" + f.path("claude-home"),
		"AR_PATH=" + usagePath,
		"AR_SUB_PROFILES=" + f.mode,
		"CODEX_SUB_EXEC=" + f.path("codex release/codex"),
		"CODEX_SUB_HOME=" + f.path("codex-home"),
		"CODEX_SUB_CODEX_HOME=" + f.path("codex-config"),
		"AR_TEST_ROOT=" + f.root,
		"GORACE=atexit_sleep_ms=0",
	}, override...)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatal(ctx.Err())
	}
	var exit *exec.ExitError
	switch {
	case err == nil:
		return usageOutcome{output: string(out)}
	case errors.As(err, &exit):
		return usageOutcome{code: exit.ExitCode(), output: string(out)}
	default:
		t.Fatal(err)
		return usageOutcome{}
	}
}

func (f usageFixture) requireStep(t *testing.T, shell, id string) string {
	t.Helper()
	got := f.run(t, shell, id)
	if got.code != 0 {
		t.Fatalf("%s %s: code=%d, output=%q", shell, id, got.code, got.output)
	}
	return got.output
}

const usageClaudeDouble = `#!/bin/sh
[ "$CLAUDE_CODE_OAUTH_TOKEN" = fixture-claude-oauth ] &&
[ "${HOME##*/}" = claude-home ] &&
[ "$PATH" = /usr/bin:/bin ] &&
[ -z "${CODEX_HOME+x}${AGENT_RUNNER_TOKEN+x}" ] || exit 91
printf '%s\n' claude-double
`

const usageCodexDouble = `#!/bin/sh
[ "${HOME##*/}" = codex-home ] &&
[ "${CODEX_HOME##*/}" = codex-config ] &&
[ -z "${CLAUDE_CODE_OAUTH_TOKEN+x}${AGENT_RUNNER_TOKEN+x}" ] || exit 92
if [ "$#" -eq 1 ] && [ "$1" = login ]; then
    printf '%s\n' '{}' > "$CODEX_HOME/auth.json"
    exit
fi
[ "$PATH" = /usr/bin:/bin ] || exit 93
printf '%s\n' codex-double
`

func usageMarkerLocations(t *testing.T, mode string) map[string]string {
	t.Helper()
	sources := []struct{ template, deployed, omittedIn string }{
		{usageJobs + "claude-sub.json", "prefix/etc/jobs.json", usageCodex},
		{usageJobs + "codex-sub.json", "prefix/etc/jobs.json", usageClaude},
		{usageJobs + "claude-sub/claude-sub-exec.sh", "prefix/libexec/claude-sub-exec.sh", usageCodex},
		{usageJobs + "codex-sub-settings/config.toml", "codex-config/config.toml", usageClaude},
		{"agent-runner-serve.sh", "prefix/libexec/agent-runner-serve.sh", ""},
	}
	locations := make(map[string]string)
	for _, src := range sources {
		if mode == src.omittedIn {
			continue
		}
		for _, marker := range usageMarker.FindAllString(readUsageFile(t, src.template), -1) {
			locations[marker] = src.deployed
		}
	}
	return locations
}

func rewriteUsageClaudeRule(t *testing.T, p, good, jobType, before, after string) {
	t.Helper()
	var file struct {
		Jobs map[string]json.RawMessage `json:"jobs"`
	}
	if err := json.Unmarshal([]byte(good), &file); err != nil {
		t.Fatal(err)
	}
	job := string(file.Jobs[jobType])
	if strings.Count(job, before) != 1 {
		t.Fatalf("%s: 変更する保護規則を一意に特定できない", jobType)
	}
	rewriteUsageValue(t, p, good, job, strings.Replace(job, before, after, 1))
}
