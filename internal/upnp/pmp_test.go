package upnp

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func pmpLAN() pmpNetwork {
	return pmpNetwork{
		generation: 1, device: "eth0", local: netip.MustParsePrefix("192.168.1.2/24"),
		routes: fmt.Sprintf("eth0 00000000 %08X 0003 0 0 100 00000000\n",
			binary.NativeEndian.Uint32([]byte{192, 168, 1, 1})),
	}
}

func TestPMPGateway(t *testing.T) {
	n := pmpLAN()
	if p, ok := n.path(); !ok || p.gateway.String() != "192.168.1.1" {
		t.Fatal(p)
	}
	for _, routes := range []string{"", n.routes + n.routes, n.routes + "eth1 00000000",
		strings.Replace(n.routes, "eth0", "eth1", 1),
		strings.Replace(n.routes, "0003", "0001", 1),
		strings.TrimSuffix(n.routes, "00000000\n") + "00FFFFFF",
	} {
		bad := n
		bad.routes = routes
		if _, ok := bad.path(); ok {
			t.Errorf("accepted routes %q", routes)
		}
	}
	for _, prefix := range []string{"192.168.1.1/24", "192.168.1.255/24", "192.168.1.0/24",
		"192.168.2.1/24", "fd00::1/64", "8.8.8.8/1"} {
		n.local = netip.MustParsePrefix(prefix)
		if _, ok := n.path(); ok {
			t.Errorf("accepted local %s", prefix)
		}
	}
}

type pmpFixture struct {
	address, mapping []byte
	queries          int
	suggestions      []uint16
	onMap            func() error
}

func newPMP() *pmpFixture {
	return &pmpFixture{
		address: []byte{0, 128, 0, 0, 0, 0, 0, 50, 8, 8, 8, 8},
		mapping: []byte{0, 129, 0, 0, 0, 0, 0, 50, 0x12, 0x34, 0xab, 0xcd, 0, 0, 0, 8},
	}
}

func (f *pmpFixture) owner(t *testing.T) *pmpLease {
	return &pmpLease{port: 0x1234, exchange: func(ctx context.Context, local netip.Addr, to netip.AddrPort, b []byte) ([]byte, error) {
		if ctx.Err() != nil || local.String() != "192.168.1.2" || to.String() != "192.168.1.1:5351" {
			t.Fatalf("unexpected exchange %v %v %v", ctx.Err(), local, to)
		}
		if bytes.Equal(b, []byte{0, 0}) {
			f.queries++
			return f.address, nil
		}
		if len(b) != 12 || !bytes.Equal(b[:6], []byte{0, 1, 0, 0, 0x12, 0x34}) ||
			!bytes.Equal(b[8:], []byte{0, 0, 14, 16}) {
			t.Fatalf("unexpected request %x", b)
		}
		f.suggestions = append(f.suggestions, binary.BigEndian.Uint16(b[6:]))
		if f.onMap != nil {
			if err := f.onMap(); err != nil {
				return nil, err
			}
		}
		return f.mapping, nil
	}}
}

func TestPMPRenew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, n := newPMP(), pmpLAN()
		l := f.owner(t)
		check := func(want uint16) {
			t.Helper()
			now := time.Now()
			g, err := l.refresh(t.Context(), n)
			if err != nil || g.endpoint.String() != "8.8.8.8:43981" || g.expires.Sub(now) != 8*time.Second ||
				g.renewAt.Sub(now) != 4*time.Second || f.suggestions[len(f.suggestions)-1] != want {
				t.Fatalf("grant %+v, suggestions %v, err %v", g, f.suggestions, err)
			}
			time.Sleep(3 * time.Second)
			if again, err := l.refresh(t.Context(), n); err != nil || again != g {
				t.Fatal(again, err)
			}
			time.Sleep(time.Second)
		}
		check(0)
		f.address[7], f.mapping[7] = 54, 54
		check(0xabcd)
		f.address[7], f.mapping[7] = 1, 1 // gateway restarted before renewal
		check(0)
		if f.queries != 3 || len(f.suggestions) != 3 {
			t.Fatal(f)
		}
		f.address[7], f.mapping[7] = 5, 5
		if _, err := l.refresh(t.Context(), n); err != nil {
			t.Fatal(err)
		}
		n.generation++ // move before the next renewal, with the same LAN addresses
		f.address[11] = 9
		g, err := l.refresh(t.Context(), n)
		if err != nil || g.endpoint.String() != "8.8.8.9:43981" || f.queries != 5 || len(f.suggestions) != 5 || f.suggestions[4] != 0 {
			t.Fatal(g, err, f)
		}
		time.Sleep(8 * time.Second)
		f.address[11] = 8
		check(0)
		if len(f.suggestions) != 6 || !pmpRestarted(20, 21, 15*time.Second) {
			t.Fatal(f)
		}
	})
}

func TestPMPLostRenewal(t *testing.T) {
	for _, op := range []byte{0, 1} {
		t.Run(fmt.Sprint(op), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f, n := newPMP(), pmpLAN()
				l := f.owner(t)
				first, err := l.refresh(t.Context(), n)
				if err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Until(first.renewAt))
				exchange := l.exchange
				l.exchange = func(ctx context.Context, local netip.Addr, to netip.AddrPort, b []byte) ([]byte, error) {
					if b[1] == op {
						return nil, context.DeadlineExceeded
					}
					return exchange(ctx, local, to, b)
				}
				f.address[7], f.mapping[7] = 54, 54
				g, err := l.refresh(t.Context(), n)
				if !errors.Is(err, context.DeadlineExceeded) || g.endpoint != first.endpoint || g.expires != first.expires ||
					!g.renewAt.After(time.Now()) || !g.renewAt.Before(g.expires) {
					t.Fatalf("lost renewal: %+v, %v", g, err)
				}
				time.Sleep(time.Until(g.renewAt))
				f.address[7], f.mapping[7] = 56, 56
				l.exchange = exchange
				g, err = l.refresh(t.Context(), n)
				if err != nil || !g.expires.After(first.expires) || len(f.suggestions) != 2 || f.suggestions[1] != 0xabcd {
					t.Fatal(g, err, f.suggestions)
				}
			})
		})
	}
}

func TestPMPReadOnlyFailure(t *testing.T) {
	for _, mode := range []string{"cancel", "malformed", "private"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f, n := newPMP(), pmpLAN()
				l := f.owner(t)
				first, err := l.refresh(t.Context(), n)
				if err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Until(first.renewAt))
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				exchange := l.exchange
				l.exchange = func(ctx context.Context, local netip.Addr, to netip.AddrPort, b []byte) ([]byte, error) {
					if b[1] != 0 {
						t.Fatal("unexpected mapping")
					}
					switch mode {
					case "cancel":
						cancel()
					case "malformed":
						return nil, nil
					case "private":
						return []byte{0, 128, 0, 0, 0, 0, 0, 54, 10, 0, 0, 1}, nil
					}
					return f.address, nil
				}
				if g, err := l.refresh(ctx, n); err == nil || g.endpoint.IsValid() {
					t.Fatal(g, err)
				}
				l.exchange = func(context.Context, netip.Addr, netip.AddrPort, []byte) ([]byte, error) {
					return nil, context.DeadlineExceeded
				}
				if g, err := l.refresh(t.Context(), n); err == nil || g.endpoint.IsValid() {
					t.Fatalf("withdrew then restored without a response: %+v, %v", g, err)
				}
				l.exchange = exchange
				f.address[7], f.mapping[7] = 54, 54
				want := first.endpoint.Port()
				if mode == "private" {
					want = 0
				}
				f.onMap = func() error { return context.DeadlineExceeded }
				if g, err := l.refresh(t.Context(), n); !errors.Is(err, context.DeadlineExceeded) || g.endpoint.IsValid() ||
					l.grant.expires != first.expires || len(f.suggestions) != 2 || f.suggestions[1] != want {
					t.Fatal(g, err, f)
				}
				f.onMap = nil
				if g, err := l.refresh(t.Context(), n); err != nil || g.endpoint != first.endpoint || len(f.suggestions) != 3 || f.suggestions[2] != want {
					t.Fatal(g, err, f)
				}
			})
		})
	}
}

func TestPMPAddress(t *testing.T) {
	for _, ip := range []string{"10.1.2.3", "100.64.0.1", "127.0.0.1", "169.254.0.1", "224.0.0.1",
		"198.18.0.1", "192.0.2.1", "203.0.113.1", "0.1.2.3", "240.0.0.1"} {
		f := newPMP()
		copy(f.address[8:], netip.MustParseAddr(ip).AsSlice())
		if _, err := f.owner(t).refresh(t.Context(), pmpLAN()); !errors.Is(err, errSecondNAT) || len(f.suggestions) != 0 {
			t.Fatal(ip, err)
		}
	}
	for _, answer := range [][]byte{nil, {0, 128, 0, 1, 0, 0, 0, 0}, make([]byte, 12), append(newPMP().address, 0)} {
		f := newPMP()
		f.address = answer
		if _, err := f.owner(t).refresh(t.Context(), pmpLAN()); err == nil || len(f.suggestions) != 0 {
			t.Fatal(answer, err)
		}
	}
}

func TestPMPDifferentPath(t *testing.T) {
	f, n := newPMP(), pmpLAN()
	l := f.owner(t)
	if _, err := l.refresh(t.Context(), n); err != nil {
		t.Fatal(err)
	}
	n.generation++
	n.device = "eth1"
	n.routes = strings.Replace(n.routes, "eth0", n.device, 1)
	if g, err := l.refresh(t.Context(), n); !errors.Is(err, errPMPHeld) || g.endpoint.IsValid() || f.queries != 1 {
		t.Fatal(g, err, f)
	}
}

func TestPMPRefusal(t *testing.T) {
	for _, code := range []byte{1, 2, 3, 4, 5} {
		f := newPMP()
		f.mapping[3] = code
		clear(f.mapping[10:])
		if code == 1 || code == 5 {
			f.mapping = f.mapping[:8]
		}
		l := f.owner(t)
		if g, err := l.refresh(t.Context(), pmpLAN()); err == nil || g.endpoint.IsValid() || !l.holdUntil.IsZero() {
			t.Fatal(code, g, err, l.holdUntil)
		}
	}
}

func TestPMPUncertain(t *testing.T) {
	for name, change := range map[string]func(*pmpFixture){
		"lost":          func(f *pmpFixture) { f.onMap = func() error { return context.DeadlineExceeded } },
		"short":         func(f *pmpFixture) { f.mapping = f.mapping[:15] },
		"long":          func(f *pmpFixture) { f.mapping = append(f.mapping, 0) },
		"version":       func(f *pmpFixture) { f.mapping[0] = 1 },
		"operation":     func(f *pmpFixture) { f.mapping[1] = 130 },
		"unknown":       func(f *pmpFixture) { f.mapping[3] = 6 },
		"wrong refusal": func(f *pmpFixture) { f.mapping[3] = 2; f.mapping[9]++ },
		"short refusal": func(f *pmpFixture) { f.mapping[3] = 2; f.mapping = f.mapping[:9] },
		"internal":      func(f *pmpFixture) { f.mapping[9]++ },
		"external":      func(f *pmpFixture) { clear(f.mapping[10:12]) },
		"zero":          func(f *pmpFixture) { f.mapping[15] = 0 },
		"excess":        func(f *pmpFixture) { f.mapping[14] = 16 },
		"untrusted": func(f *pmpFixture) {
			f.mapping[9]++
			binary.BigEndian.PutUint32(f.mapping[12:], 0xffffffff)
		},
		"restart": func(f *pmpFixture) { f.mapping[7] = 0 },
		"late": func(f *pmpFixture) {
			f.mapping[15] = 1
			f.onMap = func() error { time.Sleep(600 * time.Millisecond); return nil }
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f, n := newPMP(), pmpLAN()
				change(f)
				l := f.owner(t)
				if g, err := l.refresh(t.Context(), n); err == nil || g.endpoint.IsValid() {
					t.Fatal(g, err)
				}
				time.Sleep(lease - time.Second)
				n.generation++
				if _, err := l.refresh(t.Context(), n); !errors.Is(err, errPMPHeld) || len(f.suggestions) != 1 {
					t.Fatal(f, err)
				}
				time.Sleep(time.Second)
				if name == "excess" {
					// A matching grant outlasts the requested hour on this path.
					ttl := time.Duration(binary.BigEndian.Uint32(f.mapping[12:])) * time.Second
					time.Sleep(ttl - lease - time.Millisecond)
					if _, err := l.refresh(t.Context(), n); !errors.Is(err, errPMPHeld) || len(f.suggestions) != 1 {
						t.Fatal("lost oversized grant", err)
					}
					time.Sleep(time.Millisecond)
				}
				f.mapping, f.onMap = newPMP().mapping, nil
				if _, err := l.refresh(t.Context(), n); err != nil || len(f.suggestions) != 2 {
					t.Fatal(f, err)
				}
			})
		})
	}
}

func TestPMPCancelRenewal(t *testing.T) {
	for _, reply := range []bool{false, true} {
		t.Run(fmt.Sprint(reply), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f, n := newPMP(), pmpLAN()
				l := f.owner(t)
				first, err := l.refresh(t.Context(), n)
				if err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Until(first.renewAt))
				f.address[7], f.mapping[7] = 54, 54
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				f.onMap = func() error {
					cancel()
					if reply {
						return nil
					}
					return ctx.Err()
				}
				if g, err := l.refresh(ctx, n); !errors.Is(err, context.Canceled) || g.endpoint.IsValid() || l.grant.endpoint.IsValid() ||
					l.grant.expires != first.expires || time.Until(l.holdUntil) != lease {
					t.Fatal(g, err, l.grant, l.holdUntil)
				}
				n.generation++
				f.address[11] = 9
				// The first post-move recheck also loses its mapping reply.
				f.onMap = func() error { return context.DeadlineExceeded }
				if g, err := l.refresh(t.Context(), n); !errors.Is(err, context.DeadlineExceeded) ||
					g.endpoint.IsValid() || l.grant.expires != first.expires {
					t.Fatal(g, err, l.grant)
				}
				f.onMap = nil
				if g, err := l.refresh(t.Context(), n); err != nil || g.endpoint.String() != "8.8.8.9:43981" ||
					len(f.suggestions) != 4 || f.suggestions[2] != 0 || f.suggestions[3] != 0 {
					t.Fatal(g, err, f)
				}
			})
		})
	}
}

func TestPMPCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	f := newPMP()
	f.onMap = func() error { cancel(); return nil }
	l := f.owner(t)
	if g, err := l.refresh(ctx, pmpLAN()); !errors.Is(err, context.Canceled) || g.endpoint.IsValid() {
		t.Fatal(g, err)
	}
	if _, err := l.refresh(ctx, pmpLAN()); !errors.Is(err, context.Canceled) || f.queries != 1 {
		t.Fatal(err)
	}
	if _, err := l.refresh(t.Context(), pmpLAN()); !errors.Is(err, errPMPHeld) {
		t.Fatal(err)
	}
}

func TestPMPUDP(t *testing.T) {
	for _, mode := range []string{"answer", "retry", "cancel", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			to := conn.LocalAddr().(*net.UDPAddr).AddrPort()
			done := make(chan error, 1)
			go func() {
				var buf [16]byte
				size, from, err := conn.ReadFromUDPAddrPort(buf[:])
				if err == nil && mode == "retry" {
					var again netip.AddrPort
					size, again, err = conn.ReadFromUDPAddrPort(buf[:])
					if err == nil && from != again {
						err = fmt.Errorf("changed source from %v to %v", from, again)
					}
				}
				if err == nil && !bytes.Equal(buf[:size], []byte{0, 0}) {
					err = fmt.Errorf("unexpected request %x", buf[:size])
				}
				if err == nil {
					switch mode {
					case "answer", "retry":
						_, err = conn.WriteToUDPAddrPort(newPMP().address, from)
					case "cancel":
						cancel()
					}
				}
				done <- err
			}()
			got, err := pmpUDP(ctx, to.Addr(), to, []byte{0, 0})
			if serverErr := <-done; serverErr != nil {
				t.Fatal(serverErr)
			}
			switch mode {
			case "answer", "retry":
				if err != nil || !bytes.Equal(got, newPMP().address) {
					t.Fatal(got, err)
				}
			case "cancel":
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			case "deadline":
				var timeout net.Error
				if !errors.As(err, &timeout) || !timeout.Timeout() {
					t.Fatal(err)
				}
			}
		})
	}
}
