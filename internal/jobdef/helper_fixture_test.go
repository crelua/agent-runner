package jobdef_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/crelua/agent-runner/internal/jobdef"
)

// fixture は実体のある一時ディレクトリ構成とジョブ定義を組み立てる。
type fixture struct {
	root       string
	baseDir    string
	executable string
}

// newFixture は root/base（基底）、root/base2（名前が前方一致する兄弟）、root/outside と
// 実行権限付きの固定実行ファイルを作成する。t.TempDir により終了時に削除される。
func newFixture(t *testing.T) fixture {
	t.Helper()

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal("一時ディレクトリを正規化できない")
	}
	f := fixture{
		root:       root,
		baseDir:    filepath.Join(root, "base"),
		executable: filepath.Join(root, "bin", "tool"),
	}
	for _, dir := range []string{
		f.baseDir,
		filepath.Join(f.baseDir, "nested", "deep"),
		filepath.Join(root, "base2"),
		filepath.Join(root, "outside"),
		filepath.Join(root, "bin"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal("一時ディレクトリを作成できない")
		}
	}
	if err := writeExecutable(f.executable); err != nil {
		t.Fatal("一時実行ファイルを作成できない")
	}
	return f
}

// job は有効な最小ジョブ定義を JSON 用の map として返す。
func (f fixture) job() map[string]any {
	return map[string]any{
		"executable":     f.executable,
		"baseDir":        f.baseDir,
		"args":           []any{"run", "{{mode}}"},
		"stdinTemplate":  "依頼: {{prompt}}\n",
		"parameters":     map[string]any{"mode": []any{"plan", "review"}, "prompt": nil},
		"envAllow":       []any{"PATH", "HOME"},
		"timeoutSeconds": 60,
	}
}

// encode はジョブ種別→定義の map を定義ファイル形式の JSON に変換する。
func encode(t *testing.T, jobs map[string]any) []byte {
	t.Helper()

	data, err := json.Marshal(map[string]any{"jobs": jobs})
	if err != nil {
		t.Fatal("定義を JSON に変換できない")
	}
	return data
}

// mustParse は定義が受理されることを前提に読み込む。
func mustParse(t *testing.T, data []byte) *jobdef.Set {
	t.Helper()

	set, err := jobdef.Parse(data)
	if err != nil {
		t.Fatalf("有効な定義が拒否された: %v", err)
	}
	return set
}

// mustLookup は種別の定義を取得する。
func mustLookup(t *testing.T, set *jobdef.Set, jobType string) *jobdef.Definition {
	t.Helper()

	def, ok := set.Lookup(jobType)
	if !ok {
		t.Fatalf("定義 %q が見つからない", jobType)
	}
	return def
}

// singleJob は fixture の既定定義を変更関数で加工し、種別 "job" として読み込む。
func singleJob(t *testing.T, f fixture, edit func(map[string]any)) *jobdef.Definition {
	t.Helper()

	job := f.job()
	if edit != nil {
		edit(job)
	}
	return mustLookup(t, mustParse(t, encode(t, map[string]any{"job": job})), "job")
}

// unsetEnv はテスト終了時に元の値へ戻したうえで環境変数を未設定にする。
func unsetEnv(t *testing.T, key string) {
	t.Helper()

	t.Setenv(key, "")
	if err := os.Unsetenv(key); err != nil {
		t.Fatalf("環境変数 %s を解除できない", key)
	}
}

// writeExecutable は内容を実行しない前提の実行権限付きファイルを作成する。
func writeExecutable(path string) error {
	return os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700)
}

// mustMkdirAll はテスト用の一時ディレクトリ配下にディレクトリを作成する。
func mustMkdirAll(t *testing.T, dir string) {
	t.Helper()

	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal("一時ディレクトリを作成できない")
	}
}

// mustWriteFile は内容を実行しない前提の通常ファイルを指定権限で作成する。
func mustWriteFile(t *testing.T, path string, mode os.FileMode) {
	t.Helper()

	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o600); err != nil {
		t.Fatal("一時ファイルを作成できない")
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal("一時ファイルの権限を変更できない")
	}
}

// osCanExecute はテストを実行しているユーザーが path を実際に起動できるかを、
// OS に起動させた結果で判定する。製品コードの判定手段（exec.LookPath）とは独立した期待値の根拠とする。
// path は "exit 0" だけのスクリプトであることを前提とし、権限拒否以外の起動失敗はテストの前提崩れとする。
func osCanExecute(t *testing.T, path string) bool {
	t.Helper()

	err := exec.Command(path).Run()
	switch {
	case err == nil:
		return true
	case errors.Is(err, fs.ErrPermission):
		return false
	default:
		t.Fatalf("権限判定の根拠とする起動結果が想定外: %v", err)
		return false
	}
}

// writeNamePrinter は、起動に使われたパスの末尾要素（$0）だけを出力する無害なスクリプトを作成する。
// シンボリックリンク経由で起動すると、リンク先ではなく起動したリンクの名前を出力する。
func writeNamePrinter(t *testing.T, path string) {
	t.Helper()

	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf '%s' \"${0##*/}\"\n"), 0o700); err != nil {
		t.Fatal("起動名を出力する一時実行ファイルを作成できない")
	}
}

// launchName は path を OS に直接起動させ、出力された起動名を返す。
func launchName(t *testing.T, path string) string {
	t.Helper()

	out, err := exec.Command(path).Output()
	if err != nil {
		t.Fatalf("起動名を出力する実行ファイルを起動できない: %v", err)
	}
	return string(out)
}
