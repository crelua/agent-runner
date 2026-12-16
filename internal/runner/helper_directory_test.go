package runner

import (
	"os"
	"path/filepath"
	"testing"
)

func prepareUnsafeDirectory(t *testing.T, f *fixture, kind string) {
	t.Helper()
	mustMkdir(t, f.dataDir)
	path := f.dataDir
	if kind == "public_logs" || kind == "symlink_logs" || kind == "file_logs" {
		path = filepath.Join(f.dataDir, "logs")
	}
	switch kind {
	case "public_data", "public_logs":
		mustMkdir(t, path)
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatal(err)
		}
	case "symlink_data", "symlink_logs":
		if kind == "symlink_data" {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(f.baseDir, path); err != nil {
			t.Fatal(err)
		}
	case "file_logs":
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	case "relative_data":
		f.dataDir = "relative"
	default:
		t.Fatalf("unknown directory case %q", kind)
	}
}
