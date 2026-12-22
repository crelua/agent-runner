package copilotsettings

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func underRoot(root string, relative []string) []string {
	paths := make([]string, 0, len(relative))
	for _, path := range relative {
		paths = append(paths, filepath.Join(root, filepath.FromSlash(path)))
	}
	return paths
}

func readSettings(t *testing.T, template, root string, settings any) {
	t.Helper()
	path := filepath.Join(template, "settings.json")
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	// 元の JSON と、合成した絶対パスに展開した JSON の両方を検証する。
	if !json.Valid(source) {
		t.Fatalf("%s is not valid JSON", path)
	}
	replacer := strings.NewReplacer(
		"<cwd>", filepath.Join(root, "checkout"),
		"<git-common-dir>", filepath.Join(root, "repo.git"),
		"<slot>", filepath.Join(root, "slot"),
		"<trusted>", filepath.Join(root, "trusted"),
		"<cli-home>", filepath.Join(root, "cli-home"),
		"<copilot-home>", filepath.Join(root, "copilot-home"),
		"<runner-private>", filepath.Join(root, "runner-private"),
		"<managed-settings>", filepath.Join(root, "managed-settings"),
	)
	expanded := replacer.Replace(string(source))
	if err := json.Unmarshal([]byte(expanded), settings); err != nil {
		t.Fatalf("decode expanded %s: %v", path, err)
	}
}

func assertSettings(t *testing.T, got map[string]json.RawMessage, want map[string]any) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("settings = %v, want keys %v", got, reflect.ValueOf(want).MapKeys())
	}
	for key, value := range want {
		raw, ok := got[key]
		if !ok {
			t.Errorf("missing setting %q", key)
			continue
		}
		if value == nil {
			continue
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var actual any
		var expected any
		if err := json.Unmarshal(raw, &actual); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(encoded, &expected); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(actual, expected) {
			t.Errorf("%s = %s, want %s", key, bytes.TrimSpace(raw), encoded)
		}
	}
}
