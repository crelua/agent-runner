package profilegen

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestLoadConfigCustomAgentsAndRoutes(t *testing.T) {
	path := writeConfigFixture(t, configFixture)

	config, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}

	if config.Version != 1 || len(config.Agents) != 3 || len(config.Profiles) != 3 || len(config.Routes) != 2 {
		t.Fatalf("架空 CLI の構成が一致しない: %+v", config)
	}
	review, verify := config.Routes["review"], config.Routes["verify"]
	if review.Default != "beta-small" || review.Allow["alpha-small"] != "alpha-review" ||
		review.Legacy["old--review"] != "alpha-small" || verify.Default != "gamma-small" ||
		verify.Allow["gamma-small"] != "gamma-verify" {
		t.Fatalf("工程割当が一致しない: %+v", config.Routes)
	}
	want := Stage{
		Executable: "/fixtures/cli", BaseDir: "/fixtures/worktrees",
		ArgsBefore: []string{"run"}, ArgsAfter: []string{"-"},
		EnvAllow: []string{"PATH"}, TimeoutSeconds: 900, StdinTemplate: "依頼 {{issue_number}}\n",
	}
	if got := config.Agents["gamma"].Stages["verify"]; !reflect.DeepEqual(got, want) {
		t.Errorf("工程ベース: got %+v, want %+v", got, want)
	}
}

func TestConfigSecondProfileSharesStage(t *testing.T) {
	original, err := decodeConfig([]byte(configFixture))
	if err != nil {
		t.Fatal(err)
	}
	data := replaceConfig(t, configFixture, `"profiles":{`,
		`"profiles":{"alpha-large":{"agent":"alpha","args":["--model","a-large","--effort","high"]},`)
	data = replaceConfig(t, data, `"alpha-small":"alpha-review"`, `"alpha-small":"alpha-review","alpha-large":"alpha-large-review"`)

	added, err := decodeConfig([]byte(data))
	if err != nil {
		t.Fatal(err)
	}

	profile := added.Profiles["alpha-large"]
	wantArgs := []string{"--model", "a-large", "--effort", "high"}
	if profile.Agent != "alpha" || !slices.Equal(profile.Args, wantArgs) ||
		added.Routes["review"].Allow["alpha-large"] != "alpha-large-review" {
		t.Errorf("追加プロファイルと許可ルートが一致しない: %+v", profile)
	}
	if !reflect.DeepEqual(original.Agents, added.Agents) {
		t.Error("プロファイル追加で工程ベースが変わった")
	}
}

func TestConfigRejectsInvalidJSON(t *testing.T) {
	for _, tc := range []struct {
		name, data, want string
	}{
		{"malformed", configFixture[:len(configFixture)-1], "JSON"},
		{"second_value", configFixture + " {}", "JSON"},
		{"utf8", configFixture + "\xff", "UTF-8"},
		{"null", "null", "オブジェクト"},
		{"non_object", "[]", "オブジェクト"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expectInvalidConfig(t, tc.data, tc.want)
		})
	}
}

func TestConfigRejectsDuplicateKeys(t *testing.T) {
	for _, tc := range []struct{ name, old, replacement string }{
		{"root", `"version":1`, `"version":2,"version":1`},
		{"agents", `"alpha":{"stages"`, `"alpha":{},"alpha":{"stages"`},
		{"stages", `"review":` + stageDefinition, `"review":{},"review":` + stageDefinition},
		{"stage_fields", `"baseDir":"/fixtures/worktrees"`, `"baseDir":"","baseDir":"/fixtures/worktrees"`},
		{"stage_env_redact", `"envAllow":["PATH"]`, `"envRedact":["A"],"envRedact":["B"],"envAllow":["PATH"]`},
		{"profiles", `"alpha-small":{"agent"`, `"alpha-small":{},"\u0061lpha-small":{"agent"`},
		{"profile_fields", `"agent":"alpha"`, `"agent":"beta","agent":"alpha"`},
		{"routes", `"review":{"default"`, `"review":{},"review":{"default"`},
		{"allow", `"alpha-small":"alpha-review"`, `"alpha-small":"other","alpha-small":"alpha-review"`},
		{"legacy", `"old--review":"alpha-small"`, `"old--review":"beta-small","old--review":"alpha-small"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expectInvalidConfig(t, replaceConfig(t, configFixture, tc.old, tc.replacement), "重複したキー")
		})
	}
}

func TestConfigRejectsInvalidSchema(t *testing.T) {
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"version", `"version":1`, `"version":2`, "対応する版"},
		{"version_string", `"version":1`, `"version":"1"`, "値の型"},
		{"field_case", `"version":1`, `"Version":1`, "未知のフィールド"},
		{"agent_field", `"alpha":{"stages"`, `"alpha":{"other":1,"stages"`, "未知のフィールド"},
		{"stage_field", `"timeoutSeconds":900`, `"timeoutSeconds":900,"args":[]`, "未知のフィールド"},
		{"profile_override", `"agent":"alpha"`, `"agent":"alpha","baseDir":"/other"`, "未知のフィールド"},
		{"route_field", `"default":"beta-small"`, `"default":"beta-small","stage":"review"`, "未知のフィールド"},
		{"missing_stage_field", `"envAllow":["PATH"],`, "", "envAllow: 必須フィールド"},
		{"missing_profile_args", `,"args":["--model","a-small","--effort","low"]`, "", "args: 必須フィールド"},
		{"null_argv", `"argsAfter":["-"]`, `"argsAfter":null`, "null"},
		{"null_argv_item", `"argsAfter":["-"]`, `"argsAfter":[null]`, "null"},
		{"nul_argv_item", `"argsAfter":["-"]`, `"argsAfter":["\u0000"]`, "NUL"},
		{"null_env_redact", `"envAllow":["PATH"]`, `"envAllow":["PATH"],"envRedact":null`, "null"},
		{"non_array_env_redact", `"envAllow":["PATH"]`, `"envAllow":["PATH"],"envRedact":"API_KEY"`, "文字列配列"},
		{"non_string_env_redact_item", `"envAllow":["PATH"]`, `"envAllow":["PATH"],"envRedact":[123]`, "文字列配列"},
		{"null_env_redact_item", `"envAllow":["PATH"]`, `"envAllow":["PATH"],"envRedact":[null]`, "null"},
		{"nul_env_redact_item", `"envAllow":["PATH"]`, `"envAllow":["PATH"],"envRedact":["\u0000"]`, "NUL"},
		{"null_agent", `{"stages":{"review":` + stageDefinition + `}}`, "null", "null"},
		{"null_legacy", `"legacy":{"old--review":"alpha-small"}`, `"legacy":null`, "null"},
		{"empty_allow", `"allow":{"alpha-small":"alpha-review","beta-small":"beta-review"}`, `"allow":{}`, "許可プロファイルが必要"},
		{"empty_config", configFixture, `{"version":1,"agents":{},"profiles":{},"routes":{}}`, "それぞれ定義が必要"},
		{"empty_profile_args", `["--model","a-small","--effort","low"]`, "[]", "固定 argv が必要"},
		{"timeout_zero", `"timeoutSeconds":900`, `"timeoutSeconds":0`, "86400"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expectInvalidConfig(t, replaceConfig(t, configFixture, tc.old, tc.replacement), tc.want)
		})
	}
}

func TestConfigRejectsBrokenReferencesAndCollisions(t *testing.T) {
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"agent", `"agent":"alpha"`, `"agent":"other"`, "定義済みの agent"},
		{"stage", `"gamma":{"stages":{"verify":`, `"gamma":{"stages":{"review":`, "工程が未定義"},
		{"profile", `"alpha-small":"alpha-review"`, `"other":"alpha-review"`, "定義済みのプロファイル"},
		{"default", `"default":"beta-small"`, `"default":"gamma-small"`, "同じ工程の許可プロファイル"},
		{"legacy", `"old--review":"alpha-small"`, `"old--review":"gamma-small"`, "同じ工程の許可プロファイル"},
		{"unused_agent", `"agents":{`, `"agents":{"other":{"stages":{"review":` + stageDefinition + `}},`, "許可組からも参照されない"},
		{"unused_stage", `"alpha":{"stages":{`, `"alpha":{"stages":{"verify":` + stageDefinition + `,`, "許可組からも到達できない"},
		{"unused_profile", `"profiles":{`, `"profiles":{"other":{"agent":"alpha","args":["--model","other"]},`, "どの工程でも許可されていない"},
		{"same_type", `"beta-small":"beta-review"`, `"beta-small":"alpha-review"`, "具体 type が別の許可組と重複"},
		{"same_type_across_routes", `"gamma-small":"gamma-verify"`, `"gamma-small":"alpha-review"`, "具体 type が別の許可組と重複"},
		{"alias_stage", `"old--review":"alpha-small"`, `"verify":"alpha-small"`, "selector が重複"},
		{"alias_across_routes", `"gamma-small":"gamma-verify"}`, `"gamma-small":"gamma-verify"},"legacy":{"old--review":"gamma-small"}`, "selector が重複"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expectInvalidConfig(t, replaceConfig(t, configFixture, tc.old, tc.replacement), tc.want)
		})
	}
}

func TestConfigRejectsInvalidIdentifiers(t *testing.T) {
	for _, tc := range []struct{ name, old, replacement string }{
		{"agent", `"alpha":{"stages"`, `"Alpha":{"stages"`},
		{"stage", `"verify":` + stageDefinition, `"-verify":` + stageDefinition},
		{"route", `"review":{"default"`, `"re\u007fview":{"default"`},
		{"profile", `"alpha-small":{"agent"`, `"モデル":{"agent"`},
		{"allowed_profile", `"alpha-small":"alpha-review"`, `"alpha-small\n":"alpha-review"`},
		{"alias", `"old--review":"alpha-small"`, `"review@alpha-small":"alpha-small"`},
		{"type", `"alpha-small":"alpha-review"`, `"alpha-small":"alpha-review\r\n"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expectInvalidConfig(t, replaceConfig(t, configFixture, tc.old, tc.replacement), "識別子")
		})
	}
}

func TestConfigLabelLengthIncludesPrefixAndProfileSeparator(t *testing.T) {
	for _, tc := range []struct {
		name, old string
		length    int
	}{
		{"legacy", "old--review", 44},
		{"stage_and_profile", "alpha-small", 37}, // 6 ("agent:") + 6 ("review") + 1 ("@") + 37。
	} {
		t.Run(tc.name, func(t *testing.T) {
			boundary := strings.ReplaceAll(configFixture, `"`+tc.old+`"`, `"`+strings.Repeat("a", tc.length)+`"`)
			if _, err := decodeConfig([]byte(boundary)); err != nil {
				t.Fatalf("50 文字は受理されるべき: %v", err)
			}

			over := strings.ReplaceAll(configFixture, `"`+tc.old+`"`, `"`+strings.Repeat("a", tc.length+1)+`"`)
			expectInvalidConfig(t, over, "50 ASCII 文字")
		})
	}
}
