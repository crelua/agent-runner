package jobdef_test

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrepareKeepsConfiguredLaunchName(t *testing.T) {
	f := newFixture(t)
	writeNamePrinter(t, f.executable)
	mustSymlink(t, f.executable, filepath.Join(f.root, "alias"))
	mustMkdirAll(t, filepath.Join(f.root, "links"))
	mustSymlink(t, f.executable, filepath.Join(f.root, "links", "other-name"))
	tests := []struct {
		name       string
		configured string
		wantName   string
	}{
		{"direct_path", f.executable, "tool"},
		{"symlink_name", filepath.Join(f.root, "alias"), "alias"},
		{"symlink_in_other_dir", filepath.Join(f.root, "links", "other-name"), "other-name"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			def := singleJob(t, f, func(j map[string]any) { j["executable"] = tt.configured })

			inv, err := def.Prepare(validParams, "")

			if err != nil {
				t.Fatalf("起動情報を作れない: %v", err)
			}
			direct := launchName(t, tt.configured)
			if direct != tt.wantName {
				t.Fatalf("前提: 記載パスで直接起動した起動名が %q でない: %q", tt.wantName, direct)
			}
			if got := launchName(t, inv.Executable); got != direct {
				t.Errorf("起動情報での起動名 %q が記載パスでの直接起動 %q と異なる", got, direct)
			}
			if inv.Executable != tt.configured {
				t.Errorf("起動情報の実行ファイルが記載パスでない: %q", inv.Executable)
			}
			if def.Executable() != f.executable {
				t.Errorf("実体のパスが記載パスの実体と一致しない: %q", def.Executable())
			}
			assertSameEntity(t, inv.Executable, f.executable)
		})
	}
}

func TestDigestDistinguishesAliasesOfSameExecutable(t *testing.T) {
	f := newFixture(t)
	writeNamePrinter(t, f.executable)
	alias1 := filepath.Join(f.root, "alias1")
	alias2 := filepath.Join(f.root, "alias2")
	mustSymlink(t, f.executable, alias1)
	mustSymlink(t, f.executable, alias2)
	if launchName(t, alias1) == launchName(t, alias2) {
		t.Fatal("前提: 別名による起動で動作が変わらない")
	}

	viaAlias1 := singleJob(t, f, func(j map[string]any) { j["executable"] = alias1 })
	viaAlias2 := singleJob(t, f, func(j map[string]any) { j["executable"] = alias2 })
	again := singleJob(t, f, func(j map[string]any) { j["executable"] = alias1 })

	if viaAlias1.Digest() == viaAlias2.Digest() {
		t.Error("同じ実体へ向く別名への変更でダイジェストが変わらない")
	}
	if viaAlias1.Digest() != again.Digest() {
		t.Error("同じ記載パス・実体の定義でダイジェストが異なる")
	}
}

func TestDigestChangesWhenConfiguredLinkRetargeted(t *testing.T) {
	f := newFixture(t)
	other := filepath.Join(f.root, "bin", "tool2")
	if err := writeExecutable(other); err != nil {
		t.Fatal("一時実行ファイルを作成できない")
	}
	link := filepath.Join(f.root, "alias")
	mustSymlink(t, f.executable, link)
	before := singleJob(t, f, func(j map[string]any) { j["executable"] = link })
	if err := os.Remove(link); err != nil {
		t.Fatal("シンボリックリンクを削除できない")
	}
	mustSymlink(t, other, link)

	after := singleJob(t, f, func(j map[string]any) { j["executable"] = link })

	if before.Digest() == after.Digest() {
		t.Error("記載パスが同じでも実体が変わった定義でダイジェストが変わらない")
	}
}
