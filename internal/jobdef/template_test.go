package jobdef_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crelua/agent-runner/internal/jobdef"
)

// 本テストは定義の構造上の制約（プレースホルダの位置・参照先、列挙値の形式）を確認する。
// 展開後の値を対象 CLI がどう解釈するかは、定義を承認する運用者が確認する範囲であり対象外。
func TestParseRejectsPlaceholderStructureViolations(t *testing.T) {
	f := newFixture(t)
	tests := []struct {
		name string
		edit func(map[string]any)
	}{
		{"free_text_in_argv", func(j map[string]any) { j["args"] = []any{"run", "{{prompt}}"} }},
		{"embedded_enum_in_option", func(j map[string]any) { j["args"] = []any{"--mode={{mode}}"} }},
		{"enum_with_suffix", func(j map[string]any) { j["args"] = []any{"{{mode}}.txt"} }},
		{"two_placeholders_in_element", func(j map[string]any) { j["args"] = []any{"{{mode}}{{mode}}"} }},
		{"undeclared_in_args", func(j map[string]any) { j["args"] = []any{"{{other}}"} }},
		{"undeclared_in_stdin", func(j map[string]any) { j["stdinTemplate"] = "{{other}}" }},
		{"enum_value_option", func(j map[string]any) {
			j["parameters"] = map[string]any{"mode": []any{"plan", "--exec"}, "prompt": nil}
		}},
		{"enum_value_short_option", func(j map[string]any) {
			j["parameters"] = map[string]any{"mode": []any{"-c"}, "prompt": nil}
		}},
		{"enum_value_single_dash", func(j map[string]any) {
			j["parameters"] = map[string]any{"mode": []any{"-"}, "prompt": nil}
		}},
		{"enum_value_empty", func(j map[string]any) {
			j["parameters"] = map[string]any{"mode": []any{"plan", ""}, "prompt": nil}
		}},
		{"enum_empty_list", func(j map[string]any) {
			j["parameters"] = map[string]any{"mode": []any{}, "prompt": nil}
		}},
		{"enum_null_value", func(j map[string]any) {
			j["parameters"] = map[string]any{"mode": []any{"plan", nil}, "prompt": nil}
		}},
		{"enum_nul_value", func(j map[string]any) {
			j["parameters"] = map[string]any{"mode": []any{"pl\x00an"}, "prompt": nil}
		}},
		{"parameter_not_array", func(j map[string]any) {
			j["parameters"] = map[string]any{"mode": "plan", "prompt": nil}
		}},
		{"invalid_parameter_name", func(j map[string]any) {
			j["parameters"] = map[string]any{"mode": []any{"plan"}, "prompt": nil, "bad-name": nil}
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			job := f.job()
			tt.edit(job)

			set, err := jobdef.Parse(encode(t, map[string]any{"job": job}))

			if !errors.Is(err, jobdef.ErrInvalidDefinition) {
				t.Fatalf("プレースホルダ・パラメータの構造制約に違反する定義が拒否されなかった: %v", err)
			}
			if set != nil {
				t.Error("拒否時に定義集合が返った")
			}
		})
	}
}

func TestPrepareExpandsEnumAsSingleArg(t *testing.T) {
	f := newFixture(t)
	def := singleJob(t, f, func(j map[string]any) {
		j["args"] = []any{"--flag", "{{mode}}", "literal {{ x }}"}
		j["parameters"] = map[string]any{"mode": []any{"plan", "two words;$(x)"}, "prompt": nil}
	})

	inv, err := def.Prepare(map[string]string{"mode": "two words;$(x)", "prompt": "p"}, "")

	if err != nil {
		t.Fatalf("有効な入力が拒否された: %v", err)
	}
	want := []string{"--flag", "two words;$(x)", "literal {{ x }}"}
	if !slices.Equal(inv.Args, want) {
		t.Errorf("引数が要素単位で展開されない: %q", inv.Args)
	}
	if inv.Executable != f.executable {
		t.Error("起動情報の実行ファイルが固定値でない")
	}
}

func TestPreparePassesFreeTextToStdinVerbatim(t *testing.T) {
	f := newFixture(t)
	def := singleJob(t, f, nil)
	values := []string{
		"; rm -rf / && echo $HOME `id` $(whoami) | cat > /tmp/x < y & * ? ~ \\ ' \" #",
		"--dangerous-option",
		"{{mode}} {{prompt}}",
		"",
		"改行\n\tタブ\r\n",
	}

	for _, value := range values {
		inv, err := def.Prepare(map[string]string{"mode": "plan", "prompt": value}, "")

		if err != nil {
			t.Fatalf("自由文の入力が拒否された: %v", err)
		}
		if !inv.HasStdin || inv.Stdin != "依頼: "+value+"\n" {
			t.Errorf("自由文が標準入力へ同一文字列で渡されない: %q", inv.Stdin)
		}
		if !slices.Equal(inv.Args, []string{"run", "plan"}) {
			t.Errorf("自由文が引数へ混入した: %q", inv.Args)
		}
	}
}

func TestPrepareReplacesEveryOccurrenceOnce(t *testing.T) {
	f := newFixture(t)
	def := singleJob(t, f, func(j map[string]any) {
		j["stdinTemplate"] = "{{prompt}}|{{mode}}|{{prompt}}"
	})

	inv, err := def.Prepare(map[string]string{"mode": "review", "prompt": "{{mode}}"}, "")

	if err != nil {
		t.Fatalf("有効な入力が拒否された: %v", err)
	}
	if inv.Stdin != "{{mode}}|review|{{mode}}" {
		t.Errorf("置換結果が再展開された: %q", inv.Stdin)
	}
}

func TestPrepareWithoutStdinTemplateHasNoStdin(t *testing.T) {
	f := newFixture(t)
	def := singleJob(t, f, func(j map[string]any) {
		delete(j, "stdinTemplate")
		j["parameters"] = map[string]any{"mode": []any{"plan"}}
	})

	inv, err := def.Prepare(map[string]string{"mode": "plan"}, "")

	if err != nil {
		t.Fatalf("有効な入力が拒否された: %v", err)
	}
	if inv.HasStdin || inv.Stdin != "" {
		t.Error("テンプレートがない定義で標準入力が生成された")
	}
}

func TestPrepareRejectsInvalidParams(t *testing.T) {
	f := newFixture(t)
	def := singleJob(t, f, nil)
	tests := []struct {
		name   string
		params map[string]string
	}{
		{"nil_params", nil},
		{"missing_free", map[string]string{"mode": "plan"}},
		{"missing_enum", map[string]string{"prompt": "p"}},
		{"extra_param", map[string]string{"mode": "plan", "prompt": "p", "extra": "x"}},
		{"unlisted_enum", map[string]string{"mode": "apply", "prompt": "p"}},
		{"enum_case_variant", map[string]string{"mode": "Plan", "prompt": "p"}},
		{"enum_with_space", map[string]string{"mode": "plan ", "prompt": "p"}},
		{"enum_option_value", map[string]string{"mode": "--exec", "prompt": "p"}},
		{"nul_in_free", map[string]string{"mode": "plan", "prompt": "a\x00b"}},
		{"nul_in_enum", map[string]string{"mode": "plan\x00", "prompt": "p"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inv, err := def.Prepare(tt.params, "")

			if !errors.Is(err, jobdef.ErrInvalidParams) {
				t.Fatalf("不正な入力が ErrInvalidParams で拒否されなかった: %v", err)
			}
			if inv.Executable != "" || inv.Args != nil {
				t.Error("拒否時に起動情報が返った")
			}
		})
	}
}

func TestPrepareRejectionOmitsInputValues(t *testing.T) {
	f := newFixture(t)
	def := singleJob(t, f, nil)
	const marker = "input-marker-value"

	_, errEnum := def.Prepare(map[string]string{"mode": marker, "prompt": "p"}, "")
	_, errExtra := def.Prepare(map[string]string{"mode": "plan", "prompt": "p", marker: "x"}, "")

	for _, err := range []error{errEnum, errExtra} {
		if err == nil {
			t.Fatal("不正な入力が拒否されなかった")
		}
		if strings.Contains(err.Error(), marker) {
			t.Error("拒否時の診断に入力値が含まれた")
		}
	}
}

func TestPrepareReturnsIndependentArgs(t *testing.T) {
	f := newFixture(t)
	def := singleJob(t, f, nil)
	params := map[string]string{"mode": "plan", "prompt": "p"}

	first, err := def.Prepare(params, "")
	if err != nil {
		t.Fatalf("有効な入力が拒否された: %v", err)
	}
	first.Args[0] = "changed"
	first.EnvAllow[0] = "LD_PRELOAD"
	second, err := def.Prepare(params, "")

	if err != nil {
		t.Fatalf("有効な入力が拒否された: %v", err)
	}
	if second.Args[0] != "run" || second.EnvAllow[0] != "PATH" {
		t.Error("返却した起動情報の変更が定義へ波及した")
	}
}
