package coord

import (
	"context"
	"encoding/json"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

// On Linux every address in 127.0.0.0/8 is local. Asked at 127.0.0.2 by 127.0.0.1, the
// system would answer from 127.0.0.1.
func TestAnswersFromTheAddressAskedOverUDP(t *testing.T) {
	for _, test := range []struct{ name, network, listen, client, ask string }{
		{"both families, IPv4", "udp", ":0", "127.0.0.1", "127.0.0.2"},
		{"both families, IPv6", "udp", ":0", "::1", "::1"},
		{"IPv4 only", "udp4", "0.0.0.0:0", "127.0.0.1", "127.0.0.2"},
		{"one address", "udp4", "127.0.0.2:0", "127.0.0.1", "127.0.0.2"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ask := netip.MustParseAddr(test.ask)
			client, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(netip.AddrPortFrom(netip.MustParseAddr(test.client), 0)))
			if err != nil {
				if ask.Is6() {
					t.Skip("no IPv6 here:", err)
				}
				t.Fatal(err)
			}
			defer client.Close()
			addr, err := net.ResolveUDPAddr(test.network, test.listen)
			if err != nil {
				t.Fatal(err)
			}
			conn, err := net.ListenUDP(test.network, addr)
			if err != nil {
				t.Fatal(err)
			}
			server := netip.AddrPortFrom(ask, conn.LocalAddr().(*net.UDPAddr).AddrPort().Port())

			s, a, _, _ := setup(t)
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			serve := func() { done <- s.Serve(ctx, conn) }
			expect := func(want wire.Type) {
				t.Helper()
				buf := make([]byte, wire.MaxPacket)
				client.SetReadDeadline(time.Now().Add(5 * time.Second))
				n, src, err := client.ReadFromUDPAddrPort(buf)
				if err != nil {
					t.Fatal(err)
				}
				if src = wire.Normalize(src); src != server {
					t.Errorf("asked %v, answered from %v", server, src)
				}
				typ, body, err := a.Open(buf[:n])
				if err != nil || typ != want {
					t.Fatalf("got type %v and error %v, want type %v", typ, err, want)
				}
				if typ == wire.TypeRegistered {
					var r wire.Registered
					if err := json.Unmarshal(body, &r); err != nil || r.Observed != client.LocalAddr().(*net.UDPAddr).AddrPort() {
						t.Errorf("observed %v and error %v", r.Observed, err)
					}
				}
			}
			for seq := range int64(2) { // the first one waits before the server starts
				if _, err := client.WriteToUDPAddrPort(register(t, a, seq+1), server); err != nil {
					t.Fatal(err)
				}
				if seq == 0 {
					go serve()
				}
				expect(wire.TypeRegistered)
			}
			cancel()
			expect(wire.TypeGoodbye) // sent later, not as an answer
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
	}
}

// The machine may lose an address while a member is still registered there.
func TestAnswersWithoutTheAddressAsked(t *testing.T) {
	client, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	socket, err := net.ListenUDP("udp", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	conn, ok := withArrival(socket).(arrivalConn)
	if !ok {
		t.Fatal("the system does not tell where packets arrive")
	}
	lost := netip.MustParseAddr("192.0.2.1")
	if n, err := conn.writeFrom([]byte("x"), client.LocalAddr().(*net.UDPAddr).AddrPort(), lost); n != 1 || err != nil {
		t.Fatalf("wrote %d bytes, error %v", n, err)
	}
	client.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, _, err := client.ReadFromUDPAddrPort(make([]byte, 9)); n != 1 || err != nil {
		t.Fatalf("read %d bytes, error %v", n, err)
	}
}
