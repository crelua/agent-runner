package jobdef_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/crelua/agent-runner/internal/jobdef"
)

// 基底 root/base と大文字小文字だけが異なる表記 root/BASE をリンク先に使う。期待値は、実行環境の
// ファイルシステムが両表記を同一の実体（os.SameFile）と扱うかで決める。大文字小文字を区別しない
// ボリュームでは基底内として受理し、区別するボリュームでは別の実体（基底外）として拒否する。
func TestPrepareWorkDirViaCaseVariantOfBase(t *testing.T) {
	f := newFixture(t)
	mustMkdirAll(t, filepath.Join(f.baseDir, "sub"))
	variant := filepath.Join(f.root, "BASE")
	insensitive := sameEntity(variant, f.baseDir)
	if !insensitive {
		mustMkdirAll(t, filepath.Join(variant, "sub"))
	}
	mustSymlink(t, filepath.Join(variant, "sub"), filepath.Join(f.baseDir, "link"))
	def := singleJob(t, f, nil)

	inv, err := def.Prepare(validParams, "link")

	if !insensitive {
		t.Log("大文字小文字を区別するボリュームのため、別表記を別の実体として拒否する分岐を検証した")
		if !errors.Is(err, jobdef.ErrInvalidWorkDir) {
			t.Fatalf("基底と表記だけ似た別の実体のディレクトリが拒否されなかった: %v", err)
		}
		return
	}
	if err != nil {
		t.Fatalf("基底と同一の実体を指す別表記の配下が拒否された: %v", err)
	}
	if inv.WorkDir != "sub" || inv.Dir != filepath.Join(f.baseDir, "sub") {
		t.Errorf("正規化済み相対パスまたは実体が基底の表記でない: %q, %q", inv.WorkDir, inv.Dir)
	}
	assertSameEntity(t, filepath.Join(variant, "sub"), inv.Dir)
	again, err := def.Prepare(validParams, inv.WorkDir)
	if err != nil || again.WorkDir != inv.WorkDir {
		t.Fatalf("保存した作業ディレクトリの再検査で同じ相対パスにならない: %q, %v", again.WorkDir, err)
	}
	assertSameEntity(t, filepath.Join(variant, "sub"), again.Dir)
}

// sameEntity は、2つのパスを OS が同一の実体として参照するかを返す。どちらかが存在しなければ偽。
func sameEntity(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	return err == nil && os.SameFile(ai, bi)
}
