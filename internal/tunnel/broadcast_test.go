package tunnel

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net/netip"
	"os"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/tun"
)

const offset = 16 // as used by WireGuard

// fakeTUN is a TUN device whose operating system side is a pair of channels.
type fakeTUN struct {
	fromOS, toOS chan []byte
	closed       chan struct{}
	events       chan tun.Event
}

func newFakeTUN() *fakeTUN {
	return &fakeTUN{
		fromOS: make(chan []byte, 1024), toOS: make(chan []byte, 1024),
		closed: make(chan struct{}), events: make(chan tun.Event),
	}
}

func (f *fakeTUN) Read(bufs [][]byte, sizes []int, offset int) (int, error) {
	select {
	case p := <-f.fromOS:
		sizes[0] = copy(bufs[0][offset:], p)
		return 1, nil
	case <-f.closed:
		return 0, os.ErrClosed
	}
}

func (f *fakeTUN) Write(bufs [][]byte, offset int) (int, error) {
	for _, b := range bufs {
		f.toOS <- bytes.Clone(b[offset:])
	}
	return len(bufs), nil
}

func (f *fakeTUN) Close() error {
	close(f.closed)
	close(f.events)
	return nil
}

func (f *fakeTUN) File() *os.File           { return nil }
func (f *fakeTUN) MTU() (int, error)        { return MTU, nil }
func (f *fakeTUN) Name() (string, error)    { return "fake", nil }
func (f *fakeTUN) Events() <-chan tun.Event { return f.events }
func (f *fakeTUN) BatchSize() int           { return 1 }

func addr(s string) netip.Addr { return netip.MustParseAddr(s) }

// udp builds a UDP packet with correct checksums.
func udp(src, dst netip.Addr, payload string) []byte {
	if len(payload)%2 == 1 {
		payload += " "
	}
	p := make([]byte, headerLen+8, headerLen+8+len(payload))
	p = append(p, payload...)
	p[0], p[8], p[9] = 0x45, 64, protocolUDP
	binary.BigEndian.PutUint16(p[2:], uint16(len(p)))
	s, d := src.As4(), dst.As4()
	copy(p[12:], s[:])
	copy(p[16:], d[:])
	binary.BigEndian.PutUint16(p[10:], ^sum(0, p[:headerLen]))
	u := p[headerLen:]
	binary.BigEndian.PutUint16(u, 5353)
	binary.BigEndian.PutUint16(u[2:], 5353)
	binary.BigEndian.PutUint16(u[4:], uint16(len(u)))
	binary.BigEndian.PutUint16(u[6:], ^udpSum(p))
	return p
}

func udpSum(p []byte) uint16 {
	u := p[headerLen:]
	return sum(0, p[12:20], []byte{0, protocolUDP}, u[4:6], u)
}

func checksumsValid(p []byte) bool {
	return sum(0, p[:headerLen]) == 0xffff && udpSum(p) == 0xffff
}

func withHeadroom(p []byte) []byte { return append(make([]byte, offset), p...) }

func testLAN(peers ...string) (*lan, *fakeTUN) {
	f := newFakeTUN()
	l := newLAN(f, func() (ips []netip.Addr) {
		for _, p := range peers {
			ips = append(ips, addr(p))
		}
		return ips
	})
	l.limitedOnly = false
	l.address.Store(newAddress(addr("10.77.0.2"), netip.MustParsePrefix("10.77.0.0/24")))
	return l, f
}

// read returns the packets that Read passes on for one packet from the system.
func read(t *testing.T, l *lan, f *fakeTUN, packet []byte, batch int) (all [][]byte) {
	t.Helper()
	f.fromOS <- packet
	for first := true; first || len(l.pending) > 0; first = false {
		bufs, sizes := make([][]byte, batch), make([]int, batch)
		for i := range bufs {
			bufs[i] = make([]byte, 2048)
		}
		n, err := l.Read(bufs, sizes, offset)
		if err != nil {
			t.Fatal(err)
		}
		for i := range n {
			if sizes[i] > 0 {
				all = append(all, bufs[i][offset:offset+sizes[i]])
			}
		}
	}
	return all
}

func TestReadFansOutBroadcasts(t *testing.T) {
	self := addr("10.77.0.2")
	for _, batch := range []int{1, 2, 128} {
		for _, dst := range []string{"10.77.0.255", "255.255.255.255", "224.0.0.251", "239.255.255.250"} {
			l, f := testLAN("10.77.0.3", "10.77.0.4", "10.77.0.5")
			packet := udp(self, addr(dst), "hello")
			got := read(t, l, f, packet, batch)
			if len(got) != 3 {
				t.Fatalf("%s, batch %d: got %d copies", dst, batch, len(got))
			}
			for i, p := range got {
				if !validIPv4(p) || sum(0, p[:headerLen]) != 0xffff || destination(p) != addr(fmt.Sprint("10.77.0.", i+3)) ||
					source(p) != self || !bytes.Equal(p[headerLen:], packet) {
					t.Fatalf("%s: bad copy %x", dst, p)
				}
			}
		}
	}
}

func TestReadKeepsOrDropsOtherPackets(t *testing.T) {
	self, peer := addr("10.77.0.2"), addr("10.77.0.3")
	l, f := testLAN("10.77.0.3")
	unicast := udp(self, peer, "x")
	if got := read(t, l, f, unicast, 1); len(got) != 1 || !bytes.Equal(got[0], unicast) {
		t.Fatalf("unicast: got %x", got)
	}
	toSelf := udp(self, self, "x")
	if got := read(t, l, f, toSelf, 1); len(got) != 0 {
		t.Fatalf("packet to self went to a peer: %x", got)
	}
	if got := <-f.toOS; !bytes.Equal(got, toSelf) {
		t.Fatalf("loopback: got %x", got)
	}
	ping := udp(self, addr("10.77.0.255"), "x")
	ping[9] = 1 // ICMP
	for name, p := range map[string][]byte{
		"broadcast ping": ping,
		"foreign source": udp(addr("192.168.1.5"), addr("255.255.255.255"), "x"),
		"IPv6":           append([]byte{0x60}, make([]byte, 60)...),
		"truncated":      unicast[:10],
	} {
		if got := read(t, l, f, p, 1); len(got) != 0 {
			t.Errorf("%s: got %x", name, got)
		}
	}
}

func TestWriteUnwrapsAndFilters(t *testing.T) {
	self, peer, other := addr("10.77.0.2"), addr("10.77.0.3"), addr("10.77.0.4")
	broadcast := addr("10.77.0.255")
	unicast, wrapped := udp(peer, self, "x"), udp(peer, broadcast, "x")
	tcp := udp(peer, broadcast, "x")
	tcp[9] = 6
	tests := []struct {
		name string
		in   []byte
		want []byte
	}{
		{"unicast", unicast, unicast},
		{"broadcast", wrap(wrapped, peer, self), wrapped},
		{"unwrapped broadcast", wrapped, nil},
		{"for another node", udp(peer, other, "x"), nil},
		{"wrapped, spoofed source", wrap(udp(other, broadcast, "x"), peer, self), nil},
		{"wrapped unicast", wrap(unicast, peer, self), nil},
		{"wrapped, not UDP", wrap(tcp, peer, self), nil},
		{"wrapped twice", wrap(wrap(wrapped, peer, self), peer, self), nil},
		{"wrapped, truncated", wrap(wrapped[:15], peer, self), nil},
	}
	for _, test := range tests {
		l, f := testLAN()
		if n, err := l.Write([][]byte{withHeadroom(test.in)}, offset); n != 1 || err != nil {
			t.Fatalf("%s: %d %v", test.name, n, err)
		}
		select {
		case got := <-f.toOS:
			if !bytes.Equal(got, test.want) {
				t.Errorf("%s: got %x", test.name, got)
			}
		default:
			if test.want != nil {
				t.Errorf("%s: dropped", test.name)
			}
		}
	}
}

func TestRewritesSubnetBroadcast(t *testing.T) {
	self, peer := addr("10.77.0.2"), addr("10.77.0.3")
	l, f := testLAN()
	l.limitedOnly = true
	for _, payload := range []string{"hello!", "", "another payload"} {
		in := udp(peer, addr("10.77.0.255"), payload)
		if !checksumsValid(in) {
			t.Fatal("the test builds bad packets")
		}
		if _, err := l.Write([][]byte{withHeadroom(wrap(in, peer, self))}, offset); err != nil {
			t.Fatal(err)
		}
		if got := <-f.toOS; destination(got) != limitedBroadcast || !checksumsValid(got) {
			t.Fatalf("got %x", got)
		}
	}
}

func TestBroadcastRateLimit(t *testing.T) {
	l, _ := testLAN()
	now := time.Now()
	allowed := 0
	for range 10 * broadcastBurst {
		if l.allow(now) {
			allowed++
		}
	}
	if allowed != broadcastBurst {
		t.Fatalf("a burst of %d passed", allowed)
	}
	if !l.allow(now.Add(time.Second)) {
		t.Fatal("still blocked after a second")
	}
}
