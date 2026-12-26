// Package filelock lets processes take turns with a file. Only programs that use it as
// well are kept waiting. The system releases a lock when its process ends, however that
// happens.
package filelock

import (
	"errors"
	"os"
	"time"
)

// ErrBusy means that another process kept the lock for too long.
var ErrBusy = errors.New("another program is using it")

const retry = 20 * time.Millisecond

// Lock waits for the lock of an open file. The returned function releases it.
func Lock(file *os.File, wait time.Duration) (release func(), err error) {
	for deadline := time.Now().Add(wait); ; time.Sleep(retry) {
		ok, err := try(file)
		if err != nil {
			return nil, err
		}
		if ok {
			return func() { unlock(file) }, nil
		}
		if !time.Now().Before(deadline) {
			return nil, ErrBusy
		}
	}
}
