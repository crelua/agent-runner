package worker_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crelua/agent-runner/internal/jobdef"
	"github.com/crelua/agent-runner/internal/queue"
	"github.com/crelua/agent-runner/internal/runner"
	"github.com/crelua/agent-runner/internal/worker"
)

const (
	testType = "job"
	waitFor  = 10 * time.Second
	// longPoll は再確認間隔による進行を除外し、起床通知や待機中ジョブだけで進むことを確認するための値。
	longPoll = time.Hour
)

// fixture は実体のある固定実行ファイル・基底ディレクトリと、その検証済み定義を表す。
type fixture struct {
	root       string
	baseDir    string
	executable string
	dataDir    string
	defs       *jobdef.Set
	def        *jobdef.Definition
}

// childScript は引数の終了コードで終了し、出力を残す。sleep のときは開始を出力して待機する。
const childScript = `#!/bin/sh
if [ "$1" = sleep ]; then
  printf ready
  exec sleep 60
fi
printf 'out-%s' "$1"
exit "$1"
`

func newFixture(t *testing.T) *fixture {
	t.Helper()

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{
		root:       root,
		baseDir:    filepath.Join(root, "base"),
		executable: filepath.Join(root, "bin", "tool"),
		dataDir:    filepath.Join(root, "data"),
	}
	for _, dir := range []string{
		filepath.Join(f.baseDir, "work"),
		filepath.Join(f.baseDir, "other"),
		filepath.Join(root, "outside"),
		filepath.Join(root, "bin"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(f.executable, []byte(childScript), 0o700); err != nil {
		t.Fatal(err)
	}
	f.defs = f.parse(t, testType, []any{"{{code}}"})
	def, ok := f.defs.Lookup(testType)
	if !ok {
		t.Fatal("定義が見つからない")
	}
	f.def = def
	return f
}

// parse は fixture の実体を使う定義集合を作る。種別名や引数を変えると別のダイジェストになる。
func (f *fixture) parse(t *testing.T, jobType string, args []any) *jobdef.Set {
	t.Helper()

	data, err := json.Marshal(map[string]any{"jobs": map[string]any{
		jobType: map[string]any{
			"executable":     f.executable,
			"baseDir":        f.baseDir,
			"args":           args,
			"parameters":     map[string]any{"code": []any{"0", "3", "sleep"}},
			"envAllow":       []any{},
			"timeoutSeconds": 60,
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	set, err := jobdef.Parse(data)
	if err != nil {
		t.Fatalf("定義を検証できない: %v", err)
	}
	return set
}

// store は実際の SQLite キューを包み、操作の順序を記録し、障害を注入する。
// フックは Run の開始前に設定し、Run の実行中は変更しない。
type store struct {
	*queue.Queue

	// afterClaim は claim のコミット後、ワーカーへ返す前に呼ばれる。
	afterClaim func(queue.Job)
	// claim・get・cancel・finish は非 nil なら実キューの代わりに呼ばれる。
	claim  func(ctx context.Context) (queue.Job, error)
	get    func(ctx context.Context, id string) (queue.Job, error)
	cancel func(ctx context.Context, id string) (queue.Job, queue.CancelDisposition, error)
	finish func(ctx context.Context, id string, outcome queue.Outcome) (queue.Job, error)
	// beforeFinish は Finish の前に呼ばれる。
	beforeFinish func(id string)

	mu       sync.Mutex
	events   []string
	claims   int
	attempts chan struct{}
	finished chan string
}

func newStore(t *testing.T, dataDir string) *store {
	t.Helper()

	q, err := queue.Open(t.Context(), dataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := q.Close(); err != nil {
			t.Error(err)
		}
	})
	return &store{Queue: q, attempts: make(chan struct{}, 1024), finished: make(chan string, 1024)}
}

func (s *store) record(event string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
}

func (s *store) recorded() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.events...)
}

func (s *store) claimCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.claims
}

func (s *store) Claim(ctx context.Context) (queue.Job, error) {
	defer func() { s.attempts <- struct{}{} }()
	claim := s.Queue.Claim
	if s.claim != nil {
		claim = s.claim
	}
	job, err := claim(ctx)
	if err != nil {
		return job, err
	}
	s.mu.Lock()
	s.claims++
	s.mu.Unlock()
	s.record("claim:" + job.ID)
	if s.afterClaim != nil {
		s.afterClaim(job)
	}
	return job, nil
}

func (s *store) Get(ctx context.Context, id string) (queue.Job, error) {
	if s.get != nil {
		return s.get(ctx, id)
	}
	return s.Queue.Get(ctx, id)
}

func (s *store) Cancel(ctx context.Context, id string) (queue.Job, queue.CancelDisposition, error) {
	if s.cancel != nil {
		return s.cancel(ctx, id)
	}
	return s.Queue.Cancel(ctx, id)
}

func (s *store) Finish(ctx context.Context, id string, outcome queue.Outcome) (queue.Job, error) {
	if s.beforeFinish != nil {
		s.beforeFinish(id)
	}
	finish := s.Queue.Finish
	if s.finish != nil {
		finish = s.finish
	}
	job, err := finish(ctx, id, outcome)
	if err == nil {
		s.record("finish:" + id)
		s.finished <- id
	}
	return job, err
}

// awaitAttempt は次の claim の試行（成功・失敗を問わない）が戻るまで待つ。
func (s *store) awaitAttempt(t *testing.T) {
	t.Helper()
	receive(t, s.attempts, "claim の試行")
}

func (s *store) awaitFinished(t *testing.T, want string) {
	t.Helper()
	if got := receive(t, s.finished, "結果の確定"); got != want {
		t.Fatalf("確定したジョブ = %q, want %q", got, want)
	}
}

// executor は直接子の実行を置き換える。各呼出しはテストが応答するか ctx が取り消されるまで戻らない。
type executor struct {
	calls  chan *call
	count  atomic.Int32
	active atomic.Int32
	peak   atomic.Int32
}

type call struct {
	id    string
	inv   jobdef.Invocation
	ctx   context.Context
	reply chan runner.Result
}

func newExecutor() *executor {
	return &executor{calls: make(chan *call, 1024)}
}

func (e *executor) execute(ctx context.Context, inv jobdef.Invocation, id, _ string) runner.Result {
	e.count.Add(1)
	n := e.active.Add(1)
	defer e.active.Add(-1)
	for {
		peak := e.peak.Load()
		if n <= peak || e.peak.CompareAndSwap(peak, n) {
			break
		}
	}

	c := &call{id: id, inv: inv, ctx: ctx, reply: make(chan runner.Result, 1)}
	e.calls <- c
	select {
	case r := <-c.reply:
		return r
	case <-ctx.Done():
		// 実際の runner と同様に、親 context の取消は直接子の停止・回収後の canceled として返る。
		return runner.Result{Started: true, ErrorCode: "canceled"}
	}
}

func (e *executor) next(t *testing.T) *call {
	t.Helper()
	return receive(t, e.calls, "子の実行")
}

// succeed は終了コード 0・ログ参照ありの成功を返す。
func (c *call) succeed() {
	c.reply <- runner.Result{Started: true, ExitCode: ptr(0), LogRef: ptr("logs/" + c.id + ".log")}
}

// running は起動したワーカーを表す。
type running struct {
	w    *worker.Worker
	stop context.CancelFunc
	done chan error
}

type workerOption func(*worker.Options)

func withPoll(d time.Duration) workerOption {
	return func(o *worker.Options) { o.PollInterval = d }
}

func withDefinitions(defs worker.Definitions) workerOption {
	return func(o *worker.Options) { o.Definitions = defs }
}

func withExecutor(execute worker.Executor) workerOption {
	return func(o *worker.Options) { o.Execute = execute }
}

func newWorker(t *testing.T, f *fixture, s *store, e *executor, opts ...workerOption) *worker.Worker {
	t.Helper()

	o := worker.Options{Store: s, Definitions: f.defs, DataDir: f.dataDir, PollInterval: longPoll}
	if e != nil {
		o.Execute = e.execute
	}
	for _, opt := range opts {
		opt(&o)
	}
	w, err := worker.New(o)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// start は Run を開始し、テスト終了時に停止して戻りを待つ。
func start(t *testing.T, w *worker.Worker) *running {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	return startWith(ctx, t, stop, w)
}

func startWith(ctx context.Context, t *testing.T, stop context.CancelFunc, w *worker.Worker) *running {
	t.Helper()
	r := &running{w: w, stop: stop, done: make(chan error, 1)}
	go func() { r.done <- w.Run(ctx) }()
	t.Cleanup(func() {
		stop()
		timer := time.NewTimer(waitFor)
		defer timer.Stop()
		select {
		case err := <-r.done:
			r.done <- err
		case <-timer.C:
			t.Error("ワーカーが停止しない")
		}
	})
	return r
}

// wait は Run の戻り値を待つ。
func (r *running) wait(t *testing.T) error {
	t.Helper()
	err := receive(t, r.done, "Run の終了")
	r.done <- err
	return err
}

func enqueue(t *testing.T, f *fixture, s *store, code, workDir string) string {
	t.Helper()
	got, err := s.Enqueue(t.Context(), queue.Submission{
		Type:             testType,
		Params:           map[string]string{"code": code},
		WorkDir:          workDir,
		DefinitionDigest: f.def.Digest(),
	})
	if err != nil || !got.Created {
		t.Fatalf("enqueue = %+v, %v", got, err)
	}
	return got.Job.ID
}

func getJob(t *testing.T, s *store, id string) queue.Job {
	t.Helper()
	job, err := s.Queue.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func receive[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	timer := time.NewTimer(waitFor)
	defer timer.Stop()
	select {
	case v := <-ch:
		return v
	case <-timer.C:
		t.Fatalf("%s を待ちきれない", what)
		panic("unreachable")
	}
}

// awaitCanceled は実行 context が取り消されるまで待つ。
func (c *call) awaitCanceled(t *testing.T, what string) {
	t.Helper()
	timer := time.NewTimer(waitFor)
	defer timer.Stop()
	select {
	case <-c.ctx.Done():
	case <-timer.C:
		t.Fatalf("%s の実行 context が取り消されない", what)
	}
}

func assertState(t *testing.T, job queue.Job, state queue.State, errorCode *string) {
	t.Helper()
	if job.State != state {
		t.Fatalf("ジョブ %s の状態 = %q, want %q", job.ID, job.State, state)
	}
	if fmt.Sprint(deref(job.ErrorCode)) != fmt.Sprint(deref(errorCode)) {
		t.Fatalf("ジョブ %s の errorCode = %v, want %v", job.ID, deref(job.ErrorCode), deref(errorCode))
	}
}

func deref[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

func ptr[T any](v T) *T { return &v }
