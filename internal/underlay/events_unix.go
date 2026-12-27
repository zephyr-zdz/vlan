//go:build darwin || linux

package underlay

import (
	"os"

	"golang.org/x/sys/unix"
)

// Notifications are only hints to resample. In particular, a change
// unrelated to the default routes or the links does not cause a move.
func listen(events chan<- struct{}) func() {
	fd, err := routeSocket()
	if err != nil {
		return func() {}
	}
	unix.CloseOnExec(fd)
	if unix.SetNonblock(fd, true) != nil {
		unix.Close(fd)
		return func() {}
	}
	f := os.NewFile(uintptr(fd), "route notifications")
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 32<<10)
		for {
			n, err := f.Read(buf)
			if err != nil {
				return // the periodic check still runs
			}
			if routeEvent(buf[:n]) {
				select {
				case events <- struct{}{}:
				default:
				}
			}
		}
	}()
	return func() {
		f.Close()
		<-done
	}
}

func observeNetwork() snapshot {
	return snapshot{links: links(), routes: defaultRoutes()}
}
