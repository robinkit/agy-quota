package agent

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
)

const (
	// DefaultLogMaxBytes 默认单日志文件大小上限（5 MiB），超出后自动轮转到 agent.log.1。
	DefaultLogMaxBytes int64 = 5 * 1024 * 1024
)

// RotatingFileWriter 实现轻量级单文件大小轮转写入器，避免后台采集器日志无限膨胀。
type RotatingFileWriter struct {
	mu       sync.Mutex
	path     string
	maxBytes int64
	file     *os.File
	size     int64
}

// NewRotatingFileWriter 打开或创建带单文件轮转的日志文件（权限 0600）。
func NewRotatingFileWriter(path string, maxBytes int64) (*RotatingFileWriter, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultLogMaxBytes
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	w := &RotatingFileWriter{
		path:     path,
		maxBytes: maxBytes,
	}
	if err := w.openLocked(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *RotatingFileWriter) openLocked() error {
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	w.file = f
	w.size = info.Size()
	return nil
}

// Write 写入日志并在超过上限时自动轮转到 <path>.1。
func (w *RotatingFileWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.file == nil {
		if err := w.openLocked(); err != nil {
			return 0, err
		}
	}
	if w.size > 0 && w.size+int64(len(p)) > w.maxBytes {
		if err := w.rotateLocked(); err != nil {
			return 0, err
		}
	}
	n, err := w.file.Write(p)
	w.size += int64(n)
	return n, err
}

func (w *RotatingFileWriter) rotateLocked() error {
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
	backup := w.path + ".1"
	_ = os.Remove(backup)
	if err := os.Rename(w.path, backup); err != nil && !os.IsNotExist(err) {
		// 若重命名失败则截断原文件以防阻塞写入
		f, openErr := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if openErr != nil {
			return err
		}
		w.file = f
		w.size = 0
		return nil
	}
	return w.openLocked()
}

// Close 关闭底层日志文件句柄。
func (w *RotatingFileWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}

// NewAgentLogger 创建同时输出到标准输出与轮转日志文件（~/.agy-quota/agent.log）的日志记录器。
func NewAgentLogger(logPath string, alsoStdout bool) (*log.Logger, io.Closer, error) {
	rot, err := NewRotatingFileWriter(logPath, DefaultLogMaxBytes)
	if err != nil {
		if alsoStdout {
			return log.New(os.Stdout, "", log.LstdFlags), io.NopCloser(nil), err
		}
		return nil, nil, err
	}
	var out io.Writer = rot
	if alsoStdout {
		out = io.MultiWriter(os.Stdout, rot)
	}
	return log.New(out, "", log.LstdFlags), rot, nil
}
