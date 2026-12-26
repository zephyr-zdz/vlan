package filelock

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// region is a byte far behind the end of any file. Windows keeps everybody from reading
// what is locked, and other programs have to be able to read these files.
func region() *windows.Overlapped { return &windows.Overlapped{OffsetHigh: 1 << 30} }

func try(file *os.File) (bool, error) {
	err := windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, region())
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return false, nil
	}
	return err == nil, os.NewSyscallError("LockFileEx", err)
}

func unlock(file *os.File) { _ = windows.UnlockFileEx(windows.Handle(file.Fd()), 0, 1, 0, region()) }
