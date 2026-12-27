package simnet

import (
	"net/netip"
	"testing"
	"testing/synctest"
	"time"
)

func TestForwardLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var n Network
		target := netip.MustParseAddrPort("192.0.2.1:4660")
		peer := netip.MustParseAddrPort("192.0.2.2:1000")
		h := n.Host(target.Addr().String(), Symmetric)
		var source uint16
		n.SetDrop(func(from, to netip.AddrPort) bool { source = from.Port(); return true })
		check := func(active bool) {
			t.Helper()
			n.Inject(peer, target, nil)
			if (len(h.inbox) > 0) != active {
				t.Fatal("unexpected inbound forwarding")
			}
			if active {
				<-h.inbox
			}
			if _, err := h.WriteToUDPAddrPort(nil, peer); err != nil {
				t.Fatal(err)
			}
			if (source == target.Port()) != active {
				t.Fatal("unexpected reply port", source)
			}
		}
		check(false)
		h.Forward(target.Port(), time.Now().Add(time.Second))
		check(true)
		time.Sleep(time.Second)
		check(false)
		h.Forward(target.Port(), time.Now().Add(time.Second))
		check(true)
		h.Rebind()
		check(false)
	})
}
