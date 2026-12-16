package jobdef_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crelua/agent-runner/internal/jobdef"
)

func TestParseAcceptsDefinition(t *testing.T) {
	f := newFixture(t)

	def := singleJob(t, f, nil)

	if def.Type() != "job" {
		t.Error("種別名が定義のキーと一致しない")
	}
	if def.Executable() != f.executable {
		t.Error("固定実行ファイルが定義どおりでない")
	}
	if def.BaseDir() != f.baseDir {
		t.Error("基底ディレクトリが正規化済みの実体と一致しない")
	}
	if got := def.EnvAllow(); len(got) != 2 || got[0] != "PATH" || got[1] != "HOME" {
		t.Errorf("envAllow が定義順で返らない: %v", got)
	}
	if def.Timeout() != 60*time.Second {
		t.Error("timeoutSeconds が秒として解釈されない")
	}
}

func TestParseAcceptsTimeoutBoundaries(t *testing.T) {
	f := newFixture(t)
	for _, seconds := range []int{1, 86400} {
		def := singleJob(t, f, func(j map[string]any) { j["timeoutSeconds"] = seconds })

		if def.Timeout() != time.Duration(seconds)*time.Second {
			t.Errorf("timeoutSeconds=%d が受理値と一致しない", seconds)
		}
	}
}

func TestParseAcceptsOptionalShapes(t *testing.T) {
	f := newFixture(t)
	tests := []struct {
		name string
		edit func(map[string]any)
	}{
		{"no_stdin_template", func(j map[string]any) {
			delete(j, "stdinTemplate")
			j["parameters"] = map[string]any{"mode": []any{"plan"}}
		}},
		{"empty_args_and_parameters", func(j map[string]any) {
			j["args"] = []any{}
			j["parameters"] = map[string]any{}
			j["stdinTemplate"] = "固定入力"
		}},
		{"unused_parameter", func(j map[string]any) {
			j["parameters"] = map[string]any{"mode": []any{"plan"}, "prompt": nil, "note": nil}
		}},
		{"literal_braces_not_placeholder", func(j map[string]any) {
			j["args"] = []any{"{{ mode }}", "{mode}", "{{1x}}", "{{mode}}"}
			j["stdinTemplate"] = "{\"a\": {{prompt}} } {{ not }}"
		}},
		{"stdin_only_enum_may_start_with_dash", func(j map[string]any) {
			j["args"] = []any{"run"}
			j["stdinTemplate"] = "{{mode}} {{prompt}}"
			j["parameters"] = map[string]any{"mode": []any{"-x", ""}, "prompt": nil}
		}},
		{"symlinked_base_dir", func(j map[string]any) {
			link := filepath.Join(f.root, "base-link")
			if err := os.Symlink(f.baseDir, link); err != nil {
				t.Fatal("シンボリックリンクを作成できない")
			}
			j["baseDir"] = link
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			def := singleJob(t, f, tt.edit)

			if def.BaseDir() != f.baseDir {
				t.Error("基底ディレクトリが実体へ正規化されない")
			}
		})
	}
}

func TestParseAcceptsMultipleJobs(t *testing.T) {
	f := newFixture(t)

	set := mustParse(t, encode(t, map[string]any{"a": f.job(), "b": f.job()}))

	mustLookup(t, set, "a")
	mustLookup(t, set, "b")
	if _, ok := set.Lookup("c"); ok {
		t.Error("未登録の種別が見つかった")
	}
	if _, ok := set.Lookup("A"); ok {
		t.Error("大文字小文字が異なる種別が一致した")
	}
}

func TestParseRejectsMalformedFile(t *testing.T) {
	f := newFixture(t)
	valid := string(encode(t, map[string]any{"job": f.job()}))
	tests := []struct {
		name string
		data string
	}{
		{"empty", ""},
		{"not_object", "[]"},
		{"null", "null"},
		{"syntax_error", "{\"jobs\":"},
		{"trailing_data", valid + "{}"},
		{"missing_jobs", "{}"},
		{"null_jobs", "{\"jobs\":null}"},
		{"empty_jobs", "{\"jobs\":{}}"},
		{"unknown_top_field", strings.Replace(valid, "{\"jobs\"", "{\"extra\":1,\"jobs\"", 1)},
		{"case_variant_top_field", strings.Replace(valid, "\"jobs\"", "\"Jobs\"", 1)},
		{"duplicate_job", strings.Replace(valid, "{\"job\":", "{\"job\":{},\"job\":", 1)},
		{"duplicate_field", strings.Replace(valid, "\"args\":", "\"args\":[],\"args\":", 1)},
		{"empty_job_type", strings.Replace(valid, "{\"job\":", "{\"\":", 1)},
		{"job_not_object", "{\"jobs\":{\"job\":[]}}"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			set, err := jobdef.Parse([]byte(tt.data))

			if !errors.Is(err, jobdef.ErrInvalidDefinition) {
				t.Fatalf("不正な定義ファイルが ErrInvalidDefinition で拒否されなかった: %v", err)
			}
			if set != nil {
				t.Error("拒否時に定義集合が返った")
			}
		})
	}
}

func TestParseRejectsInvalidJobFields(t *testing.T) {
	f := newFixture(t)
	regularFile := filepath.Join(f.root, "plain")
	if err := os.WriteFile(regularFile, []byte("x"), 0o600); err != nil {
		t.Fatal("一時ファイルを作成できない")
	}
	tests := []struct {
		name string
		edit func(map[string]any)
	}{
		{"unknown_field", func(j map[string]any) { j["shell"] = true }},
		{"case_variant_field", func(j map[string]any) { j["Executable"] = j["executable"]; delete(j, "executable") }},
		{"missing_executable", func(j map[string]any) { delete(j, "executable") }},
		{"null_executable", func(j map[string]any) { j["executable"] = nil }},
		{"relative_executable", func(j map[string]any) { j["executable"] = "bin/tool" }},
		{"bare_command_executable", func(j map[string]any) { j["executable"] = "sh" }},
		{"missing_executable_file", func(j map[string]any) { j["executable"] = filepath.Join(f.root, "bin", "none") }},
		{"directory_executable", func(j map[string]any) { j["executable"] = filepath.Join(f.root, "bin") }},
		{"non_executable_file", func(j map[string]any) { j["executable"] = regularFile }},
		{"nul_executable", func(j map[string]any) { j["executable"] = f.executable + "\x00x" }},
		{"missing_base_dir", func(j map[string]any) { delete(j, "baseDir") }},
		{"relative_base_dir", func(j map[string]any) { j["baseDir"] = "base" }},
		{"nonexistent_base_dir", func(j map[string]any) { j["baseDir"] = filepath.Join(f.root, "none") }},
		{"file_base_dir", func(j map[string]any) { j["baseDir"] = regularFile }},
		{"missing_args", func(j map[string]any) { delete(j, "args") }},
		{"null_args", func(j map[string]any) { j["args"] = nil }},
		{"string_args", func(j map[string]any) { j["args"] = "run {{mode}}" }},
		{"null_arg_element", func(j map[string]any) { j["args"] = []any{"run", nil} }},
		{"nul_arg", func(j map[string]any) { j["args"] = []any{"r\x00un"} }},
		{"null_stdin_template", func(j map[string]any) { j["stdinTemplate"] = nil }},
		{"nul_stdin_template", func(j map[string]any) { j["stdinTemplate"] = "a\x00{{prompt}}" }},
		{"missing_parameters", func(j map[string]any) { delete(j, "parameters") }},
		{"null_parameters", func(j map[string]any) { j["parameters"] = nil }},
		{"missing_env_allow", func(j map[string]any) { delete(j, "envAllow") }},
		{"null_env_allow", func(j map[string]any) { j["envAllow"] = nil }},
		{"missing_timeout", func(j map[string]any) { delete(j, "timeoutSeconds") }},
		{"timeout_zero", func(j map[string]any) { j["timeoutSeconds"] = 0 }},
		{"timeout_negative", func(j map[string]any) { j["timeoutSeconds"] = -1 }},
		{"timeout_above_maximum", func(j map[string]any) { j["timeoutSeconds"] = 86401 }},
		{"timeout_fraction", func(j map[string]any) { j["timeoutSeconds"] = 1.5 }},
		{"timeout_string", func(j map[string]any) { j["timeoutSeconds"] = "60" }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			job := f.job()
			tt.edit(job)

			set, err := jobdef.Parse(encode(t, map[string]any{"ok": f.job(), "job": job}))

			if !errors.Is(err, jobdef.ErrInvalidDefinition) {
				t.Fatalf("不正な定義が拒否されなかった: %v", err)
			}
			if set != nil {
				t.Error("1件の不正で定義集合全体が拒否されなかった")
			}
		})
	}
}

func TestLoadReadsFile(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.root, "jobs.json")
	if err := os.WriteFile(path, encode(t, map[string]any{"job": f.job()}), 0o600); err != nil {
		t.Fatal("定義ファイルを作成できない")
	}

	set, err := jobdef.Load(path)

	if err != nil {
		t.Fatalf("定義ファイルが読み込めない: %v", err)
	}
	mustLookup(t, set, "job")
}

func TestLoadRejectsUnreadableFileWithoutPath(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.root, "missing-marker-jobs.json")

	set, err := jobdef.Load(path)

	if !errors.Is(err, jobdef.ErrInvalidDefinition) {
		t.Fatalf("読込失敗が ErrInvalidDefinition で返らなかった: %v", err)
	}
	if set != nil {
		t.Error("読込失敗時に定義集合が返った")
	}
	if strings.Contains(err.Error(), "missing-marker") {
		t.Error("診断に定義ファイルのパスが含まれた")
	}
}
