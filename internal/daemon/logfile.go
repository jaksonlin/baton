package daemon

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"baton/internal/config"
)

const (
	maxLogBytes     = 2 << 20 // 2 MiB single-file rotation threshold
	maxLogReadBytes = 64 << 10
	maxLogTailLines = 500
)

// OpenLogFile ensures parent dir exists, rotates oversized logs (>2 MiB) into ".1",
// and opens the log file for append-only client diagnostics.
func OpenLogFile(path string) (*os.File, string, error) {
	if strings.TrimSpace(path) == "" {
		path = config.DefaultLogPath()
	}
	path = config.ExpandHome(path)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, "", fmt.Errorf("mkdir log dir: %w", err)
	}
	if info, err := os.Stat(path); err == nil && !info.IsDir() && info.Size() > maxLogBytes {
		backup := path + ".1"
		_ = os.Remove(backup)
		_ = os.Rename(path, backup)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, "", fmt.Errorf("open log %q: %w", path, err)
	}
	return f, path, nil
}

// ReadLogTail returns up to the last maxLines lines from the tail of path.
func ReadLogTail(path string, maxLines int) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", nil
	}
	if maxLines <= 0 {
		maxLines = 150
	}
	if maxLines > maxLogTailLines {
		maxLines = maxLogTailLines
	}

	path = config.ExpandHome(path)
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	size := info.Size()
	if size == 0 {
		return "", nil
	}
	offset := int64(0)
	if size > maxLogReadBytes {
		offset = size - maxLogReadBytes
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return "", err
		}
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return "", err
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if offset > 0 {
		if nl := strings.IndexByte(text, '\n'); nl >= 0 {
			text = text[nl+1:]
		}
	}
	text = strings.TrimRight(text, "\n")
	if text == "" {
		return "", nil
	}
	lines := strings.Split(text, "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n") + "\n", nil
}
