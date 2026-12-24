package resultv1_test

import (
	"testing"

	resultv1 "github.com/crelua/agent-runner/examples/jobs/result-v1"
)

func TestReceiveInitialReviewWithNewFinding(t *testing.T) {
	r := newRun(t, "claude", "code-review")
	data := resultFor("code-review", "REVISE")
	data["findings"] = []object{finding("new-1", "blocking", "new", nil)}
	r.write(t, encode(t, envelope(data)))

	got := r.accept(t, "REVISE")
	if len(got.Findings) != 1 || got.Findings[0].ID != "new-1" || got.Findings[0].Origin != "new" ||
		got.Findings[0].Location != nil || len(got.ResolvedFindingIDs) != 0 {
		t.Fatalf("初回指摘と解消 = %+v / %v", got.Findings, got.ResolvedFindingIDs)
	}
}

func TestReceiveRereviewWithNewContinuedAndResolvedFindings(t *testing.T) {
	r := newRun(t, "codex", "code-review")
	oldPath := "internal/old.go"
	r.reservation.Assignment.PriorFindings = []resultv1.PriorFinding{
		{ID: "remaining", Content: "前回の指摘", Severity: "blocking", Location: &oldPath},
		{ID: "fixed", Content: "修正済みの指摘", Severity: "advisory"},
	}
	data := resultFor("code-review", "REVISE")
	data["findings"] = []object{
		finding("remaining", "blocking", "continued", "internal/new.go"),
		finding("new-1", "advisory", "new", nil),
	}
	data["resolvedFindingIds"] = []string{"fixed"}
	r.write(t, encode(t, data))

	got := r.accept(t, "REVISE")
	if len(got.Findings) != 2 || len(got.ResolvedFindingIDs) != 1 || got.ResolvedFindingIDs[0] != "fixed" {
		t.Fatalf("継続・新規・解消 = %+v / %v", got.Findings, got.ResolvedFindingIDs)
	}
	continued := got.Findings[0]
	if continued.ID != "remaining" || continued.Origin != "continued" ||
		continued.Location == nil || *continued.Location != "internal/new.go" ||
		got.Findings[1].ID != "new-1" || got.Findings[1].Origin != "new" {
		t.Fatalf("指摘の識別と箇所 = %+v", got.Findings)
	}
}

func TestReceiveRereviewHandoffPR10(t *testing.T) {
	prior := []resultv1.PriorFinding{
		{ID: "unconfirmed", Content: "権限不足で再確認できない指摘", Severity: "blocking"},
		{ID: "incorrect", Content: "誤認と判明した指摘", Severity: "advisory"},
	}
	for _, tc := range []struct {
		name            string
		prior           []resultv1.PriorFinding
		verdict, report string
		findings        []object
		resolved        []string
	}{
		{
			"unconfirmed retained and incorrect explained", prior, "ESCALATE",
			"unconfirmed は比較対象にアクセスできず人の判断が必要。incorrect は別の工程の挙動を誤って指摘したため解消扱い。",
			[]object{finding("unconfirmed", "blocking", "continued", nil)}, []string{"incorrect"},
		},
		{
			"incorrect only", prior[1:], "PASS", "incorrect は別の工程の挙動を誤って指摘したため解消扱い。",
			[]object{}, []string{"incorrect"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRun(t, "claude", "code-review")
			r.reservation.Assignment.PriorFindings = tc.prior
			data := resultFor("code-review", tc.verdict)
			data["report"], data["findings"], data["resolvedFindingIds"] = tc.report, tc.findings, tc.resolved
			r.write(t, encode(t, envelope(data)))

			got := r.accept(t, tc.verdict)
			if got.Report != tc.report || len(got.ResolvedFindingIDs) != 1 || got.ResolvedFindingIDs[0] != "incorrect" ||
				len(got.Findings) != len(tc.findings) {
				t.Fatalf("申し送りの分類または理由が欠落: %+v", got)
			}
			if len(tc.findings) != 0 && (got.Findings[0].ID != "unconfirmed" || got.Findings[0].Origin != "continued") {
				t.Fatalf("未確認の指摘が継続されていない: %+v", got.Findings[0])
			}
		})
	}
}

func TestReceiveRejectsInvalidFindingPartition(t *testing.T) {
	prior := []resultv1.PriorFinding{{ID: "old", Content: "前回の指摘", Severity: "advisory"}}
	old := finding("old", "advisory", "continued", nil)
	newFinding := finding("new", "advisory", "new", "internal/runner/runner.go")
	for _, tc := range []struct {
		name     string
		prior    []resultv1.PriorFinding
		findings []object
		resolved []string
	}{
		{"prior omitted even on escalation", prior, []object{}, []string{}},
		{"continued and resolved", prior, []object{old}, []string{"old"}},
		{"unknown resolution", prior, []object{old}, []string{"unknown"}},
		{"duplicate resolution", prior, []object{}, []string{"old", "old"}},
		{"empty resolution", prior, []object{old}, []string{""}},
		{"continued ID was absent", prior, []object{old, finding("other", "advisory", "continued", nil)}, []string{}},
		{"new reused old ID", prior, []object{finding("old", "advisory", "new", nil)}, []string{}},
		{"duplicate findings", prior, []object{old, newFinding, newFinding}, []string{}},
		{"initial with resolution", []resultv1.PriorFinding{}, []object{}, []string{"old"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRun(t, "codex", "code-review")
			r.reservation.Assignment.PriorFindings = tc.prior
			data := resultFor("code-review", "ESCALATE")
			data["findings"], data["resolvedFindingIds"] = tc.findings, tc.resolved
			r.write(t, encode(t, data))
			r.reject(t)
		})
	}
}

func TestReceiveRejectsInvalidReviewResult(t *testing.T) {
	for _, tc := range []struct {
		name, verdict    string
		findings         []object
		summary, message string
	}{
		{"revise without findings", "REVISE", []object{}, "", ""},
		{"revise with advisory only", "REVISE", []object{finding("F1", "advisory", "new", nil)}, "", ""},
		{"pass with blocking", "PASS", []object{finding("F1", "blocking", "new", nil)}, "", ""},
		{"missing location", "PASS", []object{{"id": "F1", "content": "指摘", "severity": "advisory", "origin": "new"}}, "", ""},
		{"invalid severity", "PASS", []object{finding("F1", "notice", "new", nil)}, "", ""},
		{"absolute location", "PASS", []object{finding("F1", "advisory", "new", "/tmp/file.go")}, "", ""},
		{"parent location", "PASS", []object{finding("F1", "advisory", "new", "../file.go")}, "", ""},
		{"empty location", "PASS", []object{finding("F1", "advisory", "new", "")}, "", ""},
		{"leading dot slash", "PASS", []object{finding("F1", "advisory", "new", "./file.go")}, "", ""},
		{"trailing slash", "PASS", []object{finding("F1", "advisory", "new", "internal/runner/")}, "", ""},
		{"empty finding ID", "PASS", []object{finding("", "advisory", "new", nil)}, "", ""},
		{"empty finding content", "PASS", []object{{"id": "F1", "content": "", "severity": "advisory", "origin": "new", "location": nil}}, "", ""},
		{"summary on review", "PASS", []object{}, "変更", ""},
		{"commit message on review", "PASS", []object{}, "", "案"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRun(t, "codex", "code-review")
			data := resultFor("code-review", tc.verdict)
			data["findings"], data["changeSummary"], data["commitMessage"] = tc.findings, tc.summary, tc.message
			r.write(t, encode(t, data))
			r.reject(t)
		})
	}
}
