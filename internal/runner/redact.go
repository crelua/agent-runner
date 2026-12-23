package runner

import (
	"bytes"
	"io"
	"slices"
	"strings"
)

const (
	redactionMarker = "[REDACTED]"
	partialMatch    = -1
)

// redactValues は子に渡す環境と同じ文字列から、先頭バイト別に照合候補を保持する。
type redactValues map[byte][]string

func newRedactValues(env, names []string) redactValues {
	if len(names) == 0 {
		return nil
	}
	values := make(redactValues)
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		if value != "" && slices.Contains(names, name) {
			values[value[0]] = append(values[value[0]], value)
		}
	}
	for _, group := range values {
		slices.SortFunc(group, func(a, b string) int { return len(b) - len(a) })
	}
	return values
}

// next は左端の置き換え位置と消費するバイト数を返す。長い一致の可能性が
// 残るときは、短い完全一致があってもその位置から次の入力を待つ。
func (v redactValues) next(p []byte, final bool) (offset, width int) {
	for i, first := range p {
		for _, value := range v[first] {
			if bytes.HasPrefix(p[i:], []byte(value)) {
				return i, len(value)
			}
			if !final && len(p)-i < len(value) && bytes.HasPrefix([]byte(value), p[i:]) {
				return i, partialMatch
			}
		}
	}
	return len(p), 0
}

func (v redactValues) write(dst io.Writer, p []byte, final bool) ([]byte, error) {
	for len(p) > 0 {
		offset, width := v.next(p, final)
		if offset > 0 {
			if _, err := dst.Write(p[:offset]); err != nil {
				return nil, err
			}
		}
		if width <= 0 {
			return p[offset:], nil
		}
		if _, err := io.WriteString(dst, redactionMarker); err != nil {
			return nil, err
		}
		p = p[offset+width:]
	}
	return nil, nil
}

func (v redactValues) diagnostic(message string) string {
	if len(v) == 0 {
		return message
	}
	var safe strings.Builder
	// strings.Builder の書込みは失敗しない。診断にはログの保存上限を適用しない。
	_, _ = v.write(&safe, []byte(message), true)
	return safe.String()
}

type redactingLog struct {
	dst     *cappedLog
	values  redactValues
	pending []byte
}

func (l *redactingLog) Write(p []byte) (int, error) {
	if l.dst.err != nil {
		return 0, l.dst.err
	}
	if l.dst.truncated {
		return len(p), nil
	}
	input := p
	if len(l.pending) > 0 {
		l.pending = append(l.pending, p...)
		input = l.pending
	}
	remaining, err := l.values.write(l.dst, input, false)
	l.pending = append(l.pending[:0], remaining...)
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

func (l *redactingLog) finish() {
	if l.dst.err == nil && !l.dst.truncated {
		// 失敗は途中の書込みと同じく cappedLog.err に記録される。
		_, _ = l.values.write(l.dst, l.pending, true)
	}
	l.pending = nil
}
