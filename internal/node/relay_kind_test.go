package node

import (
	"testing"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

func TestRelayNamedServer(t *testing.T) {
	server, member := wire.Key{1}, wire.Key{2}
	n := Node{cfg: Config{ServerKey: server}, peers: map[wire.Key]*peer{
		member: {info: wire.Peer{Name: "server"}},
	}}
	p := peer{relays: map[wire.Key]*path{server: {}, member: {}}}
	h := History{Peers: []PeerHistory{{Name: "server"}, {Name: "client"}}}
	for _, hop := range []struct {
		key  wire.Key
		kind string
	}{{server, "server"}, {member, "peer"}} {
		p.active = route{via: hop.key}
		s := n.peerStatus(&p)
		if s.Via != "server" || s.RelayKind != hop.kind {
			t.Fatalf("unexpected relay: %+v", s)
		}
		h.Peers[1].Changes = append(h.Peers[1].Changes, Change{Path: s.Path, Via: s.Via, RelayKind: s.RelayKind})
	}
	changes := h.Redacted().Peers[1].Changes
	if changes[0].Via != "server" || changes[1].Via != "device-1" {
		t.Fatalf("redacted hops: %+v", changes)
	}
}
