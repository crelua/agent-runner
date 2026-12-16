package queue

import (
	"path/filepath"

	"testing"
)

func newTestQueue(t *testing.T) (*Queue, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	return openTestQueue(t, dir), dir
}

func openTestQueue(t *testing.T, dir string) *Queue {
	t.Helper()
	q, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := q.Close(); err != nil {
			t.Error(err)
		}
	})
	return q
}

func reopenTestQueue(t *testing.T, q *Queue, dir string) *Queue {
	t.Helper()
	if err := q.Close(); err != nil {
		t.Fatal(err)
	}
	return openTestQueue(t, dir)
}

func enqueueTestJob(t *testing.T, q *Queue) Job {
	t.Helper()
	got, err := q.Enqueue(t.Context(), Submission{Type: "build", WorkDir: ".", DefinitionDigest: "digest"})
	if err != nil || !got.Created {
		t.Fatalf("enqueue = %+v, %v", got, err)
	}
	return got.Job
}

func claimTestJob(t *testing.T, q *Queue, id string) {
	t.Helper()
	job, err := q.Claim(t.Context())
	if err != nil || job.ID != id {
		t.Fatalf("claim = %+v, %v, want id %q", job, err, id)
	}
}

func getTestJob(t *testing.T, q *Queue, id string) Job {
	t.Helper()
	job, err := q.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return job
}
