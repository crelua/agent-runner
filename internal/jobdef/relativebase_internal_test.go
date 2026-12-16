package jobdef

import (
	"os"
	"path/filepath"
	"testing"
)

// procRootAlias は Linux で "/" と同一の実体を指す別表記。シンボリックリンクを解決しない文字列の
// まま relativeToBase に渡し、基底と表記は異なるがファイルシステム上は同一の実体である祖先を
// 再現する（大文字小文字を区別しないボリューム上の表記差を、それを持たない環境で代替する）。
const procRootAlias = "/proc/self/root"

func TestRelativeToBaseAcceptsOtherSpellingOfSameEntity(t *testing.T) {
	if _, err := os.Stat(procRootAlias); err != nil {
		t.Skip("同一実体の別表記を作れない環境のため省略")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal("一時ディレクトリを正規化できない")
	}
	base := filepath.Join(root, "base")
	for _, dir := range []string{filepath.Join(base, "sub", "deep"), filepath.Join(root, "base2", "sub")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal("一時ディレクトリを作成できない")
		}
	}
	tests := []struct {
		name    string
		path    string
		wantRel string
		wantOK  bool
	}{
		{"base_itself", procRootAlias + base, ".", true},
		{"nested", procRootAlias + filepath.Join(base, "sub", "deep"), filepath.Join("sub", "deep"), true},
		{"sibling_with_prefix_name", procRootAlias + filepath.Join(root, "base2", "sub"), "", false},
		{"parent_of_base", procRootAlias + root, "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rel, ok := relativeToBase(base, tt.path)

			if ok != tt.wantOK || rel != tt.wantRel {
				t.Fatalf("結果が (%q, %v) でない: (%q, %v)", tt.wantRel, tt.wantOK, rel, ok)
			}
			if !ok {
				return
			}
			want, err := os.Stat(tt.path)
			if err != nil {
				t.Fatal("期待値の根拠とするパスを OS が解決できない")
			}
			got, err := os.Stat(filepath.Join(base, rel))
			if err != nil || !os.SameFile(want, got) {
				t.Errorf("基底からの相対パスが同じ実体を指さない: %q", rel)
			}
		})
	}
}
