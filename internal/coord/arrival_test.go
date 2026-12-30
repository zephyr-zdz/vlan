package coord

import (
	"net/netip"
	"testing"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

// arrivals is a recorder on a machine with several addresses.
type arrivals struct {
	recorder
	at   netip.Addr
	from []netip.Addr // of each packet sent; invalid if left to the system
}

func (a *arrivals) arrivedAt() netip.Addr { return a.at }

func (a *arrivals) WriteToUDPAddrPort(packet []byte, to netip.AddrPort) (int, error) {
	a.from = append(a.from, netip.Addr{})
	return a.recorder.WriteToUDPAddrPort(packet, to)
}

func (a *arrivals) writeFrom(packet []byte, to netip.AddrPort, from netip.Addr) (int, error) {
	a.from = append(a.from, from)
	return a.recorder.WriteToUDPAddrPort(packet, to)
}

func TestAnswersFromTheAddressAsked(t *testing.T) {
	s, a, b, keyB := setup(t)
	first, second := netip.MustParseAddr("203.0.113.1"), netip.MustParseAddr("203.0.113.2")
	other, v6 := netip.MustParseAddr("2001:db8::1"), netip.MustParseAddrPort("[2001:db8::9]:9")
	var conn arrivals
	// receive checks the source of everything sent because of a packet, by its receiver.
	receive := func(what string, at netip.Addr, src netip.AddrPort, packet []byte, want map[netip.AddrPort]netip.Addr) {
		t.Helper()
		conn.at, conn.sent, conn.from = at, nil, nil
		s.handle(&conn, src, packet)
		seen := map[netip.AddrPort]bool{}
		for i, p := range conn.sent {
			seen[p.to] = true
			if from, ok := want[p.to]; !ok || conn.from[i] != from {
				t.Errorf("%s: sent to %v from %v, want %v", what, p.to, conn.from[i], from)
			}
		}
		if len(seen) != len(want) {
			t.Errorf("%s: sent to %v, want %v", what, seen, want)
		}
	}
	message := append([]byte{4}, make([]byte, 40)...)
	type from = map[netip.AddrPort]netip.Addr

	old := register(t, a, 1)
	receive("registration", first, addrA, old, from{addrA: first})
	receive("introduction", second, addrB, register(t, b, 1), from{addrA: first, addrB: second})
	receive("relayed", first, addrA, a.SealTunnel(wire.TypeRelay, keyB, message), from{addrB: second})
	receive("replay", second, addrA, old, from{})
	receive("registration elsewhere", second, addrA, register(t, a, 2), from{addrA: second})
	receive("both families", other, v6, register(t, b, 2), from{addrA: second, v6: other})
	// B still gets relayed packets over the family that it used before or uses now, but
	// never from an address of the other family.
	conn.sent, conn.from = nil, nil
	s.handle(&conn, addrA, a.SealTunnel(wire.TypeRelay, keyB, message))
	if len(conn.sent) != 1 || conn.from[0].Is4() != conn.sent[0].to.Addr().Is4() {
		t.Errorf("relayed to %v from %v", conn.sent, conn.from)
	}
	receive("unknown address", netip.Addr{}, addrA, register(t, a, 3), from{addrA: {}})
}
