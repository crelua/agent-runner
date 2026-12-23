package worker_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crelua/agent-runner/internal/jobdef"
	"github.com/crelua/agent-runner/internal/queue"
	"github.com/crelua/agent-runner/internal/runner"
	"github.com/crelua/agent-runner/internal/worker"
)

func TestRunnerCauseLoggedBeforeFinish(t *testing.T) {
	tests := []struct {
		name, code, cause, interrupt string
		finalCode                    *string
		finalState                   queue.State
		finishErr                    error
	}{
		{name: "起動失敗", code: "start_failed", cause: "start command: chdir $WORKDIR: no such file or directory", finalState: queue.Failed, finalCode: ptr("start_failed")},
		{name: "ログ障害の固定文", code: "log_io", cause: "open job log: log directory must be owner-only", finalState: queue.Failed, finalCode: ptr("log_io")},
		{name: "停止が優先", code: "log_io", cause: "close job log: input/output error", interrupt: "shutdown", finalState: queue.Failed, finalCode: ptr("shutdown")},
		{name: "取消が優先", code: "log_io", cause: "write job log: no space left on device", interrupt: "cancel", finalState: queue.Canceled},
		{name: "確定できない", code: "start_failed", cause: "start command: executable format error", finishErr: queue.ErrCommit},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, s, job := logFixture(t)
			var out bytes.Buffer
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			dir := filepath.Join(f.baseDir, logDir)
			cause := strings.ReplaceAll(tt.cause, "$WORKDIR", dir)
			started := logEvent{"event": "job_started", "job_id": job.ID, "cause": nil}
			failed := logEvent{"event": "job_runner_failed", "level": "ERROR", "job_id": job.ID, "error_code": tt.code, "cause": cause}
			beforeFinish := make(chan string, 1)
			s.beforeFinish = func(string) {
				beforeFinish <- out.String()
			}
			if tt.finishErr != nil {
				s.finish = func(context.Context, string, queue.Outcome) (queue.Job, error) {
					return queue.Job{}, tt.finishErr
				}
			}
			invocations := make(chan jobdef.Invocation, 1)
			execute := func(ctx context.Context, inv jobdef.Invocation, _, _ string) runner.Result {
				invocations <- inv
				if tt.interrupt != "" {
					<-ctx.Done()
				}
				return runner.Result{ErrorCode: tt.code, Cause: cause}
			}
			w := newWorker(t, f, s, nil, withExecutor(execute), withLogBuffer(&out))
			r := startWith(ctx, t, stop, w)

			inv := receive(t, invocations, "runner の起動情報")
			assertLogInvocation(t, inv, dir)
			switch tt.interrupt {
			case "shutdown":
				stop()
			case "cancel":
				_, disposition, err := w.Cancel(t.Context(), job.ID)
				if err != nil || disposition != queue.CancelRequested {
					t.Fatalf("Cancel = %v, %v", disposition, err)
				}
			}

			assertLog(t, receive(t, beforeFinish, "確定直前のログ"), started, failed)
			if tt.finishErr == nil {
				s.awaitFinished(t, job.ID)
				stop()
			}
			if err := r.wait(t); !errors.Is(err, tt.finishErr) {
				t.Fatalf("Run = %v, want %v", err, tt.finishErr)
			}
			if tt.finishErr != nil {
				assertLog(t, out.String(), started, failed, logEvent{
					"event": "worker_fault", "job_id": job.ID,
					"cause": "worker: 結果を確定できないため停止: finish: queue commit not confirmed\njob is not terminal",
				})
				return
			}
			assertState(t, getJob(t, s, job.ID), tt.finalState, tt.finalCode)
			assertLog(t, out.String(), started, failed, finishedLog(job.ID, tt.finalState, tt.finalCode))
		})
	}
}

func TestWorkerFaultLogIdentifiesOnlyClaimedJobs(t *testing.T) {
	const (
		claimCause  = "claim: queue commit not confirmed"
		getCause    = "get: queue database busy"
		finishCause = "finish: queue commit not confirmed"
		faultPrefix = "worker: 結果を確定できないため停止: "
	)
	tests := []struct {
		name, cause                 string
		claimErr, getErr, finishErr error
		finishAttempt, wantJobID    bool
	}{
		{name: "claim commit", claimErr: fmt.Errorf("claim: %w", queue.ErrCommit), cause: "claim: " + claimCause},
		{name: "claim その他", claimErr: errors.New("claim: database closed"), cause: "claim: claim: database closed"},
		{name: "取得後の再照会", getErr: fmt.Errorf("get: %w", queue.ErrBusy), cause: "recheck: " + getCause, wantJobID: true},
		{name: "確定と再照会の両方が失敗", finishAttempt: true, finishErr: fmt.Errorf("finish: %w", queue.ErrCommit),
			getErr: fmt.Errorf("get: %w", queue.ErrBusy), cause: "finish: " + finishCause + "\n" + getCause, wantJobID: true},
		{name: "確定後に未終端", finishAttempt: true, cause: "finish: job is not terminal", wantJobID: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, s, job := logFixture(t)
			var out bytes.Buffer
			if tt.claimErr != nil {
				s.claim = func(context.Context) (queue.Job, error) { return job, tt.claimErr }
			}
			finishing := false
			s.get = func(ctx context.Context, id string) (queue.Job, error) {
				if finishing || !tt.finishAttempt {
					return queue.Job{}, tt.getErr
				}
				return s.Queue.Get(ctx, id)
			}
			s.finish = func(context.Context, string, queue.Outcome) (queue.Job, error) {
				finishing = true
				return queue.Job{ID: job.ID, State: queue.Running}, tt.finishErr
			}
			execute := func(context.Context, jobdef.Invocation, string, string) runner.Result {
				return runner.Result{}
			}
			w := newWorker(t, f, s, nil, withExecutor(execute), withLogBuffer(&out))

			if err := start(t, w).wait(t); !errors.Is(err, worker.ErrFault) {
				t.Fatalf("Run = %v", err)
			}

			fault := logEvent{"event": "worker_fault", "level": "ERROR", "job_id": nil, "cause": faultPrefix + tt.cause}
			if tt.wantJobID {
				fault["job_id"] = job.ID
			}
			if tt.finishAttempt {
				assertLog(t, out.String(), logEvent{"event": "job_started", "job_id": job.ID, "cause": nil}, fault)
			} else {
				assertLog(t, out.String(), fault)
			}
		})
	}
}

func TestClaimBusyLogOncePerEpisode(t *testing.T) {
	f, s, job := logFixture(t)
	var out bytes.Buffer
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	busy := fmt.Errorf("claim: %w", queue.ErrBusy)
	claims := []error{busy, busy, queue.ErrEmpty, queue.ErrEmpty, busy, busy, nil}
	execute := func(context.Context, jobdef.Invocation, string, string) runner.Result {
		return runner.Result{}
	}
	w := newWorker(t, f, s, nil, withExecutor(execute), withLogBuffer(&out))
	index := 0
	s.claim = func(ctx context.Context) (queue.Job, error) {
		if index == len(claims) {
			stop()
			return queue.Job{}, queue.ErrEmpty
		}
		err := claims[index]
		index++
		if err != nil {
			w.Wake()
			return queue.Job{}, err
		}
		return s.Queue.Claim(ctx)
	}

	if err := startWith(ctx, t, stop, w).wait(t); err != nil {
		t.Fatal(err)
	}

	deferred := logEvent{"event": "claim_deferred", "level": "WARN", "operation": "claim", "job_id": nil, "cause": busy.Error()}
	resumed := logEvent{"event": "claim_resumed", "level": "INFO", "operation": "claim", "job_id": nil, "cause": nil}
	assertLog(t, out.String(), deferred, resumed, deferred, resumed,
		logEvent{"event": "job_started", "job_id": job.ID, "cause": nil},
		logEvent{"event": "job_finished", "job_id": job.ID, "state": "succeeded", "cause": nil})
}

func TestCancelCommitFailureLogsFailedRecheck(t *testing.T) {
	f, s, job := logFixture(t)
	var out bytes.Buffer
	s.cancel = func(context.Context, string) (queue.Job, queue.CancelDisposition, error) {
		return queue.Job{}, 0, queue.ErrCommit
	}
	getErr := fmt.Errorf("get: %w", queue.ErrBusy)
	s.get = func(context.Context, string) (queue.Job, error) { return queue.Job{}, getErr }
	w := newWorker(t, f, s, nil, withLogBuffer(&out))

	_, _, err := w.Cancel(t.Context(), job.ID)

	if !errors.Is(err, queue.ErrCommit) {
		t.Fatalf("Cancel = %v", err)
	}
	assertLog(t, out.String(), logEvent{"event": "cancel_recheck_failed", "level": "ERROR", "operation": "cancel_recheck",
		"job_id": job.ID, "cause": getErr.Error()})
}
