package runner

import (
	"bytes"
	"strings"
	"testing"
)

func TestRedactingLogChunkBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
		values            []string
	}{
		{"adjacent_and_repeated", "xkeykey:key!", "x[REDACTED][REDACTED]:[REDACTED]!", []string{"key"}},
		{"longest_at_same_offset", "abcab", "[REDACTED][REDACTED]", []string{"ab", "abc"}},
		{"leftmost_overlapping", "zababa", "z[REDACTED]ba", []string{"aba", "bab"}},
		{"mismatch_then_real_match", "ababc:abc:ab", "ab[REDACTED]:[REDACTED]:ab", []string{"abc"}},
		{"newline_punctuation_and_utf8", "a鍵\n/!?🔑b", "a[REDACTED][REDACTED]b", []string{"鍵\n/!?", "🔑"}},
		{"one_byte", "aXaX", "a[REDACTED]a[REDACTED]", []string{"X"}},
		{"raw_bytes", "a\xff\x80b", "a[REDACTED]b", []string{"\xff\x80"}},
		{"eof_finds_match_inside_unfinished_prefix", "ab", "a[REDACTED]", []string{"abc", "b"}},
		{"no_values", "key", "key", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for split := 0; split <= len(tc.input); split++ {
				requireRedactedChunks(t, tc.values, tc.want, tc.input[:split], tc.input[split:])
			}
			chunks := make([]string, 0, len(tc.input))
			for i := 0; i < len(tc.input); i++ {
				chunks = append(chunks, tc.input[i:i+1])
			}
			requireRedactedChunks(t, tc.values, tc.want, chunks...)
		})
	}
}

func TestRedactingLogWritesSafePrefixImmediately(t *testing.T) {
	var saved bytes.Buffer
	log := testRedactingLog(&saved, "key", "key-long")

	writeRedactionChunk(t, log, "ready:key")
	if got := saved.String(); got != "ready:" {
		t.Fatalf("最初の書込み後 = %q", got)
	}
	writeRedactionChunk(t, log, "-lost:key-lo")
	if got := saved.String(); got != "ready:[REDACTED]-lost:" {
		t.Fatalf("次の書込み後 = %q", got)
	}
	log.finish()
	if got := saved.String(); got != "ready:[REDACTED]-lost:[REDACTED]-lo" {
		t.Fatalf("出力終了後 = %q", got)
	}
}

func TestRedactingLogCapsTransformedBytes(t *testing.T) {
	const limit = 1 << 20
	const marker = "[REDACTED]"
	long := strings.Repeat("s", 64<<10)
	for _, tc := range []struct {
		name          string
		value, tail   string
		prefixLen     int
		wantTail      string
		wantTruncated bool
	}{
		{"below", "key", "", limit - len(marker) - 1, marker, false},
		{"exact", "key", "", limit - len(marker), marker, false},
		{"marker_crosses_limit", "key", "", limit - 3, "[RE", true},
		{"full_log_receives_more", "key", "more", limit - len(marker), marker, true},
		{"long_value_shrinks", long, "!", limit - len(marker) - 1, marker + "!", false},
		{"unfinished_prefix_at_eof", "key", "", limit - 1, "k", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var saved bytes.Buffer
			log := testRedactingLog(&saved, tc.value)
			prefix := strings.Repeat("x", tc.prefixLen)
			secondEnd := len(tc.value)
			if tc.name == "unfinished_prefix_at_eof" {
				secondEnd--
			}

			writeRedactionChunk(t, log, prefix+tc.value[:1])
			writeRedactionChunk(t, log, tc.value[1:secondEnd])
			writeRedactionChunk(t, log, tc.tail)
			log.finish()

			if got := saved.String(); got != prefix+tc.wantTail || log.dst.truncated != tc.wantTruncated {
				t.Fatalf("保存長 = %d, 末尾 = %q, truncated = %v", len(got), got[min(tc.prefixLen, len(got)):], log.dst.truncated)
			}
		})
	}
}

func TestRedactValuesUseOnlyNonemptyChildEnvironmentValues(t *testing.T) {
	values := newRedactValues([]string{"EMPTY=", "SELECTED=a=b", "VISIBLE=visible"}, []string{"MISSING", "EMPTY", "SELECTED"})
	var saved bytes.Buffer
	log := &redactingLog{dst: &cappedLog{dst: &saved}, values: values}

	writeRedactionChunk(t, log, "visible:a=b")
	log.finish()

	if got := saved.String(); got != "visible:[REDACTED]" {
		t.Fatalf("保存結果 = %q", got)
	}
}
