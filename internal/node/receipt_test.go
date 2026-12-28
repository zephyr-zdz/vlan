package node

import (
	"bytes"
	"crypto/sha256"
	"net/netip"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

type shortRegistration struct{ *grantSocket }

func (s shortRegistration) WriteToUDPAddrPort(b []byte, to netip.AddrPort) (int, error) {
	s.grantSocket.WriteToUDPAddrPort(b, to)
	return len(b) - 1, nil
}

func TestMembershipReceiptFlight(t *testing.T) {
	for _, test := range []string{
		"valid", "legacy", "empty", "partial", "unaligned", "duplicate", "no self", "wrong count",
		"old request", "wrong issuer", "wrong port", "wrong family", "malformed", "ambiguous", "oversize", "old flight",
		"moved", "mapped", "goodbye", "late", "cancelled", "short write", "bad IP",
	} {
		t.Run(test, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := grants(t, 1)
				if test == "short write" {
					f.conn = shortRegistration{f.socket}
				}
				f.register(time.Now())
				request := f.socket.packet
				tag := wire.RequestTag(request)
				f.r.Name = "client"
				f.r.Time = f.lastTime
				reply := wire.RegisteredCheck{Registered: f.r, Check: append(tag[:], 2)}
				src := f.addr
				issuer := f.channel
				switch test {
				case "legacy":
					reply.Check = nil
				case "empty":
					reply.Members = nil
				case "partial":
					reply.Members = reply.Members[:8]
				case "unaligned":
					reply.Members = reply.Members[:9]
				case "duplicate":
					copy(reply.Members[8:], reply.Members[:8])
				case "no self":
					reply.Members = reply.Members[8:]
					reply.Check[11] = 1
				case "wrong count":
					reply.Check[11]++
				case "old request":
					reply.Check[0] ^= 1
				case "wrong issuer":
					var err error
					issuer, err = grantID(t).Channel(f.cfg.Identity.Public())
					if err != nil {
						t.Fatal(err)
					}
				case "wrong port":
					src = netip.AddrPortFrom(src.Addr(), src.Port()+1)
				case "wrong family":
					reply.Observed = netip.MustParseAddrPort("[2001:db8::2]:2000")
				case "oversize":
					reply.Name = strings.Repeat("a", 1232)
				case "old flight":
					f.register(time.Now())
				case "moved":
					f.Moved()
				case "mapped":
					f.SetMapped(reply.Observed)
				case "goodbye":
					bye, err := issuer.SealJSON(wire.TypeGoodbye, wire.Goodbye{Time: f.lastTime})
					if err != nil {
						t.Fatal(err)
					}
					f.handle(src, bye)
				case "late":
					time.Sleep(3 * time.Second)
				case "cancelled":
					done := make(chan struct{})
					close(done)
					f.runDone = done
				case "bad IP":
					reply.IP = reply.Network.Addr()
				}
				p, err := issuer.SealJSON(wire.TypeRegistered, reply)
				if err != nil {
					t.Fatal(err)
				}
				if test == "malformed" {
					p[len(p)-1] ^= 1
				}
				if test == "ambiguous" {
					_, b, err := f.server.Open(p)
					if err != nil {
						t.Fatal(err)
					}
					p = issuer.Seal(wire.TypeRegistered, append([]byte(`{"members":null,`), b[1:]...))
				}
				f.socket.packet = nil
				f.handle(src, p)
				if test == "valid" {
					typ, b, err := f.channel.Open(f.socket.packet)
					d := sha256.Sum256(p)
					if err != nil || typ != wire.TypeMembershipReceipt || len(b) != 73 || !bytes.Equal(d[:], b[:32]) || f.socket.to != src || f.gateway.query.Binding != d {
						t.Fatal("missing exact receipt or independent gateway binding")
					}
					f.socket.packet = nil
					f.handle(src, p)
				}
				if f.socket.packet != nil {
					t.Fatal("reported an invalid or replayed roster")
				}
			})
		})
	}
}

func TestMembershipReceiptFamilies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := grants(t, 0)
		v6 := netip.MustParseAddrPort("[2001:db8::1]:1000")
		f.serverAddrs = append(f.serverAddrs, v6)
		f.register(time.Now())
		for _, r := range []registration{f.unanswered[1], f.unanswered[0]} {
			f.r.Name = "client"
			f.r.Time = r.time
			f.r.Observed = r.to
			p, err := f.channel.SealJSON(wire.TypeRegistered, wire.RegisteredCheck{Registered: f.r, Check: append(r.tag[:], 1)})
			if err != nil {
				t.Fatal(err)
			}
			f.socket.packet = nil
			f.handle(r.to, p)
			if r.to == v6 {
				if typ, _, err := f.channel.Open(f.socket.packet); err != nil || typ != wire.TypeMembershipReceipt || f.socket.to != v6 {
					t.Fatal("missing IPv6 receipt")
				}
			} else if f.socket.packet != nil {
				t.Fatal("older IPv4 list reported after IPv6")
			}
		}
	})
}
