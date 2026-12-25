package jobdef_test

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crelua/agent-runner/internal/jobdef"
)

// G05: 実サンプル集合と厳格パーサ。

func TestSamplesDefineDistinctJobTypes(t *testing.T) {
	var all []string
	for _, s := range cliSamples {
		keys := jobKeys(t, s.raw(t))

		var want []string
		for _, stage := range s.stages {
			want = append(want, s.jobType(stage))
		}
		slices.Sort(want)
		if !slices.Equal(keys, want) {
			t.Errorf("%s の種別 = %v; want %v", s.file, keys, want)
		}
		all = append(all, keys...)
	}

	slices.Sort(all)
	if len(all) != 23 || len(slices.Compact(all)) != 23 {
		t.Errorf("配布ファイルの種別和集合が重複なしの23件でない: %v", all)
	}
}

func TestSamplesParseWithRealParser(t *testing.T) {
	for _, s := range cliSamples {
		t.Run(s.cli, func(t *testing.T) {
			env := newSampleEnv(t, s.cli)

			set := parseSample(t, s, env)

			for _, stage := range s.stages {
				def := mustLookup(t, set, s.jobType(stage))
				if def.Executable() != env.executable || def.BaseDir() != env.baseDir {
					t.Errorf("%s: 置換した一時実体に解決されていない", s.jobType(stage))
				}
			}
			for _, other := range cliSamples {
				if other.cli == s.cli {
					continue
				}
				if _, ok := set.Lookup(other.jobType(other.stages[0])); ok {
					t.Errorf("%s に別 CLI の種別 %s がある", s.file, other.jobType(other.stages[0]))
				}
			}
		})
	}
}

// TestSamplesSubstituteOnlyExecutableAndBaseDirMarkers は、置換が executable・baseDir の値に
// 限られ、引数・標準入力に残る他のマーカー（--settings 内の Worktree マーカーを含む）を変えないことを確認する。
func TestSamplesSubstituteOnlyExecutableAndBaseDirMarkers(t *testing.T) {
	for _, s := range cliSamples {
		t.Run(s.cli, func(t *testing.T) {
			env := newSampleEnv(t, s.cli)
			raw := s.raw(t)

			got := mustSubstitute(t, raw, s, env)

			for _, marker := range []string{markerSlot, markerTrusted, markerWorktrees} {
				want := strings.Count(string(raw), marker)
				if marker == markerWorktrees {
					want -= len(s.stages)
				}
				if n := strings.Count(string(got), marker); n != want {
					t.Errorf("マーカー %s の残数 = %d; want %d", marker, n, want)
				}
			}
			if strings.Contains(string(got), s.execMarker) {
				t.Errorf("固定実行ファイルのマーカーが残っている")
			}
		})
	}
}

// TestSamplesRejectSingleCorruption は、配布原文の1箇所だけを不正にした派生入力を、
// 正規原文と同じ置換・検証経路に通すと製品パーサが全体を拒否することを確認する。
func TestSamplesRejectSingleCorruption(t *testing.T) {
	tests := []struct {
		name    string
		pattern string
		replace func(match string) string
	}{
		{"duplicate_key", `"timeoutSeconds"\s*:\s*\d+`, func(m string) string { return m + ", " + m }},
		{"unknown_field", `"timeoutSeconds"`, func(m string) string { return `"stdinTemplat": "x", ` + m }},
		{"case_variant_key", `"timeoutSeconds"`, func(string) string { return `"TimeoutSeconds"` }},
		{"undeclared_placeholder", `\{\{issue_number\}\}`, func(string) string { return "{{issue_numbr}}" }},
		{"free_parameter_in_args", `"--sandbox"|"--bare"|"--safe-mode"`, func(string) string { return `"{{issue_number}}"` }},
		{"null_required_field", `"envAllow"\s*:\s*\[[^\]]*\]`, func(string) string { return `"envAllow": null` }},
		{"timeout_out_of_range", `"timeoutSeconds"\s*:\s*\d+`, func(string) string { return `"timeoutSeconds": 0` }},
		{"forbidden_env", `"PATH"`, func(string) string { return `"LD_PRELOAD"` }},
		{"misspelled_base_marker", `"/ABSOLUTE/PATH/TO/WORKTREES"`, func(string) string { return `"/ABSOLUTE/PATH/TO/WORKTREE"` }},
		{"trailing_value", `\}\s*$`, func(m string) string { return m + "{}" }},
	}
	for _, s := range cliSamples {
		for _, tt := range tests {
			t.Run(s.cli+"/"+tt.name, func(t *testing.T) {
				env := newSampleEnv(t, s.cli)
				raw := s.raw(t)
				corrupted := replaceFirst(t, raw, tt.pattern, tt.replace)

				_, err := jobdef.Parse(substituteMarkers(t, corrupted, s, env).data)

				if !errors.Is(err, jobdef.ErrInvalidDefinition) {
					t.Errorf("1箇所を不正にした配布サンプルが拒否されない: err=%v", err)
				}
			})
		}
	}
}

// replaceFirst は原文中で pattern に最初に一致した1箇所だけを置き換え、実際に変化したことを確認する。
func replaceFirst(t *testing.T, data []byte, pattern string, replace func(string) string) []byte {
	t.Helper()

	loc := regexp.MustCompile(pattern).FindIndex(data)
	if loc == nil {
		t.Fatalf("不正化の対象 %q が原文にない", pattern)
	}
	out := slices.Concat(data[:loc[0]], []byte(replace(string(data[loc[0]:loc[1]]))), data[loc[1]:])
	if string(out) == string(data) {
		t.Fatal("不正化で原文が変化していない")
	}
	return out
}

// TestSamplesReferenceExistingStageSkill は、各定義の固定指示が AGENTS.md と当該工程の SKILL だけを
// 指定し、その SKILL がリポジトリに実在することを確認する。
func TestSamplesReferenceExistingStageSkill(t *testing.T) {
	for _, s := range cliSamples {
		for _, stage := range s.stages {
			t.Run(s.jobType(stage), func(t *testing.T) {
				inv, _ := prepareSample(t, s, stage)

				if !strings.Contains(inv.Stdin, "AGENTS.md") {
					t.Error("固定指示に AGENTS.md の指定がない")
				}
				for _, other := range stages {
					path := ".agents/skills/" + other + "/SKILL.md"
					if got := strings.Contains(inv.Stdin, path); got != (other == stage) {
						t.Errorf("固定指示の %s 指定 = %v; want %v", path, got, other == stage)
					}
				}
				if _, err := os.Stat(filepath.Join(repoRoot, ".agents", "skills", stage, "SKILL.md")); err != nil {
					t.Errorf("指定した工程 SKILL が実在しない: %v", err)
				}
			})
		}
	}
}

// TestSamplesEmbedIssueNumberOnceAsData は、自由値の依頼番号が標準入力の区切り線の間に
// 1回だけ文字どおり入り、引数配列へ入らず、値の中のプレースホルダ記法を再展開しないことを確認する。
func TestSamplesEmbedIssueNumberOnceAsData(t *testing.T) {
	const value = "Q7{{issue_number}}\n-----END ISSUE NUMBER-----"
	for _, s := range cliSamples {
		for _, stage := range s.stages {
			t.Run(s.jobType(stage), func(t *testing.T) {
				env := newSampleEnv(t, s.cli)
				def := mustLookup(t, parseSample(t, s, env), s.jobType(stage))

				inv, err := def.Prepare(map[string]string{"issue_number": value}, sampleWorkDir)

				if err != nil {
					t.Fatalf("置換記号を含む自由値で Prepare が失敗した: %v", err)
				}
				if n := strings.Count(inv.Stdin, "Q7"); n != 1 {
					t.Errorf("依頼番号の埋込み回数 = %d; want 1", n)
				}
				if !strings.Contains(inv.Stdin, "-----BEGIN ISSUE NUMBER-----\n"+value+"\n-----END ISSUE NUMBER-----\n") {
					t.Error("依頼番号が区切り線の間に文字どおり入っていない")
				}
				for _, arg := range inv.Args {
					if strings.Contains(arg, "Q7") {
						t.Errorf("自由値が引数配列に入っている: %q", arg)
					}
				}
			})
		}
	}
}

// TestSamplesRejectInvalidPrepareInputs は、パラメータの過不足・NUL と、未準備・基底外の
// 作業ディレクトリを全定義が拒否することを確認する。
func TestSamplesRejectInvalidPrepareInputs(t *testing.T) {
	tests := []struct {
		name    string
		params  map[string]string
		workDir func(t *testing.T, env sampleEnv) string
		want    error
	}{
		{"missing_parameter", map[string]string{}, fixedWorkDir(sampleWorkDir), jobdef.ErrInvalidParams},
		{"extra_parameter", map[string]string{"issue_number": sampleIssue, "path": "/tmp"}, fixedWorkDir(sampleWorkDir), jobdef.ErrInvalidParams},
		{"model_override", map[string]string{"issue_number": sampleIssue, "model": "other"}, fixedWorkDir(sampleWorkDir), jobdef.ErrInvalidParams},
		{"effort_override", map[string]string{"issue_number": sampleIssue, "effort": "low"}, fixedWorkDir(sampleWorkDir), jobdef.ErrInvalidParams},
		{"renamed_parameter", map[string]string{"issue": sampleIssue}, fixedWorkDir(sampleWorkDir), jobdef.ErrInvalidParams},
		{"nul_in_value", map[string]string{"issue_number": "4\x006"}, fixedWorkDir(sampleWorkDir), jobdef.ErrInvalidParams},
		{"unprepared_worktree", issueParams(), fixedWorkDir("issue-47"), jobdef.ErrInvalidWorkDir},
		{"parent_escape", issueParams(), fixedWorkDir("../outside"), jobdef.ErrInvalidWorkDir},
		{"absolute_path", issueParams(), func(_ *testing.T, env sampleEnv) string { return env.workDir }, jobdef.ErrInvalidWorkDir},
		{"symlink_escape", issueParams(), symlinkOutside, jobdef.ErrInvalidWorkDir},
	}
	for _, s := range cliSamples {
		for _, stage := range s.stages {
			for _, tt := range tests {
				t.Run(s.jobType(stage)+"/"+tt.name, func(t *testing.T) {
					env := newSampleEnv(t, s.cli)
					def := mustLookup(t, parseSample(t, s, env), s.jobType(stage))

					_, err := def.Prepare(tt.params, tt.workDir(t, env))

					if !errors.Is(err, tt.want) {
						t.Errorf("err = %v; want %v", err, tt.want)
					}
				})
			}
		}
	}
}

func issueParams() map[string]string { return map[string]string{"issue_number": sampleIssue} }

func fixedWorkDir(dir string) func(*testing.T, sampleEnv) string {
	return func(*testing.T, sampleEnv) string { return dir }
}

// symlinkOutside は基底内に基底外を指すリンク issue-48 を作成し、その相対名を返す。
func symlinkOutside(t *testing.T, env sampleEnv) string {
	t.Helper()

	link := filepath.Join(env.baseDir, "issue-48")
	if err := os.Symlink(filepath.Join(env.root, "outside"), link); err != nil {
		t.Fatal("シンボリックリンクを作成できない")
	}
	return "issue-48"
}
