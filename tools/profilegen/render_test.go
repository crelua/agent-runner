package profilegen

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
)

func TestRenderEnvRedactOmittedAndEmptyMatchBaseline(t *testing.T) {
	omittedPath := writeConfigFixture(t, configFixture)
	emptyData := replaceConfig(t, configFixture, `"envAllow":["PATH"]`, `"envAllow":["PATH"],"envRedact":[]`)
	emptyPath := writeConfigFixture(t, emptyData)

	omittedProj, err := Project(omittedPath, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	emptyProj, err := Project(emptyPath, "alpha")
	if err != nil {
		t.Fatal(err)
	}

	if bytes.Contains(omittedProj, []byte(`"envRedact"`)) {
		t.Errorf("envRedact を省略した出力に項目が含まれている: %s", omittedProj)
	}
	if !bytes.Equal(omittedProj, emptyProj) {
		t.Errorf("省略時と空配列時の出力が一致しない:\nomitted:\n%s\nempty:\n%s", omittedProj, emptyProj)
	}

	omittedCfg, err := LoadConfig(omittedPath)
	if err != nil {
		t.Fatal(err)
	}
	emptyCfg, err := LoadConfig(emptyPath)
	if err != nil {
		t.Fatal(err)
	}
	omittedAll, err := omittedCfg.renderJobs("")
	if err != nil {
		t.Fatal(err)
	}
	emptyAll, err := emptyCfg.renderJobs("")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(omittedAll, emptyAll) {
		t.Errorf("全件生成で省略時と空配列時の出力が一致しない:\nomitted:\n%s\nempty:\n%s", omittedAll, emptyAll)
	}
}

func TestRenderEnvRedactSharedStageMultipleProfiles(t *testing.T) {
	data := replaceConfig(t, configFixture,
		`"envAllow":["PATH"]`,
		`"envAllow":["PATH"],"envRedact":["API_KEY","TOKEN"]`)
	data = replaceConfig(t, data,
		`"profiles":{`,
		`"profiles":{"alpha-large":{"agent":"alpha","args":["--model","a-large","--effort","high"]},`)
	data = replaceConfig(t, data,
		`"alpha-small":"alpha-review"`,
		`"alpha-small":"alpha-review","alpha-large":"alpha-large-review"`)
	path := writeConfigFixture(t, data)

	proj, err := Project(path, "alpha")
	if err != nil {
		t.Fatal(err)
	}

	var parsed struct {
		Jobs map[string]map[string]json.RawMessage `json:"jobs"`
	}
	if err := json.Unmarshal(proj, &parsed); err != nil {
		t.Fatal(err)
	}

	for _, jobType := range []string{"alpha-review", "alpha-large-review"} {
		fields, ok := parsed.Jobs[jobType]
		if !ok {
			t.Fatalf("ジョブ %q が出力にない", jobType)
		}
		raw, exists := fields["envRedact"]
		if !exists {
			t.Fatalf("ジョブ %q に envRedact がない", jobType)
		}
		var got []string
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("ジョブ %q の envRedact のデコードに失敗: %v", jobType, err)
		}
		if !slices.Equal(got, []string{"API_KEY", "TOKEN"}) {
			t.Errorf("ジョブ %q の envRedact = %v, want [API_KEY TOKEN]", jobType, got)
		}
	}

	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	all, err := cfg.renderJobs("")
	if err != nil {
		t.Fatal(err)
	}
	var allParsed struct {
		Jobs map[string]map[string]json.RawMessage `json:"jobs"`
	}
	if err := json.Unmarshal(all, &allParsed); err != nil {
		t.Fatal(err)
	}
	if _, exists := allParsed.Jobs["beta-review"]["envRedact"]; exists {
		t.Error("envRedact 未指定の beta-review に envRedact が出力された")
	}
}
