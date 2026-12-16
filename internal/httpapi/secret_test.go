package httpapi_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// トークン・入力値・絶対パスは、受理・拒否のいずれでも応答本文・ヘッダ・ログへ出さない。
func TestSecretsNotExposed(t *testing.T) {
	e := newEnv(t)
	const freeText = "free-text-secret-ABC"
	const key = "idem-key-secret-XYZ"
	accepted, err := json.Marshal(map[string]any{
		"type": "review", "params": map[string]string{"mode": "plan", "prompt": freeText},
		"workDir": "nested/deep", "idempotencyKey": key,
	})
	if err != nil {
		t.Fatal(err)
	}
	wrongToken := newRequest(http.MethodGet, "/healthz", "")
	wrongToken.Header.Set("Authorization", "Bearer "+testToken+"-near-miss")
	requests := []*http.Request{
		newRequest(http.MethodPost, "/jobs", string(accepted)),
		newRequest(http.MethodPost, "/jobs", `{"type":"review","params":{"mode":"plan","prompt":"`+freeText+`"},"workDir":"../`+freeText+`"}`),
		newRequest(http.MethodPost, "/jobs", `{"type":"`+freeText+`","params":{}}`),
		newRequest(http.MethodPost, "/jobs", `{"type":"review","params":{"mode":"`+freeText+`","prompt":"x"}}`),
		wrongToken,
	}

	var outputs []string
	for _, req := range requests {
		rec := e.serve(req)
		outputs = append(outputs, rec.Body.String())
		for name, values := range rec.Result().Header {
			outputs = append(outputs, name+": "+strings.Join(values, ","))
		}
	}
	outputs = append(outputs, e.logs.String())

	for _, out := range outputs {
		for _, secret := range []string{testToken, freeText, key, e.root} {
			if strings.Contains(out, secret) {
				t.Fatalf("秘密・入力 %q が出力された: %q", secret, out)
			}
		}
	}
	if !strings.Contains(e.logs.String(), `"event":"job_submitted"`) {
		t.Fatalf("受付のイベントが記録されていない: %s", e.logs.String())
	}
}
