package runner

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExecutePrivateLog(t *testing.T) {
	f := newFixture(t)
	result := Execute(testContext(t), f.invocation(t, "exit", "0"), "1", f.dataDir)
	requireSuccess(t, result)

	for path, want := range map[string]os.FileMode{
		f.dataDir: 0o700, filepath.Join(f.dataDir, "logs"): 0o700,
		filepath.Join(f.dataDir, "logs", "1.log"): 0o600,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Fatalf("permissions = %o, want %o", info.Mode().Perm(), want)
		}
	}
}

func TestExecuteRejectsUnsafeLogDirectory(t *testing.T) {
	cases := []string{"public_data", "public_logs", "symlink_data", "symlink_logs", "file_logs", "relative_data"}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			inv := f.invocation(t, "observe")
			prepareUnsafeDirectory(t, &f, name)

			result := Execute(testContext(t), inv, "1", f.dataDir)

			if result.Started || result.ExitCode != nil || result.LogRef != nil || result.ErrorCode != "log_io" {
				t.Fatalf("result = %+v", result)
			}
			want := "log directory must be owner-only"
			switch name {
			case "file_logs":
				want = filepath.Join(f.dataDir, "logs")
			case "relative_data":
				want = "log data directory must be absolute"
			}
			if !strings.Contains(result.Cause, "open job log:") || !strings.Contains(result.Cause, want) {
				t.Fatalf("cause = %q, want open failure containing %q", result.Cause, want)
			}
		})
	}
}

func TestExecutePreservesExistingLog(t *testing.T) {
	for _, symlink := range []bool{false, true} {
		t.Run(map[bool]string{true: "symlink", false: "regular"}[symlink], func(t *testing.T) {
			f := newFixture(t)
			mustMkdir(t, filepath.Join(f.dataDir, "logs"))
			path := filepath.Join(f.dataDir, "logs", "1.log")
			target := path
			if symlink {
				target = filepath.Join(f.baseDir, "untouched")
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(target, []byte("original"), 0o600); err != nil {
				t.Fatal(err)
			}

			result := Execute(testContext(t), f.invocation(t, "observe"), "1", f.dataDir)

			if result.Started || result.ErrorCode != "log_io" || result.LogRef != nil {
				t.Fatalf("result = %+v", result)
			}
			if !strings.Contains(result.Cause, "open job log:") || !strings.Contains(result.Cause, path) {
				t.Fatalf("cause = %q, want open failure for %q", result.Cause, path)
			}
			got, err := os.ReadFile(target)
			if err != nil || !bytes.Equal(got, []byte("original")) {
				t.Fatalf("existing log changed: %q, %v", got, err)
			}
		})
	}
}

func TestExecuteRejectsInvalidLogID(t *testing.T) {
	for _, id := range []string{"", "0", "-1", "01", "../escape", "1/2", "9223372036854775808"} {
		t.Run(id, func(t *testing.T) {
			f := newFixture(t)

			result := Execute(testContext(t), f.invocation(t, "observe"), id, f.dataDir)

			if result.Started || result.LogRef != nil || result.ErrorCode != "log_io" || result.Cause != "open job log: invalid log id" {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}
