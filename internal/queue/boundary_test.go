package queue

import (
	"errors"
	"reflect"
	"testing"
)

func TestEnqueueRejectsEmptyIdempotencyKey(t *testing.T) {
	q, _ := newTestQueue(t)
	key := ""
	result, err := q.Enqueue(t.Context(), Submission{Type: "build", WorkDir: ".", IdempotencyKey: &key})
	if result.Job.ID != "" || result.Created || !errors.Is(err, ErrEmptyKey) {
		t.Fatalf("empty idempotency key = %+v, %v", result, err)
	}
	if job := enqueueTestJob(t, q); job.ID != "1" {
		t.Fatalf("first stored id = %q, want 1", job.ID)
	}
}

func TestUnknownIDReturnsNoResult(t *testing.T) {
	q, _ := newTestQueue(t)
	enqueueTestJob(t, q)
	for _, id := range []string{"2", "-1", "01", "9223372036854775808"} {
		t.Run(id, func(t *testing.T) {
			if job, err := q.Get(t.Context(), id); job.ID != "" || !errors.Is(err, ErrNotFound) {
				t.Fatalf("get = %+v, %v", job, err)
			}
			if job, disposition, err := q.Cancel(t.Context(), id); job.ID != "" || disposition != 0 || !errors.Is(err, ErrNotFound) {
				t.Fatalf("cancel = %+v, %v, %v", job, disposition, err)
			}
			if job, err := q.Finish(t.Context(), id, Outcome{State: Succeeded}); job.ID != "" || !errors.Is(err, ErrNotFound) {
				t.Fatalf("finish = %+v, %v", job, err)
			}
		})
	}
}

func TestFinishRejectsWaitingJob(t *testing.T) {
	q, _ := newTestQueue(t)
	waiting := enqueueTestJob(t, q)

	job, err := q.Finish(t.Context(), waiting.ID, Outcome{State: Succeeded})
	if job.ID != "" || !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("finish of waiting job = %+v, %v", job, err)
	}
	if row := getTestJob(t, q, waiting.ID); !reflect.DeepEqual(row, waiting) {
		t.Fatalf("waiting row = %+v, want %+v", row, waiting)
	}
}

func TestRunningCancellationWithoutChildResult(t *testing.T) {
	q, _ := newTestQueue(t)
	job := enqueueTestJob(t, q)
	claimTestJob(t, q, job.ID)
	pending, disposition, err := q.Cancel(t.Context(), job.ID)
	if err != nil || disposition != CancelRequested || !pending.CancelRequested {
		t.Fatalf("cancel = %+v, %v, %v", pending, disposition, err)
	}
	if again, disposition, err := q.Cancel(t.Context(), job.ID); err != nil || disposition != CancelRequested || !reflect.DeepEqual(again, pending) {
		t.Fatalf("repeat cancel = %+v, %v, %v", again, disposition, err)
	}

	finished, err := q.Finish(t.Context(), job.ID, Outcome{})
	if err != nil || finished.State != "canceled" || finished.CancelRequested || finished.FinishedAt == nil ||
		!reflect.DeepEqual(finished.StartedAt, pending.StartedAt) || finished.ExitCode != nil || finished.ErrorCode != nil ||
		finished.LogRef != nil || finished.Truncated {
		t.Fatalf("finish without execution result = %+v, %v", finished, err)
	}
	checkTerminalReplay(t, q, finished)
}
