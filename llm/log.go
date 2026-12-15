// Copyright (c) 2026 Neomantra Corp.
// SPDX-License-Identifier: MIT

package llm

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var (
	logOnce   sync.Once
	logMu     sync.Mutex
	logWriter io.Writer
)

func ensureEnvLog() {
	logOnce.Do(func() {
		p := strings.TrimSpace(os.Getenv("NEBULA_APPS_LOG"))
		if p == "" {
			return
		}
		if f, err := openAppendFile(p); err == nil {
			logMu.Lock()
			if logWriter == nil {
				logWriter = f
			} else {
				_ = f.Close()
			}
			logMu.Unlock()
		}
	})
}

func openAppendFile(path string) (*os.File, error) {
	clean := filepath.Clean(path)
	if dir := filepath.Dir(clean); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	return os.OpenFile(clean, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
}

// OpenLogFile opens path in append mode and installs it as the structured
// diagnostic log sink for all LLM turns, tool calls, and errors. The caller
// should close the returned closer on process exit.
func OpenLogFile(path string) (io.Closer, error) {
	f, err := openAppendFile(path)
	if err != nil {
		return nil, err
	}
	SetLogWriter(f)
	Logf("session started (log=%s)", filepath.Clean(path))
	return closerFunc(func() error {
		SetLogWriter(nil)
		return f.Close()
	}), nil
}

type closerFunc func() error

func (fn closerFunc) Close() error { return fn() }

// SetLogWriter sets or clears the diagnostic io.Writer used by Logf.
func SetLogWriter(w io.Writer) {
	logMu.Lock()
	logWriter = w
	logMu.Unlock()
}

// Logf writes a timestamped, untruncated diagnostic line when a log writer or
// $NEBULA_APPS_LOG is active. Safe for concurrent callers.
func Logf(format string, args ...any) {
	ensureEnvLog()
	logMu.Lock()
	w := logWriter
	logMu.Unlock()
	if w == nil {
		return
	}
	msg := strings.TrimRight(fmt.Sprintf(format, args...), "\r\n")
	ts := time.Now().Format(time.RFC3339Nano)
	logMu.Lock()
	_, _ = fmt.Fprintf(w, "%s %s\n", ts, msg)
	logMu.Unlock()
}
