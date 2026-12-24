package resultv1_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	resultv1 "github.com/crelua/agent-runner/examples/jobs/result-v1"
)

type schemaNode struct {
	Required   []string              `json:"required"`
	Properties map[string]schemaNode `json:"properties"`
	Items      *schemaNode           `json:"items"`
	Enum       []json.RawMessage     `json:"enum"`
}

func TestResultSchemaMatchesReceiver(t *testing.T) {
	raw, err := os.ReadFile("result.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(`"minLength"`)) {
		t.Fatal("CLI に渡すスキーマに minLength がある")
	}
	var schema schemaNode
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	checkSchema := schema.Properties["unperformedChecks"].Items
	findingSchema := schema.Properties["findings"].Items
	if checkSchema == nil || findingSchema == nil {
		t.Fatal("未実施検証または指摘の項目スキーマがない")
	}

	t.Run("required", func(t *testing.T) {
		testSchemaRequiredFields(t, schema, *checkSchema, *findingSchema)
	})
	t.Run("enums", func(t *testing.T) {
		// 各列挙値は G01 の成功例でも受領を確認している。
		for _, tc := range []struct {
			field string
			node  schemaNode
			want  []string
		}{
			{"version", schema.Properties["version"], []string{`1`}},
			{"stage", schema.Properties["stage"], []string{`"code-review"`, `"implementation"`}},
			{"technicalVerdict", schema.Properties["technicalVerdict"], []string{`"ESCALATE"`, `"PASS"`, `"REVISE"`}},
			{"severity", findingSchema.Properties["severity"], []string{`"advisory"`, `"blocking"`}},
			{"origin", findingSchema.Properties["origin"], []string{`"continued"`, `"new"`}},
		} {
			got := make([]string, 0, len(tc.node.Enum))
			for _, value := range tc.node.Enum {
				got = append(got, string(value))
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("%s の列挙値 = %v, want %v", tc.field, got, tc.want)
			}
		}
	})
}

func testSchemaRequiredFields(t *testing.T, schema, checkSchema, findingSchema schemaNode) {
	t.Helper()
	r := newRun(t, "codex", "code-review")
	r.reservation.Assignment.Checks = []resultv1.Check{{ID: "ci", Content: "後続 CI", Owner: "caller"}}
	result := resultFor("code-review", "PASS")
	check := object{"checkId": "ci", "content": "後続 CI", "reason": "呼出元が実行"}
	f := finding("F1", "advisory", "new", nil)
	result["unperformedChecks"], result["findings"] = []object{check}, []object{f}

	r.write(t, encode(t, result))
	r.accept(t, "PASS")
	for _, tc := range []struct {
		name   string
		schema schemaNode
		fields object
	}{
		{"result", schema, result},
		{"unperformedChecks", checkSchema, check},
		{"findings", findingSchema, f},
	} {
		want := slices.Sorted(maps.Keys(tc.fields))
		if got := slices.Sorted(slices.Values(tc.schema.Required)); !slices.Equal(got, want) {
			t.Errorf("%s の required = %v, want %v", tc.name, got, want)
		}
		if got := slices.Sorted(maps.Keys(tc.schema.Properties)); !slices.Equal(got, want) {
			t.Errorf("%s の properties = %v, want %v", tc.name, got, want)
		}
		for _, key := range want {
			t.Run(tc.name+"/"+key, func(t *testing.T) {
				missing := maps.Clone(tc.fields)
				delete(missing, key)
				input := missing
				if tc.name != "result" {
					input = maps.Clone(result)
					input[tc.name] = []object{missing}
				}
				r.write(t, encode(t, input))
				r.reject(t)
			})
		}
	}
}

func TestReceiveREADMEExample(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	blocks := strings.Split(string(readme), "\n```json\n")
	if len(blocks) != 3 {
		t.Fatal("README に割当と結果の JSON 例が必要")
	}
	assignment, _, assignmentClosed := strings.Cut(blocks[1], "\n```")
	result, _, resultClosed := strings.Cut(blocks[2], "\n```")
	if !assignmentClosed || !resultClosed {
		t.Fatal("README の JSON 例の閉じ区切りがない")
	}

	r := newRun(t, "claude", "code-review")
	var a resultv1.Assignment
	if err := json.Unmarshal([]byte(assignment), &a); err != nil {
		t.Fatal(err)
	}
	r.reservation.Assignment, r.reservation.ObservedHEAD = a, a.TargetSHA
	r.submission.ReservationID, r.snapshot.ReservationID = a.ReservationID, a.ReservationID
	r.submission.WorkDir = a.WorkDir
	r.write(t, encode(t, envelope(json.RawMessage(result))))

	got := r.accept(t, "ESCALATE")
	if got.RunID != a.ReservationID || got.TargetSHA != a.TargetSHA {
		t.Fatalf("README の結果と割当が不一致: %+v", got)
	}
}
