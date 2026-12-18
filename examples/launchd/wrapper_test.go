//go:build darwin || linux

package launchd_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestWrapperExecsServeWithValidatedToken(t *testing.T) {
	for _, tt := range []struct{ name, suffix string }{
		{"LF", "\n"},
		{"EOF", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newLaunchFixture(t)
			writeFile(t, f.token, testToken+tt.suffix, 0o600)

			cmd := f.command(t)
			output, err := cmd.CombinedOutput()
			if err != nil || len(output) != 0 {
				t.Fatalf("起動時の終了状態または出力が不正: err=%v, output length=%d", err, len(output))
			}
			got, err := os.ReadFile(f.observation)
			if err != nil {
				t.Fatal(err)
			}
			want := strconv.Itoa(cmd.Process.Pid) + "\n" + testToken +
				"\n127.0.0.1\n8080\n/test/data\n/test/jobs.json\n1\nserve\n"
			if string(got) != want {
				t.Fatal("serve の起動件数、PID、環境または argv が不一致")
			}
		})
	}
}

func TestWrapperRejectsMalformedToken(t *testing.T) {
	for _, tt := range []struct{ name, body, reason string }{
		{"too-short", testToken[:63], "token file must have mode 0600, one link and 64 or 65 bytes"},
		{"too-long", testToken + "ab", "token file must have mode 0600, one link and 64 or 65 bytes"},
		{"two-lines", testToken[:32] + "\n" + testToken[32:], "invalid token format"},
		{"extra-LF", testToken + "\n\n", "token file must have mode 0600, one link and 64 or 65 bytes"},
		{"non-hex", testToken[:63] + "g\n", "invalid token format"},
		{"trailing-space", testToken + " ", "invalid token format"},
		{"embedded-nul", testToken[:32] + "\x00" + testToken[32:], "invalid token format"},
		{"CRLF", testToken[:63] + "\r\n", "invalid token format"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newLaunchFixture(t)
			writeFile(t, f.token, tt.body, 0o600)
			requireRejected(t, f, tt.reason)
		})
	}
}

func TestWrapperRejectsUnsafeTokenFile(t *testing.T) {
	const attributes = "token file must have mode 0600, one link and 64 or 65 bytes"
	const regular = "token must be a regular file"

	t.Run("missing", func(t *testing.T) {
		requireRejected(t, newLaunchFixture(t), regular)
	})
	t.Run("directory", func(t *testing.T) {
		f := newLaunchFixture(t)
		if err := os.Mkdir(f.token, 0o700); err != nil {
			t.Fatal(err)
		}
		requireRejected(t, f, regular)
	})
	t.Run("wrong-mode", func(t *testing.T) {
		f := newLaunchFixture(t)
		writeFile(t, f.token, testToken+"\n", 0o640)
		requireRejected(t, f, attributes)
	})
	t.Run("different-owner", func(t *testing.T) {
		f := newLaunchFixture(t)
		writeFile(t, f.token, testToken+"\n", 0o600)
		body, err := os.ReadFile(f.wrapper)
		if err != nil {
			t.Fatal(err)
		}
		// 実ファイルの stat はそのまま実行し、別UIDとの照合を権限変更なしで通す。
		otherUID := strconv.Itoa(os.Geteuid() + 1)
		bodyWithOtherUID := strings.Replace(string(body), "/usr/bin/id -u", "printf '%s' "+otherUID, 1)
		writeFile(t, f.wrapper, bodyWithOtherUID, 0o700)
		requireRejected(t, f, "token owner must match service UID")
	})
	t.Run("symlink", func(t *testing.T) {
		f := newLaunchFixture(t)
		source := f.token + ".source"
		writeFile(t, source, testToken+"\n", 0o600)
		if err := os.Symlink(source, f.token); err != nil {
			t.Fatal(err)
		}
		requireRejected(t, f, regular)
	})
	t.Run("hardlink", func(t *testing.T) {
		f := newLaunchFixture(t)
		writeFile(t, f.token, testToken+"\n", 0o600)
		if err := os.Link(f.token, f.token+".alias"); err != nil {
			t.Fatal(err)
		}
		requireRejected(t, f, attributes)
	})
	t.Run("group-writable-parent", func(t *testing.T) {
		f := newLaunchFixture(t)
		writeFile(t, f.token, testToken+"\n", 0o600)
		if err := os.Chmod(filepath.Dir(f.token), 0o770); err != nil {
			t.Fatal(err)
		}
		requireRejected(t, f, "token directory must be writable only by its owner")
	})
}
