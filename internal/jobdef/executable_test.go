package jobdef_test

import (
	"errors"
	"os"
	"testing"

	"github.com/crelua/agent-runner/internal/jobdef"
)

// 実行ビットの有無と、テストを実行するユーザーが実際に起動できるかが異なり得る権限。
// 期待値は osCanExecute（OS に起動させた結果）から求める。非特権ユーザーが所有者なら
// 0610・0601 は起動できないが、特権ユーザーではいずれかの実行ビットがあれば起動できる。
var executableModes = []struct {
	name string
	mode os.FileMode
}{
	{"owner_only", 0o700},
	{"group_only_without_owner", 0o610},
	{"other_only_without_owner", 0o601},
	{"no_exec_bits", 0o600},
}

func TestParseChecksRunnerCanExecute(t *testing.T) {
	for _, tt := range executableModes {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			mustWriteFile(t, f.executable, tt.mode)
			want := osCanExecute(t, f.executable)
			logIfIndistinguishable(t, tt.mode, want)

			set, err := jobdef.Parse(encode(t, map[string]any{"job": f.job()}))

			if want && err != nil {
				t.Fatalf("runner が起動できる実行ファイルが拒否された: %v", err)
			}
			if !want && (!errors.Is(err, jobdef.ErrInvalidDefinition) || set != nil) {
				t.Fatalf("runner が起動できない実行ファイルが ErrInvalidDefinition で拒否されなかった: %v", err)
			}
		})
	}
}

func TestPrepareChecksRunnerCanExecuteAfterLoad(t *testing.T) {
	for _, tt := range executableModes {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			def := singleJob(t, f, nil)
			if err := os.Chmod(f.executable, tt.mode); err != nil {
				t.Fatal("実行権限を変更できない")
			}
			want := osCanExecute(t, f.executable)
			logIfIndistinguishable(t, tt.mode, want)

			_, err := def.Prepare(validParams, "")

			if want && err != nil {
				t.Fatalf("runner が起動できる実行ファイルで起動情報が返らなかった: %v", err)
			}
			if !want && !errors.Is(err, jobdef.ErrDefinitionUnavailable) {
				t.Fatalf("読込後に起動できなくなった実行ファイルが ErrDefinitionUnavailable で拒否されなかった: %v", err)
			}
		})
	}
}

// logIfIndistinguishable は、実行ビットはあるのに所有者の実行ビットがない権限を、
// 実行ユーザーが特権を持つため起動できてしまい、両者の差を識別できない環境であることを記録する。
func logIfIndistinguishable(t *testing.T, mode os.FileMode, canExecute bool) {
	t.Helper()

	if canExecute && mode&0o100 == 0 {
		t.Log("実行ユーザーが所有者の実行ビットなしで起動できるため、実行ビットと実行可否の差は識別できない（非特権ユーザーで要確認）")
	}
}
