// Command agent-runner は許可リスト型の非対話ジョブを直列に実行するローカルランナーである。
//
// `agent-runner serve` はサービスを起動し、`agent-runner submit` は受付だけを行う。
// 常駐化・自動再起動・ログ保存は OS や親プロセスへ委任し、フォアグラウンドで動作する。
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
)

// 終了コード。
const (
	exitOK      = 0
	exitFailure = 1
	exitUsage   = 2
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run はサブコマンドを解釈して実行し、終了コードを返す。
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "submit" {
		return runSubmit(args[1:], stdout, stderr)
	}
	if len(args) != 1 || args[0] != "serve" {
		// 引数は秘密値を含み得るため、使い方だけを表示してエコーしない。
		_, _ = fmt.Fprintln(stderr, "usage: agent-runner serve")
		return exitUsage
	}

	logger := slog.New(slog.NewJSONHandler(stderr, nil))
	// 停止処理中もシグナルの購読を維持し、2回目のシグナルで既定動作（即時終了）に戻さない。
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return serve(ctx, logger)
}
