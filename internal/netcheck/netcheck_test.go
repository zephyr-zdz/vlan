package netcheck

import (
	"encoding/binary"
	"net"
	"net/netip"
	"testing"
)

// serveSTUN runs a server that claims to see an address.
func serveSTUN(t *testing.T, seen string) netip.AddrPort {
	conn := listen(t)
	public := netip.MustParseAddrPort(seen)
	go func() {
		buf := make([]byte, 100)
		for {
			size, src, err := conn.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			answer := append([]byte{1, 1, 0, 12}, buf[4:size]...)
			answer = append(answer, 0, 1, 0, 8, 0, 1)
			answer = binary.BigEndian.AppendUint16(answer, public.Port())
			ip := public.Addr().As4()
			conn.WriteToUDPAddrPort(append(answer, ip[:]...), src)
		}
	}()
	return local(conn)
}

func listen(t *testing.T) *net.UDPConn {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func local(conn *net.UDPConn) netip.AddrPort { return conn.LocalAddr().(*net.UDPAddr).AddrPort() }

func TestNAT(t *testing.T) {
	first, same, other := serveSTUN(t, "203.0.113.1:5"), serveSTUN(t, "203.0.113.1:5"), serveSTUN(t, "203.0.113.1:6")
	silent := local(listen(t))
	for name, test := range map[string]struct {
		servers []netip.AddrPort
		want    NAT
	}{
		"easy":       {[]netip.AddrPort{first, same}, NATEasy},
		"hard":       {[]netip.AddrPort{first, other}, NATHard},
		"one answer": {[]netip.AddrPort{silent, first}, NATUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if ip, nat := checkIPv4(t.Context(), test.servers, ""); ip.String() != "203.0.113.1" || nat != test.want {
				t.Errorf("got %v, %q", ip, nat)
			}
		})
	}
	if ip, nat := checkIPv4(t.Context(), nil, ""); ip.IsValid() || nat != NATUnknown {
		t.Errorf("without servers: %v, %q", ip, nat)
	}
}
