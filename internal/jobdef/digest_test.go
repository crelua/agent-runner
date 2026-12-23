package jobdef_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"testing"
)

func TestDigestIsSHA256Hex(t *testing.T) {
	f := newFixture(t)

	got := singleJob(t, f, nil).Digest()

	if len(got) != hex.EncodedLen(sha256.Size) {
		t.Fatalf("ダイジェスト長が SHA-256 の16進表現でない: %d", len(got))
	}
	if _, err := hex.DecodeString(got); err != nil {
		t.Error("ダイジェストが16進文字列でない")
	}
}

func TestDigestEnvRedactPreservesLegacyDigest(t *testing.T) {
	f := newFixture(t)
	executable, err := json.Marshal(f.executable)
	if err != nil {
		t.Fatal("実行ファイルのパスを JSON に変換できない")
	}
	baseDir, err := json.Marshal(f.baseDir)
	if err != nil {
		t.Fatal("基底ディレクトリのパスを JSON に変換できない")
	}
	// 変更前の正規化 JSON の項目順と表現を固定する。
	legacy := fmt.Sprintf(`{"executable":%s,"resolvedExecutable":%s,"baseDir":%s,`+
		`"args":["run","{{mode}}"],"stdinTemplate":"依頼: {{prompt}}\n",`+
		`"parameters":{"mode":["plan","review"],"prompt":null},"envAllow":["PATH","HOME"],"timeoutSeconds":60}`,
		executable, executable, baseDir)
	sum := sha256.Sum256([]byte(legacy))
	want := hex.EncodeToString(sum[:])
	tests := []struct {
		name string
		edit func(map[string]any)
	}{
		{"omitted", nil},
		{"empty", func(j map[string]any) { j["envRedact"] = []string{} }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := singleJob(t, f, tt.edit).Digest()

			if got != want {
				t.Errorf("従来のダイジェストと一致しない: got %s, want %s", got, want)
			}
		})
	}
}

func TestDigestChangesWithEnvRedact(t *testing.T) {
	f := newFixture(t)
	tests := []struct {
		name   string
		before []string
		after  []string
	}{
		{"add", []string{}, []string{"PATH"}},
		{"remove", []string{"PATH", "HOME"}, []string{"PATH"}},
		{"replace", []string{"PATH"}, []string{"HOME"}},
		{"reorder", []string{"PATH", "HOME"}, []string{"HOME", "PATH"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := singleJob(t, f, func(j map[string]any) { j["envRedact"] = tt.before }).Digest()
			after := singleJob(t, f, func(j map[string]any) { j["envRedact"] = tt.after }).Digest()

			if before == after {
				t.Error("envRedact の変更でダイジェストが変化しない")
			}
		})
	}
}

func TestDigestCoversOnlyOwnDefinition(t *testing.T) {
	f := newFixture(t)
	other := f.job()
	other["timeoutSeconds"] = 5
	before := mustLookup(t, mustParse(t, encode(t, map[string]any{"job": f.job(), "other": f.job()})), "job")

	after := mustLookup(t, mustParse(t, encode(t, map[string]any{"job": f.job(), "other": other, "added": f.job()})), "job")

	if before.Digest() != after.Digest() {
		t.Error("他の定義だけの変更で当該ダイジェストが変化した")
	}
}

func TestDigestIgnoresFormatting(t *testing.T) {
	f := newFixture(t)
	compact := mustLookup(t, mustParse(t, encode(t, map[string]any{"job": f.job()})), "job")
	reordered := `{
	  "jobs": {
	    "job": {
	      "timeoutSeconds": 60,
	      "envAllow": ["PATH", "HOME"],
	      "parameters": {"prompt": null, "mode": ["plan", "review"]},
	      "stdinTemplate": "依頼: {{prompt}}\n",
	      "args": ["run", "{{mode}}"],
	      "baseDir": "` + f.baseDir + `/",
	      "executable": "` + f.executable + `"
	    }
	  }
	}`

	formatted := mustLookup(t, mustParse(t, []byte(reordered)), "job")

	if compact.Digest() != formatted.Digest() {
		t.Error("キー順・空白・パス表記の差でダイジェストが変化した")
	}
}

func TestDigestChangesWithDefinition(t *testing.T) {
	f := newFixture(t)
	base := singleJob(t, f, nil).Digest()
	tests := []struct {
		name string
		edit func(map[string]any)
	}{
		{"args", func(j map[string]any) { j["args"] = []any{"run", "{{mode}}", "--quiet"} }},
		{"args_order", func(j map[string]any) { j["args"] = []any{"{{mode}}", "run"} }},
		{"stdin_template", func(j map[string]any) { j["stdinTemplate"] = "{{prompt}}" }},
		{"stdin_removed", func(j map[string]any) {
			delete(j, "stdinTemplate")
			j["parameters"] = map[string]any{"mode": []any{"plan", "review"}, "prompt": nil}
		}},
		{"stdin_empty", func(j map[string]any) { j["stdinTemplate"] = "" }},
		{"enum_values", func(j map[string]any) { j["parameters"] = map[string]any{"mode": []any{"plan"}, "prompt": nil} }},
		{"enum_to_free", func(j map[string]any) {
			j["args"] = []any{"run"}
			j["parameters"] = map[string]any{"mode": nil, "prompt": nil}
		}},
		{"env_allow", func(j map[string]any) { j["envAllow"] = []any{"PATH"} }},
		{"env_allow_order", func(j map[string]any) { j["envAllow"] = []any{"HOME", "PATH"} }},
		{"timeout", func(j map[string]any) { j["timeoutSeconds"] = 61 }},
		{"base_dir", func(j map[string]any) { j["baseDir"] = f.baseDir + "/nested" }},
		{"executable", func(j map[string]any) { j["executable"] = f.executable + "2" }},
	}
	if err := writeExecutable(f.executable + "2"); err != nil {
		t.Fatal("一時実行ファイルを作成できない")
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := singleJob(t, f, tt.edit).Digest()

			if got == base {
				t.Error("定義の変更でダイジェストが変化しない")
			}
		})
	}
}
