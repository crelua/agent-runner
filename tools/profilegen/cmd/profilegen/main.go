// profilegen は管理用設定からジョブ定義・認可表を生成し、既存の生成物を照合する。
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/crelua/agent-runner/tools/profilegen"
)

const usage = `使用方法:
  profilegen generate -config profiles.json -dir NEW_DIR
  profilegen check    -config profiles.json -dir CANDIDATE_DIR
  profilegen generate -config profiles.json -agent NAME > sample.jobs.json
  profilegen check    -config profiles.json -agent NAME -file sample.jobs.json

ペアの生成先は管理者が保護する非稼働ディレクトリの新規パスを指定する。
-agent は配布サンプル用の jobs だけを投影し、実行ファイル等のパスを解決しない。
stdinTemplate の {{job_type}} は具体 type に置換され、{{issue_number}} は投入時に展開される。`

var errUsage = errors.New("コマンドまたは引数が不正")

func main() {
	args := os.Args[1:]
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		if _, err := fmt.Fprintln(os.Stdout, usage); err != nil {
			os.Exit(1)
		}
		return
	}
	if err := run(args, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "profilegen:", err)
		if errors.Is(err, errUsage) {
			fmt.Fprintln(os.Stderr, usage)
		}
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	if len(args) == 0 || (args[0] != "generate" && args[0] != "check") {
		return errUsage
	}
	mode := args[0]
	flags := flag.NewFlagSet(mode, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	config := flags.String("config", "", "管理者の JSON 設定")
	dir := flags.String("dir", "", "ペアの生成・照合先")
	agent := flags.String("agent", "", "投影先の agent 識別子")
	file := flags.String("file", "", "照合する配布サンプル")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *config == "" {
		return errUsage
	}

	if *agent == "" && *dir != "" && *file == "" {
		if mode == "generate" {
			return profilegen.Generate(*config, *dir)
		}
		return profilegen.Check(*config, *dir)
	}
	if *agent != "" && *dir == "" {
		return runProjection(mode, *config, *agent, *file, out)
	}
	return errUsage
}

func runProjection(mode, config, agent, file string, out io.Writer) error {
	if mode == "check" && file != "" {
		return profilegen.CheckProjection(config, agent, file)
	}
	if mode == "generate" && file == "" {
		data, err := profilegen.Project(config, agent)
		if err != nil {
			return err
		}
		if _, err := out.Write(data); err != nil {
			return errors.New("配布サンプルを標準出力に書き込めない")
		}
		return nil
	}
	return errUsage
}
