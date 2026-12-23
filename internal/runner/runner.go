// Package runner は検証済みの起動情報から直接子を一度実行し、回収済みの結果と出力参照を返す。
// 定義の再照合、永続取消との調停、結果の永続化は呼び出し元が担う。
package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/crelua/agent-runner/internal/jobdef"
)

// Result は直接子のWaitとログのクローズが完了した実行結果を表す。
// 子の出力はログファイルに保存する。
type Result struct {
	Started bool
	// ExitCode は通常終了時の終了コード。未起動・シグナル停止等で取得不能ならnil。
	ExitCode *int
	// ErrorCode は成功時に空、失敗時にstart_failed・nonzero_exit・timeout・log_io、
	// 親contextの取消時にcanceled。取消・shutdownの永続状態への写像は呼び出し元が行う。
	ErrorCode string
	// Cause は start_failed・log_io の運用ログ用診断で、他の結果では空になる。
	// OS のエラーとパスを含むことがある。
	// 引数、標準入力、環境変数の値、子の出力は含めない。DB・HTTP 応答には使用しない。
	Cause string
	// LogRef は作成したログのデータディレクトリ相対参照。作成不能ならnil。
	LogRef    *string
	Truncated bool
}

type logOpener func(dataDir, id string) (io.WriteCloser, string, error)

// Execute は直前のDefinition.Prepareで検証済みのinvを、シェルを経由せず一度だけ実行する。
// idはQueueの正規十進ID、dataDirは所有者専用の絶対パスとする。環境は子の起動時に
// inv.EnvAllowにある名前だけを親から取得する。出力障害時も直接子を停止・回収してから返す。
// 孫の停止は保証せず、継承パイプの待機はWaitDelayで制限する。
func Execute(ctx context.Context, inv jobdef.Invocation, id, dataDir string) Result {
	return execute(ctx, inv, id, dataDir, openLog)
}

func execute(ctx context.Context, inv jobdef.Invocation, id, dataDir string, open logOpener) (result Result) {
	ctx, cancel := context.WithTimeout(ctx, inv.Timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		result.ErrorCode = contextCode(err)
		return result
	}

	cmd := newCommand(ctx, inv)
	values := newRedactValues(cmd.Env, inv.EnvRedact)
	file, ref, err := open(dataDir, id)
	if err != nil {
		return Result{ErrorCode: "log_io", Cause: values.diagnostic(fmt.Sprintf("open job log: %v", err))}
	}
	var cause error
	defer func() {
		if err := file.Close(); err != nil {
			result.ErrorCode = "log_io"
			cause = errors.Join(cause, fmt.Errorf("close job log: %w", err))
		}
		if result.ErrorCode == "start_failed" || result.ErrorCode == "log_io" {
			result.Cause = values.diagnostic(cause.Error())
		}
	}()

	output := &cappedLog{dst: file, cancel: cancel}
	result, cause = runCommand(ctx, cmd, output, values)
	result.LogRef = &ref
	return result
}

func newCommand(ctx context.Context, inv jobdef.Invocation) *exec.Cmd {
	cmd := exec.CommandContext(ctx, inv.Executable, inv.Args...)
	cmd.Dir = inv.Dir
	cmd.WaitDelay = 2 * time.Second
	// nilは親環境の全継承とPWDの暗黙補完を招くため、空でも非nilを維持する。
	cmd.Env = make([]string, 0, len(inv.EnvAllow))
	for _, name := range inv.EnvAllow {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	if inv.HasStdin {
		cmd.Stdin = strings.NewReader(inv.Stdin)
	}
	return cmd
}

// runCommand はクローズ後に分類を確定できるよう、診断を結果と別に返す。
func runCommand(ctx context.Context, cmd *exec.Cmd, output *cappedLog, values redactValues) (Result, error) {
	var writer io.Writer = output
	redacted := &redactingLog{dst: output, values: values}
	if len(values) != 0 {
		writer = redacted
	}
	// 同じ比較可能なWriterを指定するとexecが共通パイプへ直列にコピーする。
	cmd.Stdout = writer
	cmd.Stderr = writer
	if err := cmd.Start(); err != nil {
		code := "start_failed"
		if ctxErr := ctx.Err(); ctxErr != nil {
			code = contextCode(ctxErr)
			if errors.Is(err, ctxErr) {
				return Result{ErrorCode: code}, nil
			}
		}
		// cmd.String や ExitError の出力は使わず、Start 自体の診断だけを保持する。
		return Result{ErrorCode: code}, fmt.Errorf("start command: %w", err)
	}

	err := cmd.Wait()
	ctxErr := ctx.Err()
	// Wait の後ならコピー処理は終了済みで、末尾とログ結果を確定できる。
	redacted.finish()
	result := Result{Started: true, Truncated: output.truncated}
	if cmd.ProcessState != nil {
		if code := cmd.ProcessState.ExitCode(); code >= 0 {
			result.ExitCode = &code
		}
	}
	var cause error
	result.ErrorCode, cause = commandCompletion(ctxErr, err, output.err)
	return result, cause
}

func commandCompletion(ctxErr, waitErr, writeErr error) (string, error) {
	var exitErr *exec.ExitError
	var waitCause error
	var code string
	switch {
	case waitErr == nil:
	case errors.As(waitErr, &exitErr):
		code = "nonzero_exit"
	case ctxErr != nil && errors.Is(waitErr, ctxErr):
	case writeErr != nil && errors.Is(waitErr, writeErr):
		// Wait が返したコピーエラーが書込エラーと同じなら、一度だけ記録する。
	default:
		// WaitDelay超過を含むパイプ回収障害も、完全な出力を確認できない失敗とする。
		code = "log_io"
		waitCause = fmt.Errorf("wait for command: %w", waitErr)
	}
	if writeErr != nil {
		return "log_io", errors.Join(fmt.Errorf("write job log: %w", writeErr), waitCause)
	}
	if ctxErr != nil {
		return contextCode(ctxErr), waitCause
	}
	return code, waitCause
}

func contextCode(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "canceled"
}
