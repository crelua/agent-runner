//go:build unix

package workflows_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestWorkflowDispatchJobTypeIsFreeStringWithoutOptions(t *testing.T) {
	w := loadWorkflow(t)

	if w.dispatchJobType != "string" {
		t.Errorf("job_type の type = %q; want %q", w.dispatchJobType, "string")
	}
	if w.hasDispatchOptions {
		t.Error("job_type に固定 options が残っている")
	}
}

func TestWorkflowTriggersAndJobGuard(t *testing.T) {
	w := loadWorkflow(t)

	for _, want := range []string{
		"  workflow_dispatch:",
		"  issues:",
		"    types:",
		"      - labeled",
		"permissions: {}",
		"    if: (github.event_name == 'workflow_dispatch' && github.ref == 'refs/heads/main' && github.event.sender.type == 'User')" +
			" || (github.event_name == 'issues' && github.event.action == 'labeled' && github.event.sender.type == 'User'" +
			" && startsWith(github.event.label.name, 'agent:'))",
	} {
		if !slices.Contains(w.lines, want) {
			t.Errorf("テンプレートに %q がない", want)
		}
	}
}

// TestWorkflowHasNoExtraPermissionsOrActions は権限を付与せず、checkout を含む外部 Action を使わないことを確認する。
func TestWorkflowHasNoExtraPermissionsOrActions(t *testing.T) {
	w := loadWorkflow(t)

	for _, line := range w.lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.Contains(trimmed, "permissions:") && line != "permissions: {}" {
			t.Errorf("permissions {} 以外の権限指定: %q", line)
		}
		if strings.Contains(trimmed, "uses:") || strings.Contains(trimmed, "checkout") {
			t.Errorf("外部 Action・checkout の利用: %q", line)
		}
		if strings.Contains(trimmed, "pull_request") || strings.Contains(trimmed, "author_association") {
			t.Errorf("想定外のイベント・属性への依存: %q", line)
		}
	}
}

func TestWorkflowStepsRunFixedScriptWithoutExpressions(t *testing.T) {
	w := loadWorkflow(t)
	want := map[string]string{
		"Authorize event": "exec /bin/sh " + installedScript + " authorize",
		"Submit job":      "exec /bin/sh " + installedScript + " submit",
	}

	if len(w.steps) != len(want) {
		t.Fatalf("ステップ数 = %d; want %d", len(w.steps), len(want))
	}
	for _, s := range w.steps {
		if s.run != want[s.name] || strings.Contains(s.run, "${{") {
			t.Errorf("ステップ %q の run = %q; want %q", s.name, s.run, want[s.name])
		}
		if s.shell != "/bin/sh -eu {0}" {
			t.Errorf("ステップ %q の shell = %q; want 固定の /bin/sh", s.name, s.shell)
		}
	}
}

// TestWorkflowSubmitStepDependsOnAuthorize は送信ステップが認可の後にあり、if で既定の success() 条件を
// 上書きしないこと、受け取るステップ出力が検証済みの3識別子だけであることを確認する。
func TestWorkflowSubmitStepDependsOnAuthorize(t *testing.T) {
	w := loadWorkflow(t)

	if len(w.steps) != 2 || w.steps[0].name != "Authorize event" || w.steps[1].name != "Submit job" {
		t.Fatalf("ステップの順序が想定外: %v", w.steps)
	}
	if w.steps[0].id != "authorize" || w.steps[0].hasCond {
		t.Errorf("認可ステップの id/if = %q/%v", w.steps[0].id, w.steps[0].hasCond)
	}
	if w.steps[1].hasCond {
		t.Errorf("送信ステップが実行条件を上書きしている: %q", w.steps[1].cond)
	}
	var outputs []string
	for _, e := range w.steps[1].env {
		if expr, ok := expression(e.value); ok && strings.HasPrefix(expr, "steps.") {
			outputs = append(outputs, expr)
		}
	}
	want := []string{
		"steps.authorize.outputs.selector",
		"steps.authorize.outputs.job_type",
		"steps.authorize.outputs.issue_number",
	}
	if !reflect.DeepEqual(outputs, want) {
		t.Errorf("送信ステップが使うステップ出力 = %v; want %v", outputs, want)
	}
}

// TestWorkflowEnvMatchesScriptInputs は各ステップの env を、認可スクリプトが読む入力の独立した期待値と突き合わせる。
func TestWorkflowEnvMatchesScriptInputs(t *testing.T) {
	w := loadWorkflow(t)
	want := map[string][]envEntry{
		"Authorize event": {
			{"AR_EVENT_NAME", "${{ github.event_name }}"},
			{"AR_REF", "${{ github.ref }}"},
			{"AR_ACTOR", "${{ github.actor }}"},
			{"AR_ACTOR_ID", "${{ github.actor_id }}"},
			{"AR_TRIGGERING_ACTOR", "${{ github.triggering_actor }}"},
			{"AR_SENDER_TYPE", "${{ github.event.sender.type }}"},
			{"AR_SENDER_ID", "${{ github.event.sender.id }}"},
			{"AR_EVENT_ACTION", "${{ github.event.action }}"},
			{"AR_LABEL_NAME", "${{ github.event.label.name }}"},
			{"AR_EVENT_ISSUE_NUMBER", "${{ github.event.issue.number }}"},
			{"AR_INPUT_JOB_TYPE", "${{ inputs.job_type }}"},
			{"AR_INPUT_ISSUE_NUMBER", "${{ inputs.issue_number }}"},
			{"AGENT_RUNNER_ALLOWED_SENDER_IDS", "${{ vars.AGENT_RUNNER_ALLOWED_SENDER_IDS }}"},
			{"AGENT_RUNNER_ROUTES_FILE", installedRoutesFile},
		},
		"Submit job": {
			{"AR_SELECTOR", "${{ steps.authorize.outputs.selector }}"},
			{"AR_JOB_TYPE", "${{ steps.authorize.outputs.job_type }}"},
			{"AR_ISSUE_NUMBER", "${{ steps.authorize.outputs.issue_number }}"},
			{"AR_EVENT_NAME", "${{ github.event_name }}"},
			{"AR_REPOSITORY_ID", "${{ github.repository_id }}"},
			{"AR_RUN_ID", "${{ github.run_id }}"},
			{"AGENT_RUNNER_ROUTES_FILE", installedRoutesFile},
			{"AGENT_RUNNER_BIN", installedBinary},
			{"AGENT_RUNNER_PORT", templatePort},
			{"AGENT_RUNNER_TOKEN", "${{ secrets.AGENT_RUNNER_TOKEN }}"},
		},
	}

	for name, entries := range want {
		if got := w.step(t, name).env; !reflect.DeepEqual(got, entries) {
			t.Errorf("ステップ %q の env = %v; want %v", name, got, entries)
		}
	}
}

// TestWorkflowSecretOnlyInSubmitStep はトークンを参照するのが送信ステップの env 1か所だけであることを確認する。
func TestWorkflowSecretOnlyInSubmitStep(t *testing.T) {
	w := loadWorkflow(t)

	var refs []string
	for _, line := range w.lines {
		if strings.Contains(line, "secrets.") || strings.Contains(line, "AGENT_RUNNER_TOKEN:") {
			refs = append(refs, line)
		}
	}
	if want := []string{"          AGENT_RUNNER_TOKEN: ${{ secrets.AGENT_RUNNER_TOKEN }}"}; !reflect.DeepEqual(refs, want) {
		t.Errorf("秘密の参照 = %q; want %q", refs, want)
	}
	if _, ok := w.step(t, "Submit job").envValue("AGENT_RUNNER_TOKEN"); !ok {
		t.Error("送信ステップにトークンがない")
	}
	for _, e := range w.step(t, "Authorize event").env {
		if strings.Contains(e.key, "TOKEN") || strings.Contains(e.value, "secrets.") {
			t.Errorf("認可ステップに秘密がある: %s", e.key)
		}
	}
}
