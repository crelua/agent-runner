package resultv1_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	resultv1 "github.com/crelua/agent-runner/examples/jobs/result-v1"
)

const sha = "0123456789abcdef0123456789abcdef01234567"

type run struct {
	reservation resultv1.Reservation
	submission  resultv1.Submission
	status      resultv1.JobStatus
	snapshot    resultv1.Snapshot
}

func newRun(t *testing.T, cli, stage string) *run {
	t.Helper()
	jobType := cli + "-sub-" + stage
	exitCode, changed := 0, false
	return &run{
		reservation: resultv1.Reservation{
			Assignment: resultv1.Assignment{
				ReservationID: "run-1", JobType: jobType, IssueNumber: "140", WorkDir: "issue-140",
				TargetSHA: sha, PreparedScope: "割当された差分", Checks: []resultv1.Check{},
				PriorFindings: []resultv1.PriorFinding{},
			},
			IdempotencyKey: "submission-1", ObservedHEAD: sha, WorktreeChanged: &changed,
		},
		submission: resultv1.Submission{
			ReservationID: "run-1", JobType: jobType, WorkDir: "issue-140",
			IdempotencyKey: "submission-1", JobID: "job-1",
		},
		status: resultv1.JobStatus{ID: "job-1", Type: jobType, State: "succeeded", ExitCode: &exitCode},
		snapshot: resultv1.Snapshot{
			Dir: t.TempDir(), ReservationID: "run-1", PreparedEmpty: true, Sealed: true,
		},
	}
}

func (r *run) receive() (*resultv1.Accepted, error) {
	return resultv1.Receive(r.reservation, r.submission, r.status, r.snapshot)
}

func (r *run) write(t *testing.T, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(r.snapshot.Dir, "result.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (r *run) accept(t *testing.T, verdict string) *resultv1.Accepted {
	t.Helper()
	got, err := r.receive()
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.TechnicalVerdict != verdict || got.RegistrationStatus != "pending" || got.JobID != "job-1" {
		t.Fatalf("受領 = %+v, 判定 %s / pending / job-1 が必要", got, verdict)
	}
	return got
}

func (r *run) reject(t *testing.T) {
	t.Helper()
	got, err := r.receive()
	if got != nil || err == nil {
		t.Fatalf("受領 = %+v, err = %v, 結果なしの拒否が必要", got, err)
	}
}

type object map[string]any

func resultFor(stage, verdict string) object {
	data := object{
		"version": 1, "stage": stage, "targetSha": sha, "runId": "run-1",
		"technicalVerdict": verdict, "report": "今回の技術報告",
		"unperformedChecks": []object{}, "findings": []object{}, "resolvedFindingIds": []string{},
		"changeSummary": "", "commitMessage": "",
	}
	if stage == "implementation" {
		data["changeSummary"] = "既存実装が条件を満たしていたため差分なし"
	}
	return data
}

func finding(id, severity, origin string, location any) object {
	return object{"id": id, "severity": severity, "origin": origin, "location": location, "content": "指摘の内容"}
}

func encode(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func envelope(result any) object {
	return object{"type": "result", "subtype": "success", "is_error": false, "structured_output": result, "duration_ms": 123}
}
