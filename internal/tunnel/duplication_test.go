package tunnel

import (
	"bytes"
	"net/netip"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/simnet"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// TestCiphertextDuplicate isolates replay handling from the virtual-time
// selector experiment. Replay one real direct ciphertext via a member relay.
func TestCiphertextDuplicate(t *testing.T) {
	var sim simnet.Network
	a := sim.Host("198.51.100.1", simnet.Open)
	var ids [3]*wire.Identity
	type arrival struct {
		data []byte
		from node.Source
	}
	seen := make(chan arrival, 4)
	m := startConfigured(t, func(i int, cfg *node.Config) {
		ids[i] = cfg.Identity
		if i == 1 {
			deliver := cfg.OnTunnel
			cfg.OnTunnel = func(p []byte, from node.Source) {
				deliver(p, from)
				if len(p) == 160 && p[0] == 4 {
					select {
					case seen <- arrival{bytes.Clone(p), from}:
					default:
						t.Error("unexpected extra DATA")
					}
				}
			}
		}
	}, sim.Host(serverAddr.Addr().String(), simnet.Open), serverAddr, a,
		sim.Host("198.51.100.2", simnet.Open), sim.Host("198.51.100.3", simnet.Open))
	for _, pair := range [][2]int{{0, 1}, {0, 2}, {2, 1}} {
		m[pair[0]].waitForPath(t, []string{"n0", "n1", "n2"}[pair[1]], node.PathDirect)
	}
	next := func() arrival {
		select {
		case got := <-seen:
			return got
		case <-time.After(5 * time.Second):
			t.Fatal("missing ciphertext")
			return arrival{}
		}
	}
	p := udp(m[0].ip, m[1].ip, string(bytes.Repeat([]byte("x"), 100)))
	m[0].fromOS <- p
	m[1].expect(t, p)
	first := next()
	if !first.from.Addr.IsValid() {
		t.Fatal("expected direct DATA")
	}
	ch, err := ids[0].Channel(ids[2].Public())
	if err != nil {
		t.Fatal(err)
	}
	frame := ch.SealTunnel(wire.TypeRelay, ids[1].Public(), first.data)
	if n, err := a.WriteToUDPAddrPort(frame, netip.MustParseAddrPort("198.51.100.3:1000")); err != nil || n != 244 {
		t.Fatalf("relay write %d: %v", n, err)
	}
	second := next()
	if second.from.Origin != ids[0].Public() || second.from.Addr.IsValid() || !bytes.Equal(first.data, second.data) {
		t.Fatal("expected the same ciphertext via the relay")
	}
	// A later, distinct packet must still pass the receive queue.
	after := udp(m[0].ip, m[1].ip, "after")
	m[0].fromOS <- after
	m[1].expect(t, after)
	m[1].expectNothing(t)
	t.Logf("payload=100 ciphertext=%d relay frame=%d, two arrivals, one original TUN delivery", len(first.data), len(frame))
}
