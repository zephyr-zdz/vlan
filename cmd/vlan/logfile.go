package main

import (
	"os"
	"runtime/debug"
	"sync"
)

const maxLogSize = 5 << 20

// logFile is a log that keeps one older file besides the current one. launchd and
// Windows services do not manage logs themselves.
type logFile struct {
	path string

	mu   sync.Mutex
	file *os.File
	size int64
}

func openLog(path string) (*logFile, error) {
	l := &logFile{path: path}
	if err := l.open(); err != nil {
		return nil, err
	}
	// Go writes the trace of a crash to standard error, which services lose.
	crash, err := os.OpenFile(path+".crash", os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	defer crash.Close() // SetCrashOutput keeps its own copy
	return l, debug.SetCrashOutput(crash, debug.CrashOptions{})
}

func (l *logFile) open() error {
	file, err := os.OpenFile(l.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return err
	}
	l.file, l.size = file, info.Size()
	return nil
}

func (l *logFile) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.size+int64(len(p)) > maxLogSize {
		// Windows cannot rename an open file.
		l.file.Close()
		_ = os.Rename(l.path, l.path+".old") // on failure, go on with the same file
		if err := l.open(); err != nil {
			return 0, err
		}
	}
	n, err := l.file.Write(p)
	l.size += int64(n)
	return n, err
}
