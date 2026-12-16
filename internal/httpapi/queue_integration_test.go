package httpapi_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/crelua/agent-runner/internal/httpapi"
	"github.com/crelua/agent-runner/internal/queue"
)

// newQueueEnv は実際の SQLite キューを投入・照会・取消の依存先にした API を作る。
// 取消先はワーカーの代わりにキューの Cancel を直接使う（同じ結果区分の契約を持つ）。
func newQueueEnv(t *testing.T) (*httpapi.API, *queue.Queue) {
	t.Helper()

	f := newFixture(t)
	q, err := queue.Open(context.Background(), filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatalf("キューを開けない: %v", err)
	}
	t.Cleanup(func() { _ = q.Close() })
	api, err := httpapi.New(httpapi.Options{
		Addr: testAddr, Token: testToken, Definitions: f.defs, Jobs: q, Canceler: q,
		Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("API を作成できない: %v", err)
	}
	return api, q
}

func serveAPI(api *httpapi.API, req *http.Request) (int, []byte) {
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func TestQueueSubmitResendAndConflict(t *testing.T) {
	api, _ := newQueueEnv(t)
	body := `{"params":{"prompt":"p","mode":"plan"},"type":"review","workDir":"nested/deep","idempotencyKey":"k"}`
	// キー順・作業ディレクトリの表記が違っても同じ入力なら再送とみなす。
	resend := `{"type":"review","idempotencyKey":"k","workDir":"nested/./deep","params":{"mode":"plan","prompt":"p"}}`
	different := `{"type":"review","params":{"mode":"review","prompt":"p"},"idempotencyKey":"k"}`

	status, first := serveAPI(api, newRequest(http.MethodPost, "/jobs", body))
	if status != http.StatusCreated {
		t.Fatalf("初回の状態 = %d（本文 %q）", status, first)
	}
	created := decodeObject(t, first)
	assertJobFields(t, created)
	assertField(t, created, "state", "queued")
	assertField(t, created, "startedAt", nil)

	status, second := serveAPI(api, newRequest(http.MethodPost, "/jobs", resend))
	if status != http.StatusOK {
		t.Fatalf("再送の状態 = %d（本文 %q）", status, second)
	}
	assertField(t, decodeObject(t, second), "id", created["id"])

	status, conflict := serveAPI(api, newRequest(http.MethodPost, "/jobs", different))
	if status != http.StatusConflict {
		t.Fatalf("衝突の状態 = %d（本文 %q）", status, conflict)
	}
	want := `{"error":{"code":"idempotency_conflict","id":"` + created["id"].(string) + `"}}` + "\n"
	if string(conflict) != want {
		t.Fatalf("衝突の本文 = %q, want %q", conflict, want)
	}
}

func TestQueueGetAndCancelLifecycle(t *testing.T) {
	api, q := newQueueEnv(t)
	_, body := serveAPI(api, newRequest(http.MethodPost, "/jobs", `{"type":"noparams","params":{}}`))
	waiting := decodeObject(t, body)["id"].(string)
	_, body = serveAPI(api, newRequest(http.MethodPost, "/jobs", `{"type":"noparams","params":{}}`))
	second := decodeObject(t, body)["id"].(string)

	// 待機中の取消は 200、再送も既終端として 200。
	status, body := serveAPI(api, newRequest(http.MethodPost, "/jobs/"+waiting+"/cancel", ""))
	if status != http.StatusOK {
		t.Fatalf("待機取消の状態 = %d（本文 %q）", status, body)
	}
	assertField(t, decodeObject(t, body), "state", "canceled")
	status, _ = serveAPI(api, newRequest(http.MethodPost, "/jobs/"+waiting+"/cancel", ""))
	if status != http.StatusOK {
		t.Fatalf("終端の再取消の状態 = %d", status)
	}

	// 実行中の取消は 202 で取消要求中を表す。
	if _, err := q.Claim(context.Background()); err != nil {
		t.Fatalf("取得できない: %v", err)
	}
	status, body = serveAPI(api, newRequest(http.MethodPost, "/jobs/"+second+"/cancel", ""))
	if status != http.StatusAccepted {
		t.Fatalf("実行中取消の状態 = %d（本文 %q）", status, body)
	}
	running := decodeObject(t, body)
	assertField(t, running, "state", "running")
	assertField(t, running, "cancelRequested", true)

	status, body = serveAPI(api, newRequest(http.MethodGet, "/jobs/"+second, ""))
	if status != http.StatusOK {
		t.Fatalf("照会の状態 = %d", status)
	}
	assertField(t, decodeObject(t, body), "cancelRequested", true)

	for _, id := range []string{"999", "0", "01"} {
		if status, _ := serveAPI(api, newRequest(http.MethodGet, "/jobs/"+id, "")); status != http.StatusNotFound {
			t.Fatalf("不明 id %s の照会の状態 = %d", id, status)
		}
		if status, _ := serveAPI(api, newRequest(http.MethodPost, "/jobs/"+id+"/cancel", "")); status != http.StatusNotFound {
			t.Fatalf("不明 id %s の取消の状態 = %d", id, status)
		}
	}
}

// 閉じた DB のエラーは生のメッセージを出さず 500 とする。
func TestQueueClosedDatabase(t *testing.T) {
	api, q := newQueueEnv(t)
	if err := q.Close(); err != nil {
		t.Fatal(err)
	}

	status, body := serveAPI(api, newRequest(http.MethodGet, "/jobs/1", ""))

	if status != http.StatusInternalServerError || string(body) != `{"error":{"code":"internal"}}`+"\n" {
		t.Fatalf("状態 = %d, 本文 = %q", status, body)
	}
}
