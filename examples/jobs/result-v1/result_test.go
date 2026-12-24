package resultv1_test

import (
	"encoding/json"
	"strings"
	"testing"

	resultv1 "github.com/crelua/agent-runner/examples/jobs/result-v1"
)

func TestReceiveRejectsMalformedJSON(t *testing.T) {
	good := encode(t, resultFor("code-review", "PASS"))
	for name, data := range map[string]string{
		"partial":                 good[:len(good)-1],
		"second object":           good + " {}",
		"trailing garbage":        good + " extra",
		"invalid UTF-8":           strings.Replace(good, "今回の技術報告", "\xff", 1),
		"duplicate top-level key": good[:len(good)-1] + `,"runId":"run-1"}`,
		"escaped duplicate key":   good[:len(good)-1] + `,"run\u0049d":"run-1"}`,
		"duplicate nested key":    strings.Replace(good, `"findings":[]`, `"findings":[{"id":"f","id":"f","severity":"advisory","content":"調査","origin":"new","location":null}]`, 1),
		"array":                   "[" + good + "]",
		"null":                    "null",
	} {
		t.Run(name, func(t *testing.T) {
			if data == good {
				t.Fatal("不正入力への変換が適用されていない")
			}
			r := newRun(t, "codex", "code-review")
			r.write(t, data)
			r.reject(t)
		})
	}
}

func TestReceiveRejectsInvalidClaudeEnvelopes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		key   string
		value any
	}{
		{"failure subtype", "subtype", "error_during_execution"},
		{"marked error", "is_error", true},
		{"null is_error", "is_error", nil},
		{"text is_error", "is_error", "false"},
		{"event", "type", "assistant"},
		{"string structured output", "structured_output", "{}"},
		{"null structured output", "structured_output", nil},
		{"list structured output", "structured_output", []object{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRun(t, "claude", "code-review")
			data := envelope(resultFor("code-review", "PASS"))
			data[tc.key] = tc.value
			r.write(t, encode(t, data))
			r.reject(t)
		})
	}
	for _, key := range []string{"type", "subtype", "is_error", "structured_output"} {
		t.Run("missing "+key, func(t *testing.T) {
			r := newRun(t, "claude", "code-review")
			data := envelope(resultFor("code-review", "PASS"))
			delete(data, key)
			r.write(t, encode(t, data))
			r.reject(t)
		})
	}
	t.Run("duplicate success status", func(t *testing.T) {
		r := newRun(t, "claude", "code-review")
		data := encode(t, envelope(resultFor("code-review", "PASS")))
		r.write(t, data[:len(data)-1]+`,"is_error":false}`)
		r.reject(t)
	})
}

func TestReceiveRejectsResultFieldViolations(t *testing.T) {
	for key := range resultFor("code-review", "PASS") {
		t.Run("missing "+key, func(t *testing.T) {
			r := newRun(t, "codex", "code-review")
			data := resultFor("code-review", "PASS")
			delete(data, key)
			r.write(t, encode(t, data))
			r.reject(t)
		})
	}
	for _, tc := range []struct {
		name, key string
		value     any
	}{
		{"wrong version", "version", 2},
		{"version is a string", "version", "1"},
		{"version is a decimal", "version", json.Number("1.0")},
		{"wrong stage", "stage", "implementation"},
		{"wrong SHA", "targetSha", strings.Repeat("f", 40)},
		{"empty SHA", "targetSha", ""},
		{"uppercase SHA", "targetSha", strings.ToUpper(sha)},
		{"old reservation", "runId", "run-2"},
		{"empty reservation", "runId", ""},
		{"empty report", "report", ""},
		{"null report", "report", nil},
		{"empty verdict", "technicalVerdict", ""},
		{"invented verdict", "technicalVerdict", "SUCCESS"},
		{"null checks", "unperformedChecks", nil},
		{"null findings", "findings", nil},
		{"null resolved IDs", "resolvedFindingIds", nil},
		{"null summary", "changeSummary", nil},
		{"null commit message", "commitMessage", nil},
		{"assigned by caller only", "jobId", "job-1"},
		{"registration by caller only", "registrationStatus", "registered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRun(t, "codex", "code-review")
			data := resultFor("code-review", "PASS")
			data[tc.key] = tc.value
			r.write(t, encode(t, data))
			r.reject(t)
		})
	}
	t.Run("field case is significant", func(t *testing.T) {
		r := newRun(t, "codex", "code-review")
		data := resultFor("code-review", "PASS")
		delete(data, "runId")
		data["RunId"] = "run-1"
		r.write(t, encode(t, data))
		r.reject(t)
	})
}

func TestReceiveImplementationChanges(t *testing.T) {
	for _, tc := range []struct {
		name             string
		changed          bool
		summary, message string
		valid            bool
	}{
		{"changes", true, "境界検証を追加", "受領前に照合する", true},
		{"no diff", false, "既存実装で条件を充足", "", true},
		{"missing summary", true, "", "変更を記録", false},
		{"missing commit message", true, "変更あり", "", false},
		{"no diff without reason", false, "", "", false},
		{"no diff with commit message", false, "変更なし", "不要なコミット", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRun(t, "codex", "implementation")
			*r.reservation.WorktreeChanged = tc.changed
			data := resultFor("implementation", "PASS")
			data["changeSummary"], data["commitMessage"] = tc.summary, tc.message
			r.write(t, encode(t, data))

			if tc.valid {
				got := r.accept(t, "PASS")
				if got.ChangeSummary != tc.summary || got.CommitMessage != tc.message {
					t.Fatalf("実装結果 = %+v", got)
				}
			} else {
				r.reject(t)
			}
		})
	}
}

func TestReceiveRejectsInvalidImplementationFindings(t *testing.T) {
	for _, tc := range []struct {
		key   string
		value any
	}{
		{"findings", []object{finding("F1", "advisory", "new", nil)}},
		{"resolvedFindingIds", []string{"F1"}},
	} {
		t.Run(tc.key, func(t *testing.T) {
			r := newRun(t, "codex", "implementation")
			data := resultFor("implementation", "PASS")
			data[tc.key] = tc.value
			r.write(t, encode(t, data))
			r.reject(t)
		})
	}
}

func TestReceiveCallerCheckInBothStages(t *testing.T) {
	for _, stage := range []string{"implementation", "code-review"} {
		t.Run(stage, func(t *testing.T) {
			r := newRun(t, "codex", stage)
			r.reservation.Assignment.Checks = []resultv1.Check{
				{ID: "unit", Content: "ローカル検証", Owner: "job"},
				{ID: "ci", Content: "後続 CI", Owner: "caller"},
			}
			data := resultFor(stage, "PASS")
			data["unperformedChecks"] = []object{{"checkId": "ci", "content": "後続 CI", "reason": "子 PR 作成後に呼出元が実行"}}
			r.write(t, encode(t, data))

			got := r.accept(t, "PASS")
			if len(got.UnperformedChecks) != 1 || got.UnperformedChecks[0] != (resultv1.UnperformedCheck{
				ID: "ci", Content: "後続 CI", Reason: "子 PR 作成後に呼出元が実行",
			}) {
				t.Fatalf("未実施検証 = %+v", got.UnperformedChecks)
			}

			data["unperformedChecks"] = append(data["unperformedChecks"].([]object),
				object{"checkId": "unit", "content": "ローカル検証", "reason": "検証環境が未割当"})
			r.write(t, encode(t, data))
			r.reject(t)

			data["technicalVerdict"] = "ESCALATE"
			data["report"] = "検証環境の割当には人の判断が必要"
			r.write(t, encode(t, data))
			r.accept(t, "ESCALATE")
		})
	}
}

func TestReceiveRejectsInvalidUnperformedChecks(t *testing.T) {
	reported := object{"checkId": "ci", "content": "後続 CI", "reason": "呼出元が実行"}
	for _, tc := range []struct {
		name   string
		report []object
	}{
		{"missing caller check", []object{}},
		{"duplicate", []object{reported, reported}},
		{"unknown", []object{reported, {"checkId": "new", "content": "その他", "reason": "未実施"}}},
		{"content mismatch", []object{{"checkId": "ci", "content": "別の CI", "reason": "未実施"}}},
		{"empty check ID", []object{{"checkId": "", "content": "後続 CI", "reason": "未実施"}}},
		{"empty content", []object{{"checkId": "ci", "content": "", "reason": "未実施"}}},
		{"empty reason", []object{{"checkId": "ci", "content": "後続 CI", "reason": ""}}},
		{"missing reason", []object{{"checkId": "ci", "content": "後続 CI"}}},
		{"owner injection", []object{{"checkId": "ci", "content": "後続 CI", "reason": "未実施", "owner": "job"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRun(t, "codex", "code-review")
			r.reservation.Assignment.Checks = []resultv1.Check{{ID: "ci", Content: "後続 CI", Owner: "caller"}}
			data := resultFor("code-review", "PASS")
			data["unperformedChecks"] = tc.report
			r.write(t, encode(t, data))
			r.reject(t)
		})
	}
}
