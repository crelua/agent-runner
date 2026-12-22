package httpapi_test

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/crelua/agent-runner/internal/httpapi"
	"github.com/crelua/agent-runner/internal/queue"
)

// newQueueEnv は実際の SQLite キューを投入・照会・取消の依存先にした API を作る。
// 取消先はワーカーの代わりにキューの Cancel を直接使う（同じ結果区分の契約を持つ）。
func newQueueEnv(t *testing.T) (*httpapi.API, *queue.Queue, fixture) {
	t.Helper()

	f := newFixture(t)
	q, err := queue.Open(t.Context(), filepath.Join(f.root, "data"))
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
	return api, q, f
}

func serveAPI(api *httpapi.API, req *http.Request) (int, []byte) {
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func TestQueueSubmitResendAndConflict(t *testing.T) {
	api, _, _ := newQueueEnv(t)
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

func TestQueueResendAfterWorkDirRemoval(t *testing.T) {
	api, _, f := newQueueEnv(t)
	dir := filepath.Join(f.baseDir, "issue-94")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"review","params":{"mode":"plan","prompt":"p"},"workDir":"issue-94","idempotencyKey":"received"}`
	status, created := serveAPI(api, newRequest(http.MethodPost, "/jobs", body))
	if status != 201 {
		t.Fatalf("初回の状態 = %d（本文 %q）", status, created)
	}
	id := decodeObject(t, created)["id"].(string)
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}

	same := `{"type":"review","params":{"prompt":"p","mode":"plan"},"workDir":"./issue-94//","idempotencyKey":"received"}`
	status, resend := serveAPI(api, newRequest(http.MethodPost, "/jobs", same))
	if status != 200 || string(resend) != string(created) {
		t.Fatalf("再送の状態 = %d, 本文 = %q（初回の本文 %q）", status, resend, created)
	}
	different := `{"type":"review","params":{"mode":"review","prompt":"p"},"workDir":"issue-94","idempotencyKey":"received"}`
	status, conflict := serveAPI(api, newRequest(http.MethodPost, "/jobs", different))
	if want := `{"error":{"code":"idempotency_conflict","id":"` + id + `"}}` + "\n"; status != 409 || string(conflict) != want {
		t.Fatalf("衝突の状態 = %d, 本文 = %q, want %q", status, conflict, want)
	}
	unused := `{"type":"review","params":{"mode":"plan","prompt":"p"},"workDir":"issue-94","idempotencyKey":"unused"}`
	status, rejected := serveAPI(api, newRequest(http.MethodPost, "/jobs", unused))
	if status != 400 || string(rejected) != `{"error":{"code":"invalid_workdir"}}`+"\n" {
		t.Fatalf("未使用キーの状態 = %d, 本文 = %q", status, rejected)
	}

	status, canceled := serveAPI(api, newRequest(http.MethodPost, "/jobs/"+id+"/cancel", ""))
	if status != 200 {
		t.Fatalf("取消の状態 = %d（本文 %q）", status, canceled)
	}
	assertField(t, decodeObject(t, canceled), "state", "canceled")
	status, terminal := serveAPI(api, newRequest(http.MethodPost, "/jobs", body))
	if status != 200 || string(terminal) != string(canceled) {
		t.Fatalf("終端ジョブへの再送の状態 = %d, 本文 = %q（取消の本文 %q）", status, terminal, canceled)
	}
	assertStoredJobCount(t, f, 1)
}

func assertStoredJobCount(t *testing.T, f fixture, want int) {
	t.Helper()
	uri := url.URL{Scheme: "file", Path: filepath.Join(f.root, "data", "queue.db"), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		t.Fatalf("検証用の DB 接続を開けない: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var count int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM jobs").Scan(&count); err != nil {
		t.Fatalf("ジョブの件数を取得できない: %v", err)
	}
	if count != want {
		t.Fatalf("ジョブの件数 = %d, want %d", count, want)
	}
}

func TestQueueGetAndCancelLifecycle(t *testing.T) {
	api, q, _ := newQueueEnv(t)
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
	api, q, _ := newQueueEnv(t)
	if err := q.Close(); err != nil {
		t.Fatal(err)
	}

	status, body := serveAPI(api, newRequest(http.MethodGet, "/jobs/1", ""))

	if status != http.StatusInternalServerError || string(body) != `{"error":{"code":"internal"}}`+"\n" {
		t.Fatalf("状態 = %d, 本文 = %q", status, body)
	}
}
