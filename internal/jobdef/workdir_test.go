package jobdef_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crelua/agent-runner/internal/jobdef"
)

var validParams = map[string]string{"mode": "plan", "prompt": "p"}

func TestPrepareResolvesWorkDirInsideBase(t *testing.T) {
	f := newFixture(t)
	inside := filepath.Join(f.baseDir, "nested", "link-inside")
	if err := os.Symlink(filepath.Join(f.baseDir, "nested", "deep"), inside); err != nil {
		t.Fatal("シンボリックリンクを作成できない")
	}
	def := singleJob(t, f, nil)
	tests := []struct {
		name    string
		workDir string
		wantRel string
	}{
		{"omitted_is_base", "", "."},
		{"base_itself", ".", "."},
		{"nested", "nested/deep", filepath.Join("nested", "deep")},
		{"trailing_slash", "nested/", "nested"},
		{"redundant_elements", "./nested//deep/../deep", filepath.Join("nested", "deep")},
		{"dotdot_back_inside", "nested/../nested", "nested"},
		{"symlink_within_base", "nested/link-inside", filepath.Join("nested", "deep")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inv, err := def.Prepare(validParams, tt.workDir)

			if err != nil {
				t.Fatalf("基底内の作業ディレクトリが拒否された: %v", err)
			}
			if inv.WorkDir != tt.wantRel {
				t.Errorf("正規化済み相対パスが %q でない: %q", tt.wantRel, inv.WorkDir)
			}
			if inv.Dir != filepath.Join(f.baseDir, tt.wantRel) {
				t.Errorf("作業ディレクトリの実体が一致しない: %q", inv.Dir)
			}
		})
	}
}

func TestPrepareRejectsWorkDirOutsideBase(t *testing.T) {
	f := newFixture(t)
	mustSymlink(t, filepath.Join(f.root, "outside"), filepath.Join(f.baseDir, "escape"))
	mustSymlink(t, filepath.Join(f.root, "base2"), filepath.Join(f.baseDir, "sibling-link"))
	mustSymlink(t, f.root, filepath.Join(f.baseDir, "nested", "up"))
	mustSymlink(t, filepath.Join(f.baseDir, "nowhere"), filepath.Join(f.baseDir, "dangling"))
	if err := os.WriteFile(filepath.Join(f.baseDir, "file"), []byte("x"), 0o600); err != nil {
		t.Fatal("一時ファイルを作成できない")
	}
	def := singleJob(t, f, nil)
	tests := []struct {
		name    string
		workDir string
	}{
		{"absolute_inside", filepath.Join(f.baseDir, "nested")},
		{"absolute_outside", filepath.Join(f.root, "outside")},
		{"parent", ".."},
		{"sibling_prefix", "../base2"},
		{"outside_via_dotdot", "nested/../../outside"},
		{"outward_symlink", "escape"},
		{"outward_symlink_child", "escape/."},
		{"sibling_prefix_symlink", "sibling-link"},
		{"symlink_to_ancestor", "nested/up/outside"},
		{"dangling_symlink", "dangling"},
		{"nonexistent", "missing"},
		{"regular_file", "file"},
		{"nul_byte", "nested\x00"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inv, err := def.Prepare(validParams, tt.workDir)

			if !errors.Is(err, jobdef.ErrInvalidWorkDir) {
				t.Fatalf("基底外・不正な作業ディレクトリが ErrInvalidWorkDir で拒否されなかった: %v", err)
			}
			if inv.Dir != "" || inv.Args != nil {
				t.Error("拒否時に起動情報が返った")
			}
			if strings.Contains(err.Error(), f.root) {
				t.Error("拒否時の診断に絶対パスが含まれた")
			}
		})
	}
}

func TestPrepareRejectsExecutableRemovedAfterLoad(t *testing.T) {
	f := newFixture(t)
	def := singleJob(t, f, nil)
	if err := os.Remove(f.executable); err != nil {
		t.Fatal("一時実行ファイルを削除できない")
	}

	_, err := def.Prepare(validParams, "")

	if !errors.Is(err, jobdef.ErrDefinitionUnavailable) {
		t.Fatalf("実体が失われた実行ファイルで起動情報が返った: %v", err)
	}
}

func TestPrepareRejectsExecutableNoLongerExecutable(t *testing.T) {
	f := newFixture(t)
	def := singleJob(t, f, nil)
	if err := os.Chmod(f.executable, 0o600); err != nil {
		t.Fatal("実行権限を変更できない")
	}

	_, err := def.Prepare(validParams, "")

	if !errors.Is(err, jobdef.ErrDefinitionUnavailable) {
		t.Fatalf("実行権限を失った実行ファイルで起動情報が返った: %v", err)
	}
}

func TestPrepareRejectsRetargetedBaseDir(t *testing.T) {
	f := newFixture(t)
	link := filepath.Join(f.root, "base-link")
	mustSymlink(t, f.baseDir, link)
	def := singleJob(t, f, func(j map[string]any) { j["baseDir"] = link })
	if err := os.Remove(link); err != nil {
		t.Fatal("シンボリックリンクを削除できない")
	}
	mustSymlink(t, filepath.Join(f.root, "outside"), link)

	_, err := def.Prepare(validParams, "")

	if !errors.Is(err, jobdef.ErrDefinitionUnavailable) {
		t.Fatalf("付け替えられた基底ディレクトリで起動情報が返った: %v", err)
	}
}

func TestPrepareRejectsRemovedBaseDir(t *testing.T) {
	f := newFixture(t)
	def := singleJob(t, f, nil)
	if err := os.RemoveAll(f.baseDir); err != nil {
		t.Fatal("基底ディレクトリを削除できない")
	}

	_, err := def.Prepare(validParams, "")

	if !errors.Is(err, jobdef.ErrDefinitionUnavailable) {
		t.Fatalf("削除された基底ディレクトリで起動情報が返った: %v", err)
	}
}

func TestPrepareRevalidatesStoredWorkDir(t *testing.T) {
	f := newFixture(t)
	def := singleJob(t, f, nil)
	inv, err := def.Prepare(validParams, "nested/deep")
	if err != nil {
		t.Fatalf("基底内の作業ディレクトリが拒否された: %v", err)
	}
	deep := filepath.Join(f.baseDir, "nested", "deep")
	if err := os.Remove(deep); err != nil {
		t.Fatal("作業ディレクトリを削除できない")
	}
	mustSymlink(t, filepath.Join(f.root, "outside"), deep)

	_, err = def.Prepare(validParams, inv.WorkDir)

	if !errors.Is(err, jobdef.ErrInvalidWorkDir) {
		t.Fatalf("投入後に基底外へ付け替えられた作業ディレクトリが拒否されなかった: %v", err)
	}
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()

	if err := os.Symlink(target, link); err != nil {
		t.Fatal("シンボリックリンクを作成できない")
	}
}
