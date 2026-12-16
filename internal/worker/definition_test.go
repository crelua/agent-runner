package worker_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/crelua/agent-runner/internal/queue"
)

func TestRunRejectsMismatchedDefinitionWithoutStartingChild(t *testing.T) {
	tests := []struct {
		name    string
		workDir string
		// change は投入後・ワーカー起動前に定義や実体を変更し、ワーカーへ渡す定義集合を返す。
		change    func(t *testing.T, f *fixture) workerOption
		errorCode string
	}{
		{
			name: "種別の欠落",
			change: func(t *testing.T, f *fixture) workerOption {
				return withDefinitions(f.parse(t, "other", []any{"{{code}}"}))
			},
			errorCode: "definition_changed",
		},
		{
			name: "ダイジェストの変更",
			change: func(t *testing.T, f *fixture) workerOption {
				return withDefinitions(f.parse(t, testType, []any{"--flag", "{{code}}"}))
			},
			errorCode: "definition_changed",
		},
		{
			name: "固定実行ファイルの消失",
			change: func(t *testing.T, f *fixture) workerOption {
				mustRemove(t, f.executable)
				return nil
			},
			errorCode: "definition_changed",
		},
		{
			name:    "作業ディレクトリの消失",
			workDir: "work",
			change: func(t *testing.T, f *fixture) workerOption {
				mustRemove(t, filepath.Join(f.baseDir, "work"))
				return nil
			},
			errorCode: "invalid_workdir",
		},
		{
			name:    "シンボリックリンクによる基底外への逸脱",
			workDir: "work",
			change: func(t *testing.T, f *fixture) workerOption {
				replaceWithSymlink(t, filepath.Join(f.root, "outside"), filepath.Join(f.baseDir, "work"))
				return nil
			},
			errorCode: "invalid_workdir",
		},
		{
			name:    "基底内の別ディレクトリへの付け替え",
			workDir: "work",
			change: func(t *testing.T, f *fixture) workerOption {
				replaceWithSymlink(t, filepath.Join(f.baseDir, "other"), filepath.Join(f.baseDir, "work"))
				return nil
			},
			errorCode: "invalid_workdir",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			s := newStore(t, f.dataDir)
			e := newExecutor()
			workDir := tt.workDir
			if workDir == "" {
				workDir = "."
			}
			id := enqueue(t, f, s, "0", workDir)
			var opts []workerOption
			if opt := tt.change(t, f); opt != nil {
				opts = append(opts, opt)
			}
			start(t, newWorker(t, f, s, e, opts...))

			s.awaitFinished(t, id)

			if got := e.count.Load(); got != 0 {
				t.Fatalf("子の実行回数 = %d, want 0", got)
			}
			job := getJob(t, s, id)
			assertState(t, job, queue.Failed, ptr(tt.errorCode))
			if job.StartedAt == nil || job.ExitCode != nil || job.LogRef != nil {
				t.Fatalf("確定したジョブ = %+v", job)
			}
		})
	}
}

func TestRunContinuesAfterDefinitionMismatch(t *testing.T) {
	f := newFixture(t)
	s := newStore(t, f.dataDir)
	e := newExecutor()
	first := enqueue(t, f, s, "0", "work")
	second := enqueue(t, f, s, "0", ".")
	mustRemove(t, filepath.Join(f.baseDir, "work"))
	start(t, newWorker(t, f, s, e))

	s.awaitFinished(t, first)
	c := e.next(t)
	if c.id != second {
		t.Fatalf("起動したジョブ = %q, want %q", c.id, second)
	}
	c.succeed()
	s.awaitFinished(t, second)
}

func mustRemove(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

func replaceWithSymlink(t *testing.T, target, link string) {
	t.Helper()
	mustRemove(t, link)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}
