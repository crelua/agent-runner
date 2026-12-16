package jobdef_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/crelua/agent-runner/internal/jobdef"
)

// physicalFixture は fixture に、字句上の親と実体上の親が異なる経路を追加する。
//
//	base/a/link -> base/x/y/z（別の深さを指す基底内リンク）
//	base/a/out  -> outside/sub（基底外を指すリンク）
//	base/file   （通常ファイル）
func physicalFixture(t *testing.T) fixture {
	t.Helper()

	f := newFixture(t)
	mustMkdirAll(t, filepath.Join(f.baseDir, "a"))
	mustMkdirAll(t, filepath.Join(f.baseDir, "x", "y", "z"))
	mustMkdirAll(t, filepath.Join(f.root, "outside", "sub"))
	mustSymlink(t, filepath.Join(f.baseDir, "x", "y", "z"), filepath.Join(f.baseDir, "a", "link"))
	mustSymlink(t, filepath.Join(f.root, "outside", "sub"), filepath.Join(f.baseDir, "a", "out"))
	mustWriteFile(t, filepath.Join(f.baseDir, "file"), 0o600)
	return f
}

func TestPrepareResolvesDotDotAfterSymlinkPhysically(t *testing.T) {
	f := physicalFixture(t)
	def := singleJob(t, f, nil)
	tests := []struct {
		name    string
		workDir string
		wantRel string
	}{
		// 字句上は base/a だが、OS はリンク先 base/x/y/z の親を参照する。
		{"parent_of_link_target", "a/link/..", filepath.Join("x", "y")},
		{"sibling_via_link_target", "a/link/../z", filepath.Join("x", "y", "z")},
		// 字句上は基底の親（基底外）だが、OS はリンク先から3階層上の基底自身を参照する。
		{"lexically_outside_physically_base", "a/link/../../..", "."},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inv, err := def.Prepare(validParams, tt.workDir)

			if err != nil {
				t.Fatalf("OS 上で基底内を指す作業ディレクトリが拒否された: %v", err)
			}
			if inv.WorkDir != tt.wantRel {
				t.Errorf("正規化済み相対パスが %q でない: %q", tt.wantRel, inv.WorkDir)
			}
			if inv.Dir != filepath.Join(f.baseDir, tt.wantRel) {
				t.Errorf("作業ディレクトリの実体が一致しない: %q", inv.Dir)
			}
			assertSameEntity(t, f.baseDir+string(filepath.Separator)+tt.workDir, inv.Dir)
		})
	}
}

func TestPrepareRejectsWorkDirUnresolvableBeforeSimplification(t *testing.T) {
	f := physicalFixture(t)
	def := singleJob(t, f, nil)
	tests := []struct {
		name    string
		workDir string
	}{
		// 字句上は base/a（基底内）だが、OS はリンク先 outside/sub の親 outside を参照する。
		{"dotdot_after_outward_link", "a/out/.."},
		// 字句上は base/nested（実在）だが、途中の要素が OS 上で解決できない。
		{"missing_element_then_dotdot", "missing/../nested"},
		{"regular_file_then_dotdot", "file/../nested"},
		{"regular_file_with_trailing_slash", "file/"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inv, err := def.Prepare(validParams, tt.workDir)

			if !errors.Is(err, jobdef.ErrInvalidWorkDir) {
				t.Fatalf("OS 上で基底内のディレクトリを指さない作業ディレクトリが拒否されなかった: %v", err)
			}
			if inv.Dir != "" || inv.WorkDir != "" {
				t.Error("拒否時に起動情報が返った")
			}
		})
	}
}

func TestPrepareStoresPhysicalWorkDirForRevalidation(t *testing.T) {
	f := physicalFixture(t)
	def := singleJob(t, f, nil)
	accepted, err := def.Prepare(validParams, "a/link/..")
	if err != nil {
		t.Fatalf("OS 上で基底内を指す作業ディレクトリが拒否された: %v", err)
	}
	// 保存値はリンクを経由しないため、受付後にリンクが消えても同じ実体を指す。
	if err := os.Remove(filepath.Join(f.baseDir, "a", "link")); err != nil {
		t.Fatal("シンボリックリンクを削除できない")
	}

	again, err := def.Prepare(validParams, accepted.WorkDir)

	if err != nil {
		t.Fatalf("保存した作業ディレクトリの再検査が失敗した: %v", err)
	}
	if again.WorkDir != filepath.Join("x", "y") || again.Dir != filepath.Join(f.baseDir, "x", "y") {
		t.Errorf("再検査で受付時と異なる実体が選ばれた: %q", again.WorkDir)
	}
}

func TestPrepareRejectsStoredPhysicalWorkDirRetargetedOutside(t *testing.T) {
	f := physicalFixture(t)
	def := singleJob(t, f, nil)
	accepted, err := def.Prepare(validParams, "a/link/..")
	if err != nil {
		t.Fatalf("OS 上で基底内を指す作業ディレクトリが拒否された: %v", err)
	}
	y := filepath.Join(f.baseDir, "x", "y")
	if err := os.RemoveAll(y); err != nil {
		t.Fatal("作業ディレクトリを削除できない")
	}
	mustSymlink(t, filepath.Join(f.root, "outside"), y)

	_, err = def.Prepare(validParams, accepted.WorkDir)

	if !errors.Is(err, jobdef.ErrInvalidWorkDir) {
		t.Fatalf("受付後に基底外へ付け替えられた保存値が拒否されなかった: %v", err)
	}
}

func TestParseResolvesConfiguredPathsPhysically(t *testing.T) {
	f := newFixture(t)
	// root/blink -> base/nested/deep。"blink/.." の実体は base/nested、字句上は root。
	mustSymlink(t, filepath.Join(f.baseDir, "nested", "deep"), filepath.Join(f.root, "blink"))
	// root/elink -> bin/inner。"elink/../tool" の実体は bin/tool、字句上は root/tool（別の実行ファイル）。
	mustMkdirAll(t, filepath.Join(f.root, "bin", "inner"))
	mustSymlink(t, filepath.Join(f.root, "bin", "inner"), filepath.Join(f.root, "elink"))
	mustWriteFile(t, filepath.Join(f.root, "tool"), 0o700)
	configuredBase := filepath.Join(f.root, "blink") + string(filepath.Separator) + ".."
	configuredExe := filepath.Join(f.root, "elink") + string(filepath.Separator) + filepath.Join("..", "tool")
	def := singleJob(t, f, func(j map[string]any) {
		j["baseDir"] = configuredBase
		j["executable"] = configuredExe
	})

	inv, err := def.Prepare(validParams, "deep")

	if def.BaseDir() != filepath.Join(f.baseDir, "nested") {
		t.Errorf("基底ディレクトリが記載パスの実体と一致しない: %q", def.BaseDir())
	}
	if def.Executable() != f.executable {
		t.Errorf("固定実行ファイルが記載パスの実体と一致しない: %q", def.Executable())
	}
	assertSameEntity(t, configuredBase, def.BaseDir())
	assertSameEntity(t, configuredExe, def.Executable())
	if err != nil {
		t.Fatalf("実体へ解決した定義で起動情報を作れない: %v", err)
	}
	// 起動名は記載パスのまま渡し、その実体が読込時の実体と同一であることを確認する。
	if inv.Executable != configuredExe || inv.Dir != filepath.Join(f.baseDir, "nested", "deep") {
		t.Errorf("起動情報が記載パスまたはその実体と一致しない: %q, %q", inv.Executable, inv.Dir)
	}
	assertSameEntity(t, inv.Executable, f.executable)
}

func TestParseRejectsConfiguredPathsUnresolvableBeforeSimplification(t *testing.T) {
	f := newFixture(t)
	sep := string(filepath.Separator)
	tests := []struct {
		name  string
		field string
		value string
	}{
		// いずれも字句上の簡約後は実在するパスになるが、途中の要素が OS 上で解決できない。
		{"base_missing_element", "baseDir", f.root + sep + "missing" + sep + ".." + sep + "base"},
		{"base_regular_file_element", "baseDir", f.executable + sep + ".." + sep + ".." + sep + "base"},
		{"executable_missing_element", "executable", f.root + sep + "missing" + sep + ".." + sep + filepath.Join("bin", "tool")},
		{"executable_regular_file_element", "executable", f.executable + sep + ".." + sep + "tool"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			job := f.job()
			job[tt.field] = tt.value

			set, err := jobdef.Parse(encode(t, map[string]any{"job": job}))

			if !errors.Is(err, jobdef.ErrInvalidDefinition) {
				t.Fatalf("OS 上で解決できない記載パスが拒否されなかった: %v", err)
			}
			if set != nil {
				t.Error("拒否時に定義集合が返った")
			}
		})
	}
}

func TestPrepareRejectsRetargetedExecutable(t *testing.T) {
	f := newFixture(t)
	mustMkdirAll(t, filepath.Join(f.root, "bin", "inner"))
	mustMkdirAll(t, filepath.Join(f.root, "other", "inner"))
	mustWriteFile(t, filepath.Join(f.root, "other", "tool"), 0o700)
	link := filepath.Join(f.root, "elink")
	mustSymlink(t, filepath.Join(f.root, "bin", "inner"), link)
	def := singleJob(t, f, func(j map[string]any) {
		j["executable"] = link + string(filepath.Separator) + filepath.Join("..", "tool")
	})
	if err := os.Remove(link); err != nil {
		t.Fatal("シンボリックリンクを削除できない")
	}
	mustSymlink(t, filepath.Join(f.root, "other", "inner"), link)

	_, err := def.Prepare(validParams, "")

	if !errors.Is(err, jobdef.ErrDefinitionUnavailable) {
		t.Fatalf("読込後に別の実体へ付け替えられた実行ファイルで起動情報が返った: %v", err)
	}
}

func TestDigestUsesResolvedConfiguredPaths(t *testing.T) {
	f := newFixture(t)
	mustSymlink(t, filepath.Join(f.baseDir, "nested", "deep"), filepath.Join(f.root, "blink"))
	viaLink := singleJob(t, f, func(j map[string]any) {
		j["baseDir"] = filepath.Join(f.root, "blink") + string(filepath.Separator) + ".."
	})
	direct := singleJob(t, f, func(j map[string]any) { j["baseDir"] = filepath.Join(f.baseDir, "nested") })
	lexical := singleJob(t, f, func(j map[string]any) { j["baseDir"] = f.root })

	if viaLink.Digest() != direct.Digest() {
		t.Error("同じ実体を指す記載パスでダイジェストが異なる")
	}
	if viaLink.Digest() == lexical.Digest() {
		t.Error("字句上の簡約結果と同じダイジェストになった")
	}
}

// assertSameEntity は、簡約前のパスを OS が参照する実体と got が同一であることを確認する。
func assertSameEntity(t *testing.T, raw, got string) {
	t.Helper()

	want, err := os.Stat(raw)
	if err != nil {
		t.Fatal("期待値の根拠とするパスを OS が解決できない")
	}
	info, err := os.Stat(got)
	if err != nil || !os.SameFile(want, info) {
		t.Errorf("OS が簡約前のパスで参照する実体と一致しない: %q", got)
	}
}
