// Package runner は検証済みの起動情報から直接子を一度実行し、回収済みの結果と出力参照を返す。
// 定義の再照合、永続取消との調停、結果の永続化は呼び出し元が担う。
package runner

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/crelua/agent-runner/internal/jobdef"
)

// Result は直接子のWaitとログのクローズが完了した実行結果を表す。
// 子の出力や生のOSエラーは含めず、DB・HTTP・サービスログへの流出を防ぐ。
type Result struct {
	Started bool
	// ExitCode は通常終了時の終了コード。未起動・シグナル停止等で取得不能ならnil。
	ExitCode *int
	// ErrorCode は成功時に空、失敗時にstart_failed・nonzero_exit・timeout・log_io、
	// 親contextの取消時にcanceled。取消・shutdownの永続状態への写像は呼び出し元が行う。
	ErrorCode string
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

	file, ref, err := open(dataDir, id)
	if err != nil {
		return Result{ErrorCode: "log_io"}
	}
	defer func() {
		if err := file.Close(); err != nil {
			result.ErrorCode = "log_io"
		}
	}()

	output := &cappedLog{dst: file, cancel: cancel}
	result = runCommand(ctx, newCommand(ctx, inv), output)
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

func runCommand(ctx context.Context, cmd *exec.Cmd, output *cappedLog) Result {
	// 同じ比較可能なWriterを指定するとexecが共通パイプへ直列にコピーする。
	cmd.Stdout = output
	cmd.Stderr = output
	if err := cmd.Start(); err != nil {
		code := "start_failed"
		if ctx.Err() != nil {
			code = contextCode(ctx.Err())
		}
		return Result{ErrorCode: code}
	}

	err := cmd.Wait()
	result := Result{Started: true, Truncated: output.truncated}
	if cmd.ProcessState != nil {
		if code := cmd.ProcessState.ExitCode(); code >= 0 {
			result.ExitCode = &code
		}
	}
	result.ErrorCode = completionCode(ctx.Err(), err, output.err)
	return result
}

func completionCode(ctxErr, waitErr, logErr error) string {
	switch {
	case logErr != nil:
		return "log_io"
	case ctxErr != nil:
		return contextCode(ctxErr)
	case waitErr == nil:
		return ""
	default:
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			return "nonzero_exit"
		}
		// WaitDelay超過を含むパイプ回収障害も、完全な出力を確認できない失敗とする。
		return "log_io"
	}
}

func contextCode(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "canceled"
}
