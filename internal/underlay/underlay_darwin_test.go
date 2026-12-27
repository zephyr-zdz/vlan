package underlay

import (
	"net"
	"testing"

	"golang.org/x/sys/unix"
)

// TestBind binds sockets in use, for both families and for one, and lets them go again.
func TestBind(t *testing.T) {
	loopback, err := net.InterfaceByName("lo0")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		network       string
		level, option int
	}{
		{"udp", unix.IPPROTO_IPV6, unix.IPV6_BOUND_IF},
		{"udp4", unix.IPPROTO_IP, unix.IP_BOUND_IF},
	} {
		conn, err := net.ListenUDP(test.network, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		before := conn.LocalAddr().String()
		for name, want := range map[string]int{"lo0": loopback.Index, "": 0} {
			if err := Bind(conn, name); err != nil {
				t.Fatalf("%s, %q: %v", test.network, name, err)
			}
			raw, _ := conn.SyscallConn()
			raw.Control(func(fd uintptr) {
				if got, err := unix.GetsockoptInt(int(fd), test.level, test.option); err != nil || got != want {
					t.Errorf("%s, %q: bound to %d, %v", test.network, name, got, err)
				}
			})
		}
		if after := conn.LocalAddr().String(); after != before {
			t.Errorf("the port changed from %s to %s", before, after)
		}
		if Bind(conn, "nothing0") == nil {
			t.Error("bound to an interface that does not exist")
		}
	}
}
