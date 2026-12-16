package worker

import (
	"fmt"
	"testing"

	"github.com/crelua/agent-runner/internal/queue"
	"github.com/crelua/agent-runner/internal/runner"
)

func TestOutcomeOf(t *testing.T) {
	zero, three := 0, 3
	log := "logs/7.log"
	tests := []struct {
		name      string
		result    runner.Result
		cause     error
		state     queue.State
		errorCode any
	}{
		{name: "成功", result: runner.Result{Started: true, ExitCode: &zero, LogRef: &log}, state: queue.Succeeded},
		{name: "回収後の停止要求でも成功", result: runner.Result{Started: true, ExitCode: &zero, LogRef: &log}, cause: errShutdown, state: queue.Succeeded},
		{name: "非0終了", result: runner.Result{Started: true, ExitCode: &three, ErrorCode: "nonzero_exit", LogRef: &log}, state: queue.Failed, errorCode: "nonzero_exit"},
		{name: "タイムアウト", result: runner.Result{Started: true, ErrorCode: "timeout", LogRef: &log}, state: queue.Failed, errorCode: "timeout"},
		{name: "起動失敗", result: runner.Result{ErrorCode: "start_failed", LogRef: &log}, state: queue.Failed, errorCode: "start_failed"},
		{name: "終了コード0の出力障害", result: runner.Result{Started: true, ExitCode: &zero, ErrorCode: "log_io", LogRef: &log}, state: queue.Failed, errorCode: "log_io"},
		{name: "停止中の出力障害は停止", result: runner.Result{Started: true, ExitCode: &zero, ErrorCode: "log_io", LogRef: &log}, cause: errShutdown, state: queue.Failed, errorCode: "shutdown"},
		{name: "停止による取消", result: runner.Result{Started: true, ErrorCode: "canceled", LogRef: &log}, cause: errShutdown, state: queue.Failed, errorCode: "shutdown"},
		{name: "停止中のタイムアウトは停止", result: runner.Result{Started: true, ErrorCode: "timeout", LogRef: &log}, cause: errShutdown, state: queue.Failed, errorCode: "shutdown"},
		// 取消要求は永続化済みであり、Finish が同じトランザクションで取消として確定する。
		{name: "取消要求による取消", result: runner.Result{Started: true, ErrorCode: "canceled", LogRef: &log}, cause: errCancelRequested, state: queue.Failed, errorCode: "canceled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := outcomeOf(tt.result, tt.cause)

			if got.State != tt.state || fmt.Sprint(value(got.ErrorCode)) != fmt.Sprint(tt.errorCode) {
				t.Fatalf("outcome = %s/%v, want %s/%v", got.State, value(got.ErrorCode), tt.state, tt.errorCode)
			}
			if got.ExitCode != tt.result.ExitCode || got.LogRef != tt.result.LogRef || got.Truncated != tt.result.Truncated {
				t.Fatalf("観測結果が引き継がれない: %+v", got)
			}
		})
	}
}

func value(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}
