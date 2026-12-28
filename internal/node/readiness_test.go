package node

import (
	"bytes"
	"encoding/json"
	"net/netip"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

func TestReadiness(t *testing.T) {
	newID := func() *wire.Identity {
		id, err := wire.NewIdentity()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	id := newID()
	server, peerKey, other := newID().Public(), newID().Public(), newID().Public()
	var disk State
	writes := 0
	n, err := New(Config{Identity: id, ServerKey: server, Save: func(s State) bool {
		writes++
		if writes > 1 {
			return false
		}
		disk = s
		return true
	}})
	if err != nil {
		t.Fatal(err)
	}
	if r := n.Readiness(nil, ""); r.Memory.State != "unconfirmed" || r.Snapshot.State != "missing" {
		t.Fatal(r)
	}
	n.confirmed = time.Now().UTC().Add(-2 * time.Hour)
	n.self = wire.Registered{Time: 1, Name: "client", IP: netip.MustParseAddr("10.77.0.2"), Network: netip.MustParsePrefix("10.77.0.0/24"), Members: wire.Members{}.With(id.Public()).With(peerKey).With(other)}
	n.peers[peerKey] = &peer{info: wire.Peer{Key: peerKey, Name: "work", IP: netip.MustParseAddr("10.77.0.3")}}
	n.peers[other] = &peer{info: wire.Peer{Key: other, Name: "archive", IP: netip.MustParseAddr("10.77.0.4")}}
	if !n.save() {
		t.Fatal("initial save")
	}
	n.confirmed = time.Now().UTC()
	n.self.Mailbox = "https://example.invalid/abcdefghijklmnopqrstuvwxyz"
	n.peers[peerKey].directAddr = netip.MustParseAddrPort("192.0.2.1:4242")
	if n.save() {
		t.Fatal("failed save reported success")
	}
	r := n.Readiness(&disk, "")
	if r.Memory.State != "confirmed" || r.Snapshot.State != "compatible" || !r.Memory.Confirmed.Equal(n.confirmed) || !r.Snapshot.Confirmed.Equal(disk.Time) ||
		r.Memory.Mailbox != "configured" || r.Snapshot.Mailbox != "missing" || r.Snapshot.Peers[1].Endpoint || !r.Memory.Peers[1].Endpoint ||
		r.Memory.Peers[1].Alias != "device-2" || writes != 2 {
		t.Fatal(r)
	}
	if got := n.Readiness(&disk, "work"); got.Memory.Selected != "remembered" || got.Snapshot.Selected != "no_endpoint" {
		t.Fatal(got)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"example.invalid", "abcdefghijklmnopqrstuvwxyz", "192.0.2.", "archive", "work", peerKey.String(), id.Public().String()} {
		if bytes.Contains(data, []byte(secret)) {
			t.Fatal("leaked private data")
		}
	}
	n.restored = true
	if r := n.Readiness(&disk, ""); r.Memory.State != "restored" || r.Snapshot.State != "unverified_roster" {
		t.Fatal(r)
	}
	n.restored = false
	now := disk.Time.Add(time.Hour)
	current, _ := n.state()
	for _, tc := range []struct {
		name, want string
		change     func(*State)
	}{
		{"good", "compatible", func(*State) {}},
		{"server", "key_mismatch", func(s *State) { s.Server = other }},
		{"node", "key_mismatch", func(s *State) { s.Node = other }},
		{"network", "network_mismatch", func(s *State) { s.Self.Network = netip.MustParsePrefix("10.77.0.0/25") }},
		{"bad network", "invalid", func(s *State) { s.Self.Network = netip.MustParsePrefix("0.0.0.0/0") }},
		{"address", "invalid", func(s *State) { s.Peers[0].IP = s.Self.IP }},
		{"duplicate", "invalid", func(s *State) { s.Peers[1].Key = s.Peers[0].Key }},
		{"duplicate name", "invalid", func(s *State) { s.Peers[1].Name = s.Peers[0].Name }},
		{"missing member", "revoked", func(s *State) { s.Self.Members = s.Self.Members[:16] }},
		{"removed self", "revoked", func(s *State) { s.Self.Members = s.Self.Members[8:] }},
		{"duplicate member", "invalid", func(s *State) { s.Self.Members = s.Self.Members.With(other) }},
		{"legacy", "legacy", func(s *State) { s.Self.Members = nil }},
		{"bad mailbox", "invalid", func(s *State) { s.Self.Mailbox = "invalid" }},
		{"bad endpoint", "invalid", func(s *State) { s.Peers[0].Endpoints = []netip.AddrPort{{}} }},
		{"boundary", "boundary", func(s *State) { s.Time = now.Add(-keepFor) }},
		{"expired", "expired", func(s *State) { s.Time = now.Add(-keepFor - time.Nanosecond) }},
		{"clock", "clock_skew", func(s *State) { s.Time = now.Add(time.Nanosecond) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := disk
			s.Peers = append([]wire.Peer(nil), disk.Peers...)
			tc.change(&s)
			got := inspect(&s, server, id, current, now, "")
			if got.State != tc.want {
				t.Fatal(got)
			}
			if tc.name == "good" && (got.Age != 3600 || got.Remaining != 601200) {
				t.Fatal(got)
			}
			if (tc.name == "expired" || tc.name == "boundary" || tc.name == "clock") && got.Remaining != 0 {
				t.Fatal(got)
			}
		})
	}
	// The coordinator allows Work and work in one roster.
	n.peers[other].info.Name = "Work"
	mixed, _ := n.state()
	if got := n.Readiness(&mixed, ""); got.Snapshot.State != "compatible" || len(got.Snapshot.Peers) != 2 || got.Snapshot.Peers[0].Endpoint || !got.Snapshot.Peers[1].Endpoint {
		t.Fatal("rejected case-distinct names or lost endpoint association")
	}
	for name, want := range map[string]string{"work": "remembered", "Work": "no_endpoint", "WORK": "not_listed"} {
		got := n.Readiness(&mixed, name)
		if got.Memory.Selected != want || got.Snapshot.Selected != want || len(got.Memory.Peers)+len(got.Snapshot.Peers) != 0 {
			t.Fatal(got)
		}
	}
	n.peers[other].info.Name = "archive"
	n.self.Members = n.self.Members[:16]
	if r := n.Readiness(&disk, ""); r.Snapshot.State != "revoked" {
		t.Fatal(r)
	}
}
