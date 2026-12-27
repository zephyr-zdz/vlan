package service

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/windows"
)

func TestReplaceWhileRead(t *testing.T) {
	for _, name := range []string{"brief", "persistent"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "server.json")
			if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			// Allow the backup to be read but prevent replacement until close.
			p, err := windows.UTF16PtrFromString(path)
			if err != nil {
				t.Fatal(err)
			}
			h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
				nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
			if err != nil {
				t.Fatal(err)
			}
			reader := os.NewFile(uintptr(h), path)
			defer reader.Close()
			want := "old"
			synctest.Test(t, func(t *testing.T) {
				if name == "brief" {
					time.AfterFunc(25*time.Millisecond, func() { reader.Close() })
					want = "new"
				}
				start := time.Now()
				err := ReplaceConfig(path, []byte("new"))
				if name == "brief" {
					if err != nil {
						t.Fatal(err)
					}
				} else if !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
					t.Fatalf("expected a sharing error, got %v", err)
				}
				if elapsed := time.Since(start); elapsed < 25*time.Millisecond || elapsed > time.Second {
					t.Errorf("waited %v", elapsed)
				}
			})
			for file, content := range map[string]string{path: want, path + ".bak": "old"} {
				if data, err := os.ReadFile(file); err != nil || string(data) != content {
					t.Errorf("%s: got %q, %v, want %q", file, data, err, content)
				}
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 2 {
				t.Errorf("expected just the configuration and backup, got %v, %v", files, err)
			}
		})
	}
}
