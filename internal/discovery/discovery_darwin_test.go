package discovery

import (
	"net"
	"net/netip"
	"strings"
	"testing"
)

func TestTaken(t *testing.T) {
	loopback := netip.MustParseAddr("127.0.0.1")
	for _, c := range []struct {
		network, address string
		want             bool
	}{
		{"tcp4", "127.0.0.1:0", true},
		{"tcp4", "0.0.0.0:0", true},
		{"tcp", "[::]:0", true},
		{"tcp6", "[::1]:0", false},
	} {
		l, err := net.Listen(c.network, c.address)
		if err != nil {
			t.Fatal(err)
		}
		addr := netip.AddrPortFrom(loopback, l.Addr().(*net.TCPAddr).AddrPort().Port())
		if got, err := taken(addr); got != c.want || err != nil {
			t.Errorf("%s %s: %v, %v", c.network, c.address, got, err)
		}
		l.Close()
		if got, err := taken(addr); got || err != nil {
			t.Errorf("%s %s after closing: %v, %v", c.network, c.address, got, err)
		}
	}
	// The interface does not have its address yet.
	if got, err := taken(netip.MustParseAddrPort("192.0.2.1:50000")); got || err != nil {
		t.Errorf("foreign address: %v, %v", got, err)
	}
}

func TestRegisterArgs(t *testing.T) {
	for service, want := range map[Service]string{
		Services[1]: "-lo -P PC _smb._tcp local 445 pc-vlan.local 10.77.0.5",
		deviceInfo:  "-lo -P PC _device-info._tcp local 9 pc-vlan.local 10.77.0.5 model=Windows",
	} {
		if got := strings.Join(registerArgs(record{"PC", netip.MustParseAddr("10.77.0.5"), true, service}), " "); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
