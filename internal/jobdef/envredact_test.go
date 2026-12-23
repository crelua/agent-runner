package jobdef_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crelua/agent-runner/internal/jobdef"
)

func TestPreparePassesEnvRedactNamesInDefinitionOrder(t *testing.T) {
	f := newFixture(t)
	const first, second = "TEST_REDACT_FIRST", "TEST_REDACT_SECOND"
	t.Setenv(first, "fixture-env-value")
	unsetEnv(t, second)
	tests := []struct {
		name  string
		names []string
	}{
		{"omitted", nil},
		{"empty", []string{}},
		{"one", []string{second}},
		{"multiple", []string{second, first}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			def := singleJob(t, f, func(j map[string]any) {
				withEnv(j, first, second)
				if tt.names != nil {
					j["envRedact"] = tt.names
				}
			})
			params := map[string]string{"mode": "plan", "prompt": "依頼内容"}

			inv, err := def.Prepare(params, "")

			if err != nil {
				t.Fatalf("起動情報を作成できない: %v", err)
			}
			if !slices.Equal(inv.EnvRedact, tt.names) {
				t.Error("起動情報の envRedact が定義順の名前と一致しない")
			}
			if !slices.Equal(inv.EnvAllow, []string{first, second}) {
				t.Error("envRedact の指定で envAllow が変化した")
			}
		})
	}
}

func TestPrepareReturnsEnvRedactCopy(t *testing.T) {
	f := newFixture(t)
	def := singleJob(t, f, func(j map[string]any) { j["envRedact"] = []string{"HOME"} })
	params := map[string]string{"mode": "plan", "prompt": "依頼内容"}
	first, err := def.Prepare(params, "")
	if err != nil || len(first.EnvRedact) != 1 {
		t.Fatalf("変更前の起動情報が不正: %v", err)
	}

	first.EnvRedact[0] = "PATH"
	second, err := def.Prepare(params, "")

	if err != nil {
		t.Fatalf("次の起動情報を作成できない: %v", err)
	}
	if !slices.Equal(second.EnvRedact, []string{"HOME"}) {
		t.Error("起動情報の変更が検証済みの定義へ波及した")
	}
}

func TestParseRejectsInvalidEnvRedact(t *testing.T) {
	f := newFixture(t)
	tests := []struct {
		name   string
		input  any
		reason string
	}{
		{"null", nil, "型が不正"},
		{"not_an_array", "TEST_REDACT_FIRST", "型が不正"},
		{"null_element", []any{nil}, "型が不正"},
		{"non_string_element", []any{"TEST_REDACT_FIRST", 1}, "型が不正"},
		{"duplicate", []string{"TEST_REDACT_FIRST", "TEST_REDACT_SECOND", "TEST_REDACT_FIRST"}, "環境変数名が重複している"},
		{"not_allowed", []string{"TEST_REDACT_OTHER"}, "envAllow にない環境変数名を含む"},
		{"case_mismatch", []string{"test_redact_first"}, "envAllow にない環境変数名を含む"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			job := withEnv(f.job(), "TEST_REDACT_FIRST", "TEST_REDACT_SECOND")
			job["envRedact"] = tt.input

			set, err := jobdef.Parse(encode(t, map[string]any{"a-valid": f.job(), "job": job}))

			if set != nil || !errors.Is(err, jobdef.ErrInvalidDefinition) {
				t.Fatalf("定義ファイル全体が拒否されなかった: %v", err)
			}
			want := `jobdef: ジョブ定義が不正: 種別 "job" の envRedact: ` + tt.reason
			if err.Error() != want {
				t.Errorf("envRedact の診断が種別名・項目名・理由だけで構成されていない")
			}
		})
	}
}

func TestParseRejectsUnlistedEnvRedactRegardlessOfParentEnv(t *testing.T) {
	f := newFixture(t)
	const name, marker = "TEST_REDACT_UNLISTED", "fixture-env-value"
	job := f.job()
	job["envRedact"] = []string{name}
	data := encode(t, map[string]any{"job": job})

	unsetEnv(t, name)
	unset, errUnset := jobdef.Parse(data)
	t.Setenv(name, marker)
	set, errSet := jobdef.Parse(data)

	if unset != nil || !errors.Is(errUnset, jobdef.ErrInvalidDefinition) {
		t.Error("親環境で未設定の許可外の名前が拒否されなかった")
	}
	if set != nil || !errors.Is(errSet, jobdef.ErrInvalidDefinition) {
		t.Fatal("親環境で設定済みの許可外の名前が拒否されなかった")
	}
	if strings.Contains(errSet.Error(), marker) {
		t.Error("診断に親環境の値が含まれた")
	}
}
