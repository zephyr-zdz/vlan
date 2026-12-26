package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime/debug"
	"testing"
)

func TestLogFileRotates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vlan.log")
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), maxLogSize-5), 0o600); err != nil {
		t.Fatal(err)
	}
	log, err := openLog(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		log.file.Close() // the one after the rotation
		_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
	}()
	for _, line := range []string{"one\n", "two\n", "three\n"} {
		if _, err := log.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	old, err := os.Stat(path + ".old")
	if err != nil || old.Size() != maxLogSize-1 {
		t.Errorf("old log: %v, %v", old, err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "two\nthree\n" {
		t.Errorf("new log: %q, %v", data, err)
	}
}
