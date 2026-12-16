package queue

import (
	"errors"
	"testing"
)

func TestEnqueueReusesPayloadAcrossOpen(t *testing.T) {
	q, dir := newTestQueue(t)
	key := "request-1"
	input := Submission{Type: "build", Params: map[string]string{"z": "last", "a": "first"}, WorkDir: "src", DefinitionDigest: "initial", IdempotencyKey: &key}
	first, err := q.Enqueue(t.Context(), input)
	if err != nil || !first.Created || first.Job.ID != "1" || first.Job.State != "queued" || first.Job.CreatedAt.IsZero() || first.Job.CreatedAt.Location().String() != "UTC" {
		t.Fatalf("enqueue = %+v, %v", first, err)
	}
	q = reopenTestQueue(t, q, dir)
	input.Params = map[string]string{"a": "first", "z": "last"}
	input.DefinitionDigest = "changed"

	replay, err := q.Enqueue(t.Context(), input)
	if err != nil || replay.Created || replay.Job.ID != "1" || replay.Job.DefinitionDigest != "initial" || !replay.Job.CreatedAt.Equal(first.Job.CreatedAt) {
		t.Fatalf("replay = %+v, %v", replay, err)
	}
}

func TestEnqueueConflictsOnEachPayloadField(t *testing.T) {
	q, _ := newTestQueue(t)
	key := "global-key"
	initial := Submission{Type: "build", Params: map[string]string{"arg": "one"}, WorkDir: "src", IdempotencyKey: &key}
	if _, err := q.Enqueue(t.Context(), initial); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		input Submission
	}{
		{"type", Submission{Type: "test", Params: initial.Params, WorkDir: "src", IdempotencyKey: &key}},
		{"params", Submission{Type: "build", Params: map[string]string{"arg": "two"}, WorkDir: "src", IdempotencyKey: &key}},
		{"workDir", Submission{Type: "build", Params: initial.Params, WorkDir: "other", IdempotencyKey: &key}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := q.Enqueue(t.Context(), tc.input)

			var conflict *IdempotencyConflict
			if got.Job.ID != "" || got.Created || !errors.As(err, &conflict) || conflict.ExistingID != "1" {
				t.Fatalf("conflict = %+v, %v", got, err)
			}
		})
	}
	if got := enqueueTestJob(t, q); got.ID != "2" {
		t.Fatalf("next id = %q, want 2", got.ID)
	}
}

func TestClaimSkipsWaitingCancellationAndUsesFIFO(t *testing.T) {
	q, _ := newTestQueue(t)
	first := enqueueTestJob(t, q)
	second := enqueueTestJob(t, q)
	third := enqueueTestJob(t, q)

	job, disposition, err := q.Cancel(t.Context(), first.ID)
	if err != nil || disposition != CanceledQueued || job.State != "canceled" || job.StartedAt != nil || job.FinishedAt == nil || job.CancelRequested || job.ExitCode != nil || job.ErrorCode != nil || job.LogRef != nil || job.Truncated {
		t.Fatalf("cancel = %+v, %v, %v", job, disposition, err)
	}
	for _, want := range []string{second.ID, third.ID} {
		job, err := q.Claim(t.Context())
		if err != nil || job.ID != want || job.State != "running" || job.StartedAt == nil || job.FinishedAt != nil || job.CancelRequested {
			t.Fatalf("claim = %+v, %v, want running %s", job, err, want)
		}
		if _, err := q.Finish(t.Context(), job.ID, Outcome{State: Succeeded}); err != nil {
			t.Fatal(err)
		}
	}
	if job, err := q.Claim(t.Context()); job.ID != "" || !errors.Is(err, ErrEmpty) {
		t.Fatalf("empty claim = %+v, %v", job, err)
	}
}

func TestRecoverOnReopenAffectsOnlyRunning(t *testing.T) {
	q, dir := newTestQueue(t)
	finished := enqueueTestJob(t, q)
	running := enqueueTestJob(t, q)
	cancelPending := enqueueTestJob(t, q)
	waiting := enqueueTestJob(t, q)
	claimTestJob(t, q, finished.ID)
	if _, err := q.Finish(t.Context(), finished.ID, Outcome{State: Succeeded}); err != nil {
		t.Fatal(err)
	}
	claimTestJob(t, q, running.ID)
	claimTestJob(t, q, cancelPending.ID)
	if _, state, err := q.Cancel(t.Context(), cancelPending.ID); err != nil || state != CancelRequested {
		t.Fatalf("request cancellation = %v, %v", state, err)
	}

	q = reopenTestQueue(t, q, dir)
	if n, err := q.Recover(t.Context()); n != 2 || err != nil {
		t.Fatalf("recover = %d, %v", n, err)
	}
	for _, id := range []string{running.ID, cancelPending.ID} {
		job := getTestJob(t, q, id)
		if job.State != "failed" || job.ErrorCode == nil || *job.ErrorCode != "interrupted" || job.StartedAt == nil || job.FinishedAt == nil || job.ExitCode != nil || job.LogRef != nil || job.Truncated || job.CancelRequested {
			t.Fatalf("recovered = %+v", job)
		}
	}
	if job := getTestJob(t, q, finished.ID); job.State != "succeeded" || job.ErrorCode != nil {
		t.Fatalf("terminal = %+v", job)
	}
	if job := getTestJob(t, q, waiting.ID); job.State != "queued" || job.StartedAt != nil || job.FinishedAt != nil {
		t.Fatalf("waiting = %+v", job)
	}
	if n, err := q.Recover(t.Context()); n != 0 || err != nil {
		t.Fatalf("second recovery = %d, %v", n, err)
	}
	claimTestJob(t, q, waiting.ID)
}
