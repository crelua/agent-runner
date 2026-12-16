package queue

import (
	"errors"
	"reflect"
	"testing"
)

func TestConcurrentSameKeyCreatesOnlyOneRow(t *testing.T) {
	q, _ := newTestQueue(t)
	key := "concurrent"
	input := Submission{Type: "build", WorkDir: ".", IdempotencyKey: &key}
	gate, release := pauseNextCommit(t, q)

	first := background(t, func() (EnqueueResult, error) { return q.Enqueue(t.Context(), input) })
	await(t, gate)
	waits := q.db.Stats().WaitCount
	second := background(t, func() (EnqueueResult, error) { return q.Enqueue(t.Context(), input) })
	awaitPoolWait(t, q, waits)
	release()

	created, err := first()
	if err != nil || !created.Created || created.Job.ID != "1" {
		t.Fatalf("first enqueue = %+v, %v", created, err)
	}
	replay, err := second()
	if err != nil || replay.Created || !reflect.DeepEqual(created.Job, replay.Job) {
		t.Fatalf("second enqueue = %+v, %v", replay, err)
	}
	if next := enqueueTestJob(t, q); next.ID != "2" || next.IdempotencyKey != nil {
		t.Fatalf("keyless enqueue = %+v", next)
	}
	if next := enqueueTestJob(t, q); next.ID != "3" || next.IdempotencyKey != nil {
		t.Fatalf("second keyless enqueue = %+v", next)
	}
}

func TestCancelRacesWithClaim(t *testing.T) {
	for _, tc := range []struct {
		name        string
		cancelFirst bool
	}{
		{"cancel first", true},
		{"claim first", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q, _ := newTestQueue(t)
			job := enqueueTestJob(t, q)
			cancel := func() (cancellation, error) {
				job, disposition, err := q.Cancel(t.Context(), job.ID)
				return cancellation{job: job, disposition: disposition}, err
			}
			claim := func() (Job, error) { return q.Claim(t.Context()) }

			var claimResult Job
			var claimErr error
			var cancelResult cancellation
			var cancelErr error
			if tc.cancelFirst {
				cancelResult, cancelErr, claimResult, claimErr = orderedOperations(t, q, cancel, claim)
			} else {
				claimResult, claimErr, cancelResult, cancelErr = orderedOperations(t, q, claim, cancel)
			}

			if cancelErr != nil || !reflect.DeepEqual(getTestJob(t, q, job.ID), cancelResult.job) {
				t.Fatalf("cancel = %+v, %v; row differs or cancellation failed", cancelResult, cancelErr)
			}
			if tc.cancelFirst {
				checkCancelBeforeClaim(t, cancelResult, claimResult, claimErr)
			} else {
				checkClaimBeforeCancel(t, cancelResult, claimResult, claimErr)
			}
		})
	}
}

func checkCancelBeforeClaim(t *testing.T, canceled cancellation, claimed Job, err error) {
	t.Helper()
	if !errors.Is(err, ErrEmpty) || claimed.ID != "" || canceled.disposition != CanceledQueued ||
		canceled.job.State != "canceled" || canceled.job.StartedAt != nil || canceled.job.FinishedAt == nil {
		t.Fatalf("cancel before claim: cancel = %+v, claim = %+v, %v", canceled, claimed, err)
	}
}

func checkClaimBeforeCancel(t *testing.T, canceled cancellation, claimed Job, err error) {
	t.Helper()
	if err != nil || claimed.State != "running" || claimed.StartedAt == nil || claimed.CancelRequested ||
		canceled.disposition != CancelRequested || canceled.job.State != "running" || !canceled.job.CancelRequested ||
		canceled.job.FinishedAt != nil || !reflect.DeepEqual(canceled.job.StartedAt, claimed.StartedAt) {
		t.Fatalf("claim before cancel: claim = %+v, %v, cancel = %+v", claimed, err, canceled)
	}
}

func TestCancelRacesWithFinish(t *testing.T) {
	for _, tc := range []struct {
		name        string
		cancelFirst bool
		wantState   State
		wantCancel  CancelDisposition
	}{
		{"cancel first", true, "canceled", CancelRequested},
		{"finish first", false, "failed", AlreadyTerminal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q, _ := newTestQueue(t)
			job := enqueueTestJob(t, q)
			claimTestJob(t, q, job.ID)
			code, reason, logRef := 7, "nonzero_exit", "logs/1.log"
			outcome := Outcome{State: Failed, ExitCode: &code, ErrorCode: &reason, LogRef: &logRef, Truncated: true}
			cancel := func() (cancellation, error) {
				job, disposition, err := q.Cancel(t.Context(), job.ID)
				return cancellation{job: job, disposition: disposition}, err
			}
			finish := func() (Job, error) { return q.Finish(t.Context(), job.ID, outcome) }

			var finished Job
			var finishErr error
			var canceled cancellation
			var cancelErr error
			if tc.cancelFirst {
				canceled, cancelErr, finished, finishErr = orderedOperations(t, q, cancel, finish)
			} else {
				finished, finishErr, canceled, cancelErr = orderedOperations(t, q, finish, cancel)
			}

			if finishErr != nil || cancelErr != nil || finished.State != tc.wantState || canceled.disposition != tc.wantCancel {
				t.Fatalf("finish = %+v, %v; cancel = %+v, %v", finished, finishErr, canceled, cancelErr)
			}
			checkRacingFinish(t, finished, canceled, tc.cancelFirst)
			checkTerminalReplay(t, q, finished)
		})
	}
}

func checkRacingFinish(t *testing.T, finished Job, canceled cancellation, cancelWon bool) {
	t.Helper()
	if finished.CancelRequested || finished.StartedAt == nil || finished.FinishedAt == nil ||
		finished.FinishedAt.Before(*finished.StartedAt) || finished.ExitCode == nil || *finished.ExitCode != 7 ||
		finished.LogRef == nil || *finished.LogRef != "logs/1.log" || !finished.Truncated {
		t.Fatalf("terminal outcome = %+v", finished)
	}
	if cancelWon {
		if finished.ErrorCode != nil || canceled.job.State != "running" || !canceled.job.CancelRequested || canceled.job.FinishedAt != nil {
			t.Fatalf("cancel committed first: %+v then %+v", canceled.job, finished)
		}
	} else if finished.ErrorCode == nil || *finished.ErrorCode != "nonzero_exit" || !reflect.DeepEqual(canceled.job, finished) {
		t.Fatalf("finish committed first: %+v then %+v", finished, canceled.job)
	}
}

func checkTerminalReplay(t *testing.T, q *Queue, want Job) {
	t.Helper()
	if got := getTestJob(t, q, want.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("stored result = %+v, want %+v", got, want)
	}
	if job, err := q.Finish(t.Context(), want.ID, Outcome{State: Succeeded}); err != nil || !reflect.DeepEqual(job, want) {
		t.Fatalf("terminal finish replay = %+v, %v", job, err)
	}
	if job, disposition, err := q.Cancel(t.Context(), want.ID); err != nil || disposition != AlreadyTerminal || !reflect.DeepEqual(job, want) {
		t.Fatalf("terminal cancel replay = %+v, %v, %v", job, disposition, err)
	}
}
