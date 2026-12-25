//go:build unix

package workflows_test

import (
	"os"
	"strings"
	"testing"
)

// 生成結果とは独立に、7工程と配布設定の既定を固定する。
var generatedStages = []struct {
	stage      string
	defaultCLI string
}{
	{"pre-investigation", "codex"},
	{"implementation-planning", "codex"},
	{"plan-review", "claude"},
	{"implementation", "codex"},
	{"code-review", "claude"},
	{"integration-test", "codex"},
	{"security-audit", "codex"},
}

var generatedEntrances = []struct {
	name      string
	eventName string
	event     func(selector, issue string) event
}{
	{"dispatch", "workflow_dispatch", dispatchEvent},
	{"label", "issues", func(selector, issue string) event {
		return labelEvent("agent:"+selector, issue)
	}},
}

func TestGeneratedRoutesSubmitCandidateJobs(t *testing.T) {
	w := loadWorkflow(t)
	candidate := generateWorkflowCandidate(t)
	type route struct{ selector, jobType string }
	routes := []route{
		{"implementation@codex-sub", "codex-sub-implementation"},
		{"code-review@codex-sub", "codex-sub-code-review"},
	}
	for _, stage := range generatedStages {
		routes = append(routes, route{stage.stage + "@copilot", "copilot-" + stage.stage})
		routes = append(routes, route{stage.stage, stage.defaultCLI + "-" + stage.stage})
	}
	for _, stage := range []string{"implementation", "code-review"} {
		routes = append(routes, route{stage + "@claude-sub", "claude-sub-" + stage})
	}
	for _, jobType := range jobTypes {
		routes = append(routes, route{jobType, jobType})
	}

	for _, entry := range generatedEntrances {
		for _, route := range routes {
			t.Run(entry.name+"/"+route.selector, func(t *testing.T) {
				recv := newReceiver(t)

				ev := entry.event(route.selector, generatedIssue)
				result := runWorkflowWithRoutes(t, w, ev, recv, candidate.routes)

				wantOut := "selector=" + route.selector + "\njob_type=" + route.jobType + "\nissue_number=" + generatedIssue + "\n"
				if result.outputs != wantOut {
					t.Errorf("認可の出力 = %q; want %q", result.outputs, wantOut)
				}
				want := wantPayload(route.selector, route.jobType, generatedIssue, entry.eventName, testRunID)
				body := requireSubmittedOnce(t, result, recv, want)
				requireCandidateInvocation(t, candidate, body, route.jobType)
			})
		}
	}
}

func TestGeneratedRoutesRejectUnregisteredSelectors(t *testing.T) {
	w := loadWorkflow(t)
	candidate := generateWorkflowCandidate(t)
	selectors := []string{
		"implementation@unregistered", "unregistered@copilot",
		"codex-sub-implementation", "codex-sub-code-review", "plan-review@codex-sub",
		"claude-sub-implementation", "claude-sub-code-review", "plan-review@claude-sub",
	}
	for _, stage := range generatedStages {
		selectors = append(selectors, "copilot-"+stage.stage)
	}

	for _, entry := range generatedEntrances {
		for _, selector := range selectors {
			t.Run(entry.name+"/"+selector, func(t *testing.T) {
				recv := newReceiver(t)

				ev := entry.event(selector, generatedIssue)
				result := runWorkflowWithRoutes(t, w, ev, recv, candidate.routes)

				requireDenied(t, result, recv, "job_type")
			})
		}
	}
}

func TestGeneratedRoutesRejectChangedResolution(t *testing.T) {
	const selector = "implementation@copilot"
	const originalRow = selector + "\tcopilot-implementation\n"
	const changedRow = selector + "\tcodex-implementation\n"
	w := loadWorkflow(t)
	candidate := generateWorkflowCandidate(t)
	routes, err := os.ReadFile(candidate.routes)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(routes), originalRow) != 1 {
		t.Fatalf("認可表に対象行 %q が一意に存在しない", originalRow)
	}
	changed := writeRoutesFile(t, strings.Replace(string(routes), originalRow, changedRow, 1))

	for _, entry := range generatedEntrances {
		t.Run(entry.name, func(t *testing.T) {
			recv := newReceiver(t)

			ev := entry.event(selector, generatedIssue)
			result := runWorkflowWithRouteFiles(t, w, ev, recv, candidate.routes, changed)

			wantOut := "selector=" + selector + "\njob_type=copilot-implementation\nissue_number=" + generatedIssue + "\n"
			if result.authorize.code != 0 || result.outputs != wantOut {
				t.Fatalf("元の表で認可できない: %d/%q, outputs=%q", result.authorize.code, result.authorize.stderr, result.outputs)
			}
			if !result.submitted || result.submit.code != 2 || result.submit.stdout != "" ||
				result.submit.stderr != "invalid_submission\n" {
				t.Errorf("送信ステップ = %v %d/%q/%q; want 実行・終了コード2・invalid_submission",
					result.submitted, result.submit.code, result.submit.stdout, result.submit.stderr)
			}
			if got := len(recv.received()); got != 0 {
				t.Errorf("受信件数 = %d; want 0", got)
			}
		})
	}
}
