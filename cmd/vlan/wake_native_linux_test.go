package main

import (
	"testing"

	"golang.org/x/sys/unix"
)

func TestWakePacketCalls(t *testing.T) {
	var opened, bound, written, closed int
	sa := &unix.SockaddrLinklayer{Hatype: unix.ARPHRD_ETHER, Ifindex: 7, Halen: 6}
	copy(sa.Addr[:], testWired.local[:])
	driver := packetCalls{
		socket: func(domain, flags, proto int) (int, error) {
			if domain != unix.AF_PACKET || flags != unix.SOCK_RAW|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK || proto != 0 {
				t.Fatal("socket")
			}
			opened++
			return 42, nil
		},
		bind: func(fd int, a unix.Sockaddr) error {
			if fd != 42 || *a.(*unix.SockaddrLinklayer) != (unix.SockaddrLinklayer{Ifindex: 7}) {
				t.Fatal("bind")
			}
			bound++
			return nil
		},
		local: func(fd int) (unix.Sockaddr, error) {
			if fd != 42 {
				t.Fatal("local")
			}
			return sa, nil
		},
		write: func(fd int, b []byte) (int, error) {
			if fd != 42 || len(b) != 116 {
				t.Fatal("write")
			}
			written++
			return len(b), nil
		},
		close: func(fd int) error {
			if fd != 42 {
				t.Fatal("close")
			}
			closed++
			return nil
		},
	}.driver(func(string) (wakePort, bool) { return testWired, true })
	r := wakeRule{port: testWired, destination: wakeMAC{2, 0, 0, 0, 0, 2}}
	l := wakeLink{driver: driver, name: "wired7", port: testWired, rules: []wakeRule{r}, fd: -1}
	if !l.open() || !l.send(r.frame(), func() bool { return true }) {
		t.Fatal("send")
	}
	sa.Ifindex++
	if l.send(r.frame(), func() bool { return true }) {
		t.Fatal("changed binding")
	}
	l.close()
	if opened != 1 || bound != 1 || written != 1 || closed != 1 {
		t.Fatal("unexpected syscall counts")
	}
}
