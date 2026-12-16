package runner

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
)

const logLimit = 1 << 20

type cappedLog struct {
	dst       io.Writer
	cancel    context.CancelFunc
	written   int
	truncated bool
	err       error
}

func (l *cappedLog) Write(p []byte) (int, error) {
	if l.err != nil {
		return 0, l.err
	}
	size := min(len(p), logLimit-l.written)
	if size < len(p) {
		l.truncated = true
	}
	if size > 0 {
		n, err := l.dst.Write(p[:size])
		l.written += n
		if err == nil && n != size {
			err = io.ErrShortWrite
		}
		if err != nil {
			l.err = err
			l.cancel()
			return n, err
		}
	}
	// 保存上限後も読み捨てを続け、出力の多い子をパイプ満杯で停止させない。
	return len(p), nil
}

func openLog(dataDir, id string) (io.WriteCloser, string, error) {
	number, err := strconv.ParseInt(id, 10, 64)
	if err != nil || number <= 0 || strconv.FormatInt(number, 10) != id {
		return nil, "", errors.New("invalid log id")
	}
	if !filepath.IsAbs(dataDir) {
		return nil, "", errors.New("log data directory must be absolute")
	}
	dataDir = filepath.Clean(dataDir)
	if err := privateDirectory(dataDir); err != nil {
		return nil, "", err
	}
	if err := privateDirectory(filepath.Join(dataDir, "logs")); err != nil {
		return nil, "", err
	}

	// 既存ログやリンクを上書きせず、同じIDの再実行による証跡の破壊も拒否する。
	ref := "logs/" + id + ".log"
	file, err := os.OpenFile(filepath.Join(dataDir, filepath.FromSlash(ref)), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, "", err
	}
	return file, ref, nil
}

func privateDirectory(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return errors.New("log directory must be owner-only")
	}
	return nil
}
