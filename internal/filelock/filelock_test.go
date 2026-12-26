package filelock

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	var files [2]*os.File
	for i := range files {
		file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		files[i] = file
	}
	release, err := Lock(files[0], 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(files[1], 50*time.Millisecond); !errors.Is(err, ErrBusy) {
		t.Fatalf("got the lock twice: %v", err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Errorf("the lock keeps others from writing: %v", err)
	}
	released := make(chan struct{})
	go func() {
		defer close(released)
		time.Sleep(50 * time.Millisecond)
		release()
	}()
	second, err := Lock(files[1], 5*time.Second)
	<-released
	if err != nil {
		t.Fatal(err)
	}
	second()
}
