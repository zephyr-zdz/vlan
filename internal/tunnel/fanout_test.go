package tunnel

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net/netip"
	"strings"
	"testing"
)

type fanoutCase struct {
	name, dst, payload string
	port               uint16
}

func fanoutCases() []fanoutCase {
	const search = "M-SEARCH * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\n" +
		"MAN: \"ssdp:discover\"\r\nMX: 1\r\nST: ssdp:all\r\n\r\n"
	const lobby = "unknown-game-lobby"
	game := lobby + strings.Repeat(".", len(search)-len(lobby))
	return []fanoutCase{
		{"SSDP", "239.255.255.250", search, 1900},
		{"GameLimited", "255.255.255.255", game, 49193},
		{"GameDirected", "10.77.0.255", game, 49193},
	}
}

func (c fanoutCase) packet(src netip.Addr) []byte {
	p := udp(src, addr(c.dst), c.payload)
	u := p[headerLen:]
	binary.BigEndian.PutUint16(u, 50001)
	binary.BigEndian.PutUint16(u[2:], c.port)
	binary.BigEndian.PutUint16(u[6:], 0)
	binary.BigEndian.PutUint16(u[6:], ^udpSum(p))
	return p
}

// Supply a stable snapshot at the Node.Reachable boundary. The sender is extra.
func fanoutSender(n int) (*lan, *fakeTUN, []netip.Addr) {
	peers := make([]netip.Addr, n)
	for i := range peers {
		peers[i] = netip.AddrFrom4([4]byte{10, 77, 0, byte(i + 3)})
	}
	f := newFakeTUN()
	l := newLAN(f, func() []netip.Addr { return peers })
	l.address.Store(newAddress(addr("10.77.0.2"), network))
	return l, f, peers
}

func TestUDPFanout(t *testing.T) {
	for _, c := range fanoutCases() {
		for _, n := range []int{5, 20, 70} {
			t.Run(fmt.Sprintf("%s/peers=%d", c.name, n), func(t *testing.T) {
				checkFanout(t, c, n)
			})
		}
	}
}

func checkFanout(t *testing.T, c fanoutCase, n int) {
	sender, device, peers := fanoutSender(n)
	self := sender.address.Load().ip
	p := c.packet(self)
	if !checksumsValid(p) || binary.BigEndian.Uint16(p[headerLen+2:]) != c.port ||
		string(p[headerLen+8:]) != c.payload {
		t.Fatal("invalid fixture")
	}
	receivers := make(map[netip.Addr]*lan)
	for _, ip := range peers {
		r := newLAN(newFakeTUN(), nil)
		r.address.Store(newAddress(ip, network))
		receivers[ip] = r
	}
	// Neither the sender nor an unreachable member should accept any copy.
	other, unused := testLAN()
	other.address.Store(newAddress(addr("10.77.0.200"), network))
	foreign, outside := testLAN()
	foreign.address.Store(newAddress(addr("10.78.0.3"), netip.MustParsePrefix("10.78.0.0/24")))
	for range 2 { // identical lobby announcements still reach every peer
		out := read(t, sender, device, p, 1)
		if len(out) != n {
			t.Fatalf("got %d copies, want %d", len(out), n)
		}
		for _, packet := range out {
			if !validIPv4(packet) || sum(0, packet[:headerLen]) != 0xffff ||
				source(packet) != self || packet[9] != protocolIP || !bytes.Equal(packet[headerLen:], p) {
				t.Fatal("corrupt wrapper or inner packet")
			}
			dst := destination(packet)
			r := receivers[dst]
			if r == nil || !network.Contains(dst) || dst == self {
				t.Fatalf("unexpected target %v", dst)
			}
			for _, target := range []*lan{sender, other, foreign, r} {
				if _, err := target.Write([][]byte{withHeadroom(packet)}, offset); err != nil {
					t.Fatal(err)
				}
			}
		}
		if len(device.toOS) != 0 || len(unused.toOS) != 0 || len(outside.toOS) != 0 {
			t.Fatal("echo or delivery outside the target set")
		}
		for ip, r := range receivers {
			q := r.Device.(*fakeTUN).toOS
			if len(q) != 1 {
				t.Fatalf("%v got %d deliveries", ip, len(q))
			}
			got := <-q
			want := p
			if r.limitedOnly && destination(p) == r.address.Load().broadcast {
				want = bytes.Clone(p)
				setDestination(want, limitedBroadcast)
			}
			if !bytes.Equal(got, want) || !checksumsValid(got) {
				t.Fatalf("bad delivery to %v", ip)
			}
		}
	}
}

func TestUDPFanoutScope(t *testing.T) {
	l, f, _ := fanoutSender(5)
	c := fanoutCases()[2]
	if got := read(t, l, f, c.packet(addr("192.0.2.1")), 1); len(got) != 0 {
		t.Fatal("foreign source fanned out")
	}
	// A different subnet's .255 is ordinary traffic, never replicated here.
	p := udp(l.address.Load().ip, addr("10.78.0.255"), "test")
	if got := read(t, l, f, p, 1); len(got) != 1 || !bytes.Equal(got[0], p) {
		t.Fatal("foreign subnet broadcast replicated")
	}
	peer, receiver := testLAN()
	peer.address.Store(newAddress(addr("10.77.0.3"), network))
	bad := wrap(p, source(p), peer.address.Load().ip)
	if _, err := peer.Write([][]byte{withHeadroom(bad)}, offset); err != nil || len(receiver.toOS) != 0 {
		t.Fatalf("foreign directed broadcast reached local subnet or write failed: %v", err)
	}
	empty, device, _ := fanoutSender(0)
	if got := read(t, empty, device, c.packet(empty.address.Load().ip), 1); len(got) != 0 {
		t.Fatal("copies without peers")
	}
	blocked, dev, _ := fanoutSender(5)
	blocked.tokens = 0 // No refill on the first admission check.
	if got := read(t, blocked, dev, c.packet(blocked.address.Load().ip), 1); len(got) != 0 {
		t.Fatal("copies without tokens")
	}
}

func BenchmarkUDPFanout(b *testing.B) {
	for _, c := range fanoutCases() {
		for _, n := range []int{5, 20, 70} {
			b.Run(fmt.Sprintf("%s/peers=%d", c.name, n), func(b *testing.B) {
				l, f, _ := fanoutSender(n)
				p := c.packet(l.address.Load().ip)
				bufs := [][]byte{make([]byte, offset+MTU)}
				sizes := make([]int, 1)
				var copies, encoded int64
				b.ReportAllocs()
				for b.Loop() {
					// Measure admitted packets, never a fast rate-limit drop.
					l.tokens = broadcastBurst
					f.fromOS <- p
					for {
						count, err := l.Read(bufs, sizes, offset)
						if err != nil || count != 1 || sizes[0] != headerLen+len(p) {
							b.Fatalf("read %d, size %d: %v", count, sizes[0], err)
						}
						copies++
						encoded += int64(sizes[0])
						if len(l.pending) == 0 {
							break
						}
					}
				}
				if copies != int64(b.N)*int64(n) {
					b.Fatalf("got %d copies over %d packets", copies, b.N)
				}
				b.ReportMetric(float64(copies)/float64(b.N), "copies/op")
				b.ReportMetric(float64(encoded)/float64(b.N), "wrapped-B/op")
			})
		}
	}
}
