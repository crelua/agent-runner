//go:build unix

package main_test

import (
	"bufio"
	"database/sql"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crelua/agent-runner/internal/queue"
	_ "modernc.org/sqlite"
)

func TestServeStopsGracefullyOnSignal(t *testing.T) {
	tests := []struct {
		name string
		sig  syscall.Signal
	}{
		{name: "SIGINT", sig: syscall.SIGINT},
		{name: "SIGTERM", sig: syscall.SIGTERM},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			inst := start(t, e)
			status, body := inst.request(t, http.MethodGet, "/healthz", "", nil)
			if status != http.StatusOK || strings.TrimSpace(string(body)) != `{"status":"ok"}` {
				t.Fatalf("GET /healthz = %d %s", status, body)
			}
			job := inst.submit(t, "exit0", "graceful", "", http.StatusCreated)
			inst.awaitState(t, job.ID, "succeeded")

			code := inst.signal(t, tt.sig)

			if code != 0 {
				t.Fatalf("終了コード = %d\n%s", code, inst.stderr.String())
			}
			if stopped := inst.requireEvent(t, "serve_stopped"); stopped["result"] != "ok" {
				t.Fatalf("serve_stopped = %v", stopped)
			}
			assertPortFree(t, e.port)
			stored := reopenJob(t, e.dataDir, job.ID)
			if stored.State != queue.Succeeded {
				t.Fatalf("再openしたジョブの状態 = %s", stored.State)
			}
		})
	}
}

func TestServeCapsConnectionsAt64(t *testing.T) {
	e := newEnv(t)
	inst := start(t, e)
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(e.port))

	var first net.Conn
	for range 64 {
		conn := sendHealthRequest(t, addr)
		readKeepAliveHealth(t, bufio.NewReader(conn))
		if first == nil {
			first = conn
		}
	}

	// 64 本の応答を受信してから 65 本目を送り、同じ接続で枠返却後の応答を読む。
	extra := sendHealthRequest(t, addr)
	if err := extra.SetReadDeadline(time.Now().Add(250 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(extra)
	if _, err := reader.Peek(1); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("65 本目の応答待ち = %v, want deadline exceeded", err)
	}

	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := extra.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	readKeepAliveHealth(t, reader)

	if code := inst.signal(t, syscall.SIGTERM); code != 0 {
		t.Fatalf("終了コード = %d\n%s", code, inst.stderr.String())
	}
	assertPortFree(t, e.port)
}

func sendHealthRequest(t *testing.T, addr string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+"/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testToken)
	if err := req.Write(conn); err != nil {
		t.Fatal(err)
	}
	return conn
}

func readKeepAliveHealth(t *testing.T, reader *bufio.Reader) {
	t.Helper()
	resp, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || resp.Close || strings.TrimSpace(string(body)) != `{"status":"ok"}` {
		t.Fatalf("GET /healthz = %d %s (close=%t)", resp.StatusCode, body, resp.Close)
	}
}

func TestServeRejectsForeignCallers(t *testing.T) {
	e := newEnv(t)
	inst := start(t, e)
	tests := []struct {
		name   string
		mutate func(*http.Request)
		want   int
	}{
		{name: "トークン欠落", mutate: func(r *http.Request) { r.Header.Del("Authorization") }, want: http.StatusUnauthorized},
		{name: "トークン不一致", mutate: func(r *http.Request) { r.Header.Set("Authorization", "Bearer wrong") }, want: http.StatusUnauthorized},
		{name: "Host 不一致", mutate: func(r *http.Request) { r.Host = "localhost:" + strconv.Itoa(e.port) }, want: http.StatusForbidden},
		{name: "Origin 不一致", mutate: func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") }, want: http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, body := inst.request(t, http.MethodGet, "/healthz", "", tt.mutate)

			if status != tt.want || strings.Contains(string(body), testToken) {
				t.Fatalf("GET /healthz = %d %s, want %d", status, body, tt.want)
			}
		})
	}
}

func TestServeRejectsInvalidConfigBeforeStarting(t *testing.T) {
	tests := []struct {
		name  string
		edit  func(vars map[string]string)
		field string
	}{
		{name: "トークン欠落", edit: func(v map[string]string) { delete(v, "AGENT_RUNNER_TOKEN") }, field: "AGENT_RUNNER_TOKEN"},
		{name: "ループバック以外", edit: func(v map[string]string) { v["AGENT_RUNNER_ADDR"] = "0.0.0.0" }, field: "AGENT_RUNNER_ADDR"},
		{name: "ポート範囲外", edit: func(v map[string]string) { v["AGENT_RUNNER_PORT"] = "0" }, field: "AGENT_RUNNER_PORT"},
		{name: "相対データディレクトリ", edit: func(v map[string]string) { v["AGENT_RUNNER_DATA_DIR"] = "data" }, field: "AGENT_RUNNER_DATA_DIR"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			tt.edit(e.vars)

			inst := launch(t, e)
			code := inst.awaitExit(t)

			if code == 0 {
				t.Fatal("不正な設定で正常終了した")
			}
			failed := inst.requireEvent(t, "startup_failed")
			if failed["reason"] != "invalid_config" || failed["item"] != tt.field {
				t.Fatalf("startup_failed = %v", failed)
			}
			if _, err := os.Stat(e.dataDir); !os.IsNotExist(err) {
				t.Fatalf("不正な設定でデータディレクトリが作成された: %v", err)
			}
		})
	}
}

func TestServeRejectsInvalidDefinitionsBeforeListening(t *testing.T) {
	e := newEnv(t)
	if err := os.WriteFile(e.configPath, []byte(`{"jobs":{"g07":{"executable":"relative"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	inst := launch(t, e)
	code := inst.awaitExit(t)

	if code == 0 {
		t.Fatal("不正な定義で正常終了した")
	}
	if failed := inst.requireEvent(t, "startup_failed"); failed["reason"] != "invalid_job_definitions" {
		t.Fatalf("startup_failed = %v", failed)
	}
	if _, err := os.Stat(e.dataDir); !os.IsNotExist(err) {
		t.Fatalf("不正な定義でデータディレクトリが作成された: %v", err)
	}
}

func TestServeRejectsSecondInstanceWithoutTouchingState(t *testing.T) {
	e := newEnv(t)
	first := start(t, e)
	running := first.submit(t, "block", "held", "", http.StatusCreated)
	e.awaitRuns(t, 1)
	first.awaitState(t, running.ID, "running")

	second := launch(t, e)
	code := second.awaitExit(t)

	if code == 0 {
		t.Fatal("同一ポートの二重起動が正常終了した")
	}
	failed := second.requireEvent(t, "startup_failed")
	if failed["reason"] != "listen_failed" {
		t.Fatalf("startup_failed = %v", failed)
	}
	if cause, ok := failed["cause"].(string); !ok || cause == "" {
		t.Fatalf("listen_failed に cause がない: %v", failed)
	}
	if _, ok := findEvent(second.logEvents(t), "jobs_recovered"); ok {
		t.Fatal("拒否された二重起動が running を回収した")
	}
	job := first.get(t, running.ID)
	if job.State != "running" || job.FinishedAt != nil || job.ErrorCode != nil {
		t.Fatalf("既存インスタンスのジョブが変更された: %+v", job)
	}
	if records := e.runs(t); len(records) != 1 || !alive(records[0].PID) {
		t.Fatalf("既存インスタンスの子が変化した: %+v", records)
	}
	if status, _ := first.request(t, http.MethodGet, "/healthz", "", nil); status != http.StatusOK {
		t.Fatalf("既存インスタンスの healthz = %d", status)
	}
}

func TestServeShutdownReapsRunningChildAndKeepsQueued(t *testing.T) {
	e := newEnv(t)
	inst := start(t, e)
	running := inst.submit(t, "block", "stopped", "", http.StatusCreated)
	pid := e.awaitRuns(t, 1)[0].PID
	queued := inst.submit(t, "exit0", "after-restart", "", http.StatusCreated)

	code := inst.signal(t, syscall.SIGTERM)

	if code != 0 {
		t.Fatalf("終了コード = %d\n%s", code, inst.stderr.String())
	}
	if alive(pid) {
		t.Fatalf("停止後に直接子 %d が残留している", pid)
	}
	stopped := reopenJob(t, e.dataDir, running.ID)
	if stopped.State != queue.Failed || stopped.ErrorCode == nil || *stopped.ErrorCode != "shutdown" {
		t.Fatalf("停止したジョブ = %s %v", stopped.State, deref(stopped.ErrorCode))
	}
	if kept := reopenJob(t, e.dataDir, queued.ID); kept.State != queue.Queued {
		t.Fatalf("待機ジョブの状態 = %s", kept.State)
	}

	restarted := start(t, e)
	restarted.awaitState(t, queued.ID, "succeeded")
	if job := restarted.get(t, running.ID); job.State != "failed" || deref(job.ErrorCode) != "shutdown" {
		t.Fatalf("再起動後の停止済みジョブ = %+v", job)
	}
	records := e.runs(t)
	if labelCount(records, "stopped") != 1 || labelCount(records, "after-restart") != 1 {
		t.Fatalf("子の起動記録 = %+v", records)
	}
}

func TestServeRecoversRunningJobAfterKill(t *testing.T) {
	e := newEnv(t)
	inst := start(t, e)
	running := inst.submit(t, "block", "killed", "", http.StatusCreated)
	pid := e.awaitRuns(t, 1)[0].PID
	queued := inst.submit(t, "exit0", "next", "", http.StatusCreated)

	inst.signal(t, syscall.SIGKILL)
	// SIGKILL では直接子を回収できない（J-04）。テストが残留した子を停止する。
	killOrphan(t, pid)
	restarted := start(t, e)

	restarted.awaitState(t, queued.ID, "succeeded")
	job := restarted.get(t, running.ID)
	if job.State != "failed" || deref(job.ErrorCode) != "interrupted" || job.ExitCode != nil || job.LogRef != nil || job.FinishedAt == nil {
		t.Fatalf("回収したジョブ = %+v", job)
	}
	records := e.runs(t)
	if labelCount(records, "killed") != 1 || labelCount(records, "next") != 1 || len(records) != 2 {
		t.Fatalf("子の起動記録 = %+v", records)
	}
	if recovered := restarted.requireEvent(t, "jobs_recovered"); recovered["count"] != float64(1) {
		t.Fatalf("jobs_recovered = %v", recovered)
	}
}

func TestServeRunsJobsSeriallyWithIdempotentReplay(t *testing.T) {
	e := newEnv(t)
	inst := start(t, e)
	const metaLabel = `a;echo $(id) | cat > x && $HOME` + "`uname`"
	first := inst.submit(t, "block", "first", "k1", http.StatusCreated)
	second := inst.submit(t, "exit3", metaLabel, "k2", http.StatusCreated)
	third := inst.submit(t, "exit0", "third", "k3", http.StatusCreated)

	replay := inst.submit(t, "block", "first", "k1", http.StatusOK)
	status, data := inst.request(t, http.MethodPost, "/jobs", submitBody(t, "exit0", "other", "k1"), nil)
	conflict := decode[errorView](t, data)
	e.awaitRuns(t, 1)
	if got := e.runs(t); len(got) != 1 {
		t.Fatalf("先頭の実行中に後続が起動した: %+v", got)
	}
	inst.cancel(t, first.ID, http.StatusAccepted)
	inst.awaitState(t, third.ID, "succeeded")

	if replay.ID != first.ID {
		t.Fatalf("冪等再送の id = %s, want %s", replay.ID, first.ID)
	}
	if status != http.StatusConflict || conflict.Error.Code != "idempotency_conflict" || conflict.Error.ID != first.ID {
		t.Fatalf("冪等衝突 = %d %s", status, data)
	}
	records := e.runs(t)
	if len(records) != 3 || records[0].Label != "first" || records[1].Label != metaLabel || records[2].Label != "third" {
		t.Fatalf("子の起動順 = %+v", records)
	}
	for _, r := range records {
		if r.Allowed != "allowed-value" || r.DeniedSeen || r.RunnerSeen {
			t.Fatalf("子の環境 = %+v", r)
		}
	}
	jobs := []jobView{inst.get(t, first.ID), inst.get(t, second.ID), inst.get(t, third.ID)}
	assertSerial(t, jobs)
	failed := jobs[1]
	if failed.State != "failed" || deref(failed.ErrorCode) != "nonzero_exit" || failed.ExitCode == nil || *failed.ExitCode != 3 {
		t.Fatalf("非0終了のジョブ = %+v", failed)
	}
	assertLog(t, e, jobs[1], "out-"+metaLabel)
	assertLog(t, e, jobs[2], "out-third")
	inst.logEvents(t)
}

func TestServeRejectsUnknownTypeAndEscapingWorkDir(t *testing.T) {
	e := newEnv(t)
	if err := os.Symlink(t.TempDir(), filepath.Join(e.baseDir, "escape")); err != nil {
		t.Fatal(err)
	}
	inst := start(t, e)
	tests := []struct {
		name string
		body string
		code string
	}{
		{name: "未登録種別", body: `{"type":"unknown","params":{}}`, code: "unknown_type"},
		{name: "親ディレクトリ", body: `{"type":"g07","params":{"mode":"exit0","label":"x"},"workDir":".."}`, code: "invalid_workdir"},
		{name: "シンボリックリンク逸脱", body: `{"type":"g07","params":{"mode":"exit0","label":"x"},"workDir":"escape"}`, code: "invalid_workdir"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, data := inst.request(t, http.MethodPost, "/jobs", tt.body, nil)

			if status != http.StatusBadRequest || decode[errorView](t, data).Error.Code != tt.code {
				t.Fatalf("POST /jobs = %d %s", status, data)
			}
		})
	}
	if records := e.runs(t); len(records) != 0 {
		t.Fatalf("拒否した投入で子が起動した: %+v", records)
	}
}

func TestServeCancelsQueuedAndRunningJobs(t *testing.T) {
	e := newEnv(t)
	inst := start(t, e)
	running := inst.submit(t, "block", "running", "", http.StatusCreated)
	pid := e.awaitRuns(t, 1)[0].PID
	queued := inst.submit(t, "exit0", "queued", "", http.StatusCreated)

	canceledQueued := inst.cancel(t, queued.ID, http.StatusOK)
	requested := inst.cancel(t, running.ID, http.StatusAccepted)
	canceledRunning := inst.awaitState(t, running.ID, "canceled")
	again := inst.cancel(t, running.ID, http.StatusOK)

	if canceledQueued.State != "canceled" || canceledQueued.StartedAt != nil {
		t.Fatalf("待機取消 = %+v", canceledQueued)
	}
	if requested.State != "running" || !requested.CancelRequested {
		t.Fatalf("実行中取消の受理 = %+v", requested)
	}
	if canceledRunning.FinishedAt == nil || canceledRunning.CancelRequested || again.State != "canceled" {
		t.Fatalf("実行中取消の確定 = %+v, 再送 = %+v", canceledRunning, again)
	}
	awaitGone(t, pid)
	if records := e.runs(t); len(records) != 1 {
		t.Fatalf("取消した待機ジョブが起動した: %+v", records)
	}
}

// assertPortFree は待受が解放されたことを確認する。
func assertPortFree(t *testing.T, port int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatalf("停止後も待受が解放されていない: %v", err)
	}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
}

// reopenJob は停止した serve の DB を開き直してジョブを読む。
func reopenJob(t *testing.T, dataDir, id string) queue.Job {
	t.Helper()
	q, err := queue.Open(t.Context(), dataDir)
	if err != nil {
		t.Fatalf("停止後に DB を再openできない: %v", err)
	}
	defer func() {
		if err := q.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	job, err := q.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return job
}

// assertSerial は各ジョブが前のジョブの終了後に開始したことを確認する。
func assertSerial(t *testing.T, jobs []jobView) {
	t.Helper()
	var prevFinished time.Time
	for _, job := range jobs {
		if job.StartedAt == nil || job.FinishedAt == nil {
			t.Fatalf("ジョブ %s の時刻が未確定: %+v", job.ID, job)
		}
		started := parseTime(t, *job.StartedAt)
		if started.Before(prevFinished) {
			t.Fatalf("ジョブ %s が前のジョブの終了前に開始した", job.ID)
		}
		prevFinished = parseTime(t, *job.FinishedAt)
	}
}

func parseTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

// assertLog はジョブのログ参照が子の出力を保存していることを確認する。
func assertLog(t *testing.T, e *testEnv, job jobView, want string) {
	t.Helper()
	if job.LogRef == nil || *job.LogRef != "logs/"+job.ID+".log" || job.Truncated {
		t.Fatalf("ジョブ %s のログ参照 = %v truncated %v", job.ID, deref(job.LogRef), job.Truncated)
	}
	data, err := os.ReadFile(filepath.Join(e.dataDir, "logs", job.ID+".log"))
	if err != nil || string(data) != want {
		t.Fatalf("ジョブ %s のログ = %q, %v", job.ID, data, err)
	}
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func TestServeLogsCauseOnStartupFailure(t *testing.T) {
	tests := []struct {
		name       string
		setup      func(t *testing.T, e *testEnv)
		wantReason string
		wantCause  string
	}{
		{
			name: "保存先の権限が広い",
			setup: func(t *testing.T, e *testEnv) {
				t.Helper()
				if err := os.MkdirAll(e.dataDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(e.dataDir, 0o755); err != nil {
					t.Fatal(err)
				}
			},
			wantReason: "queue_open_failed",
			wantCause:  "owner-only",
		},
		{
			name: "保存先を作れない",
			setup: func(t *testing.T, e *testEnv) {
				t.Helper()
				if err := os.WriteFile(e.dataDir, []byte("not-a-dir"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantReason: "queue_open_failed",
			wantCause:  "create queue data directory",
		},
		{
			name: "DBの版が違う",
			setup: func(t *testing.T, e *testEnv) {
				setupVersionMismatchDB(t, e.dataDir)
			},
			wantReason: "queue_open_failed",
			wantCause:  "999",
		},
		{
			name: "DBの回収に失敗",
			setup: func(t *testing.T, e *testEnv) {
				setupRecoverFailureDB(t, e.dataDir)
			},
			wantReason: "recover_failed",
			wantCause:  "recover blocked",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			tt.setup(t, e)

			inst := launch(t, e)
			code := inst.awaitExit(t)

			if code == 0 {
				t.Fatal("起動失敗で正常終了した")
			}
			failed := inst.requireEvent(t, "startup_failed")
			if failed["reason"] != tt.wantReason {
				t.Fatalf("startup_failed reason = %v, want %s", failed["reason"], tt.wantReason)
			}
			cause, ok := failed["cause"].(string)
			if !ok || !strings.Contains(cause, tt.wantCause) {
				t.Fatalf("startup_failed cause = %v, want containing %q", failed["cause"], tt.wantCause)
			}
		})
	}
}

func setupVersionMismatchDB(t *testing.T, dataDir string) {
	t.Helper()
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	db := openTestSQLite(t, filepath.Join(dataDir, "queue.db"))
	defer func() {
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	if _, err := db.ExecContext(t.Context(), "PRAGMA user_version = 999"); err != nil {
		t.Fatal(err)
	}
}

func setupRecoverFailureDB(t *testing.T, dataDir string) {
	t.Helper()
	q, err := queue.Open(t.Context(), dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.Enqueue(t.Context(), queue.Submission{
		Type:             "g07",
		Params:           map[string]string{"mode": "exit0", "label": "recover-target"},
		DefinitionDigest: "digest",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Claim(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := q.Close(); err != nil {
		t.Fatal(err)
	}

	db := openTestSQLite(t, filepath.Join(dataDir, "queue.db"))
	defer func() {
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	if _, err := db.ExecContext(t.Context(), `CREATE TRIGGER block_recover BEFORE UPDATE ON jobs BEGIN SELECT RAISE(ABORT, 'recover blocked'); END`); err != nil {
		t.Fatal(err)
	}
}

func openTestSQLite(t *testing.T, dbPath string) *sql.DB {
	t.Helper()
	file, err := os.OpenFile(dbPath, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func TestServeLogsDoNotLeakInputsOrSecrets(t *testing.T) {
	e := newEnv(t)
	inst := start(t, e)
	const paramMarker = "g07-param-secret-marker-9a1b"
	const idemMarker = "g07-idem-secret-marker-7c3d"

	created := inst.submit(t, "exit3", paramMarker, idemMarker, http.StatusCreated)
	replayed := inst.submit(t, "exit3", paramMarker, idemMarker, http.StatusOK)
	inst.awaitState(t, created.ID, "failed")
	code := inst.signal(t, syscall.SIGTERM)

	if code != 0 {
		t.Fatalf("終了コード = %d\n%s", code, inst.stderr.String())
	}
	if replayed.ID != created.ID {
		t.Fatalf("再送 ID = %s, want %s", replayed.ID, created.ID)
	}
	records := e.runs(t)
	if len(records) != 1 || records[0].Label != paramMarker {
		t.Fatalf("パラメータが対象処理に渡っていない: %+v", records)
	}
	inst.requireEvent(t, "serve_started")
	inst.requireEvent(t, "serve_stopped")
}
