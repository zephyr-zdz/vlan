package userspace

import (
	"net/netip"
	"testing"
)

func TestIngress(t *testing.T) {
	network := netip.MustParsePrefix("10.77.0.0/24")
	for _, s := range []string{"0.0.0.0:631", "10.77.0.0:631", "10.77.0.255:631", "10.77.0.2:0", "127.0.0.1:631", "[::]:631"} {
		if d, ln, err := Ingress(1280, netip.MustParseAddrPort(s), network); err == nil {
			ln.Close()
			d.Close()
			t.Fatalf("accepted %s", s)
		}
	}
	local := netip.MustParseAddrPort("10.77.0.2:631")
	d, ln, err := Ingress(1280, local, network)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	defer ln.Close()
	if _, ok := d.(*Stack); ok || ln.Addr().String() != local.String() || d.File() != nil {
		t.Fatal("expected only the virtual listener")
	}
}
