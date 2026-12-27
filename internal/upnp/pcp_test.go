package upnp

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"
)

// The fake gateway sees synthetic LAN addresses only. Keep nonce values
// inside the fixture, including on test failures.
type pcpFixture struct {
	calls          int
	nonce          [12]byte
	suggestion     netip.AddrPort
	epoch, seconds uint32
	external       netip.AddrPort
	change         func([]byte) ([]byte, error)
}

func mapAnswer(request []byte, endpoint netip.AddrPort, epoch, seconds uint32) []byte {
	b := make([]byte, 60)
	b[0], b[1] = 2, 129
	binary.BigEndian.PutUint32(b[4:], seconds)
	binary.BigEndian.PutUint32(b[8:], epoch)
	copy(b[24:42], request[24:42])
	binary.BigEndian.PutUint16(b[42:], endpoint.Port())
	ip := endpoint.Addr().As16()
	copy(b[44:], ip[:])
	return b
}

func newPCP(t *testing.T) (*pcpLease, *pcpFixture) {
	f := &pcpFixture{epoch: 50, seconds: 8, external: netip.MustParseAddrPort("8.8.8.8:43981")}
	l := &pcpLease{port: 4660, allowed: true}
	l.exchange = func(ctx context.Context, local netip.Addr, to netip.AddrPort, b []byte) ([]byte, error) {
		t.Helper()
		if ctx.Err() != nil || local.String() != "192.168.1.2" || to.String() != "192.168.1.1:5351" {
			t.Fatal("unexpected PCP path or cancellation")
		}
		if len(b) != 60 || !bytes.Equal(b[:8], []byte{2, 1, 0, 0, 0, 0, 14, 16}) ||
			[16]byte(b[8:]) != local.As16() || !bytes.Equal(b[36:42], []byte{17, 0, 0, 0, 0x12, 0x34}) {
			t.Fatal("invalid MAP request")
		}
		f.calls++
		f.nonce = [12]byte(b[24:])
		ip := netip.AddrFrom16([16]byte(b[44:]))
		if !ip.Is4In6() || f.nonce == [12]byte{} {
			t.Fatal("invalid MAP suggestion or nonce")
		}
		f.suggestion = netip.AddrPortFrom(ip.Unmap(), binary.BigEndian.Uint16(b[42:]))
		answer := mapAnswer(b, f.external, f.epoch, f.seconds)
		if f.change != nil {
			return f.change(answer)
		}
		return answer, nil
	}
	return l, f
}

func TestPCPGates(t *testing.T) {
	n := pmpLAN()
	l, f := newPCP(t)
	check := func() {
		t.Helper()
		if g, err := l.refresh(t.Context(), n); err == nil || g.endpoint.IsValid() || f.calls != 0 {
			t.Fatal("unexpected MAP")
		}
	}
	l.allowed = false
	check()
	l.allowed, l.port = true, 0
	check()
	l.port = 4660
	n.routes += n.routes
	check()
	n = pmpLAN()
	n.local = netip.MustParsePrefix("192.168.2.2/24")
	check()
}

func TestPCPGrant(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, f := newPCP(t)
		n := pmpLAN()
		f.change = func(b []byte) ([]byte, error) {
			return append(b, 128, 0, 0, 1, 1, 0, 0, 0, 99, 0, 0, 0, 255, 0, 0, 0), nil
		}
		first, err := l.refresh(t.Context(), n)
		if err != nil || first.endpoint != f.external || f.suggestion.String() != "0.0.0.0:0" ||
			time.Until(first.renewAt) != 4*time.Second || time.Until(first.expires) != 8*time.Second {
			t.Fatal(first, err)
		}
		nonce := f.nonce
		if g, err := l.refresh(t.Context(), n); err != nil || g != first || f.calls != 1 {
			t.Fatal("duplicate MAP")
		}
		time.Sleep(time.Until(first.renewAt))
		f.epoch, f.seconds = 54, 3600
		f.external = netip.MustParseAddrPort("1.1.1.1:12345")
		second, err := l.refresh(t.Context(), n)
		if err != nil || second.endpoint != f.external || f.suggestion != first.endpoint || f.nonce != nonce ||
			time.Until(second.renewAt) != renew || time.Until(second.expires) != lease {
			t.Fatal(second, err)
		}
		time.Sleep(lease)
		if _, err := l.refresh(t.Context(), n); err != nil || f.nonce == nonce || f.suggestion.Port() != 0 {
			t.Fatal("reused expired binding", err)
		}
	})
}

func TestPCPInvalid(t *testing.T) {
	for name, change := range map[string]func([]byte) []byte{
		"wrong legacy operation": func([]byte) []byte { return []byte{0, 130, 0, 1, 0, 0, 0, 50} },
		"wrong legacy result":    func([]byte) []byte { return []byte{0, 129, 0, 2, 0, 0, 0, 50} },
		"empty":                  func(b []byte) []byte { return nil },
		"header":                 func(b []byte) []byte { return b[:24] },
		"short":                  func(b []byte) []byte { return b[:56] },
		"oversize":               func(b []byte) []byte { return append(b, make([]byte, 1044)...) },
		"version":                func(b []byte) []byte { b[0] = 1; return b },
		"request":                func(b []byte) []byte { b[1] = 1; return b },
		"opcode":                 func(b []byte) []byte { b[1] = 130; return b },
		"nonce":                  func(b []byte) []byte { b[35]++; return b },
		"tcp":                    func(b []byte) []byte { b[36] = 6; return b },
		"port":                   func(b []byte) []byte { b[41]++; return b },
		"assigned":               func(b []byte) []byte { clear(b[42:44]); return b },
		"ipv6":                   func(b []byte) []byte { b[44] = 32; return b },
		"zero":                   func(b []byte) []byte { clear(b[4:8]); return b },
		"excess":                 func(b []byte) []byte { binary.BigEndian.PutUint32(b[4:], 0xffffffff); return b },
		"third party":            func(b []byte) []byte { return append(b, 1, 0, 0, 0) },
		"alignment":              func(b []byte) []byte { return append(b, 128, 0, 0, 1, 7) },
		"truncated":              func(b []byte) []byte { return append(b, 128, 0, 255, 255) },
		"unknown result":         func(b []byte) []byte { b[3] = 255; return b },
		"wrong refusal":          func(b []byte) []byte { b[3] = 10; b[24]++; return b },
		"short quota":            func(b []byte) []byte { b[3] = 10; return b[:24] },
	} {
		t.Run(name, func(t *testing.T) {
			l, f := newPCP(t)
			f.change = func(b []byte) ([]byte, error) { return change(b), nil }
			if g, err := l.refresh(t.Context(), pmpLAN()); !errors.Is(err, errPCPReply) || g.endpoint.IsValid() {
				t.Fatal(g, err)
			}
			if _, err := l.refresh(t.Context(), pmpLAN()); !errors.Is(err, errPCPHeld) || f.calls != 1 {
				t.Fatal("uncertain mapping retried", err)
			}
		})
	}
}

func TestPCPLegacyRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, f := newPCP(t)
		n := pmpLAN()
		refuse := func([]byte) ([]byte, error) { return []byte{0, 129, 0, 1, 0, 0, 0, 54}, nil }
		check := func(hold time.Time) {
			t.Helper()
			f.change = refuse
			g, err := l.refresh(t.Context(), n)
			if !errors.Is(err, pcpResult(1)) || g.endpoint.IsValid() || l.assigned.IsValid() ||
				l.nonce != [12]byte{} || !l.holdUntil.Equal(hold) {
				t.Fatal(g, err, l.holdUntil)
			}
		}
		for _, header := range [][]byte{{0, 128, 0, 1, 0, 0, 0, 54}, {1, 129, 0, 1}, {3, 129, 0, 1}} {
			f.change = func(b []byte) ([]byte, error) {
				if len(header) == 8 {
					return header, nil
				}
				copy(b, header)
				return b[:24], nil
			}
			if _, err := l.refresh(t.Context(), n); !errors.Is(err, pcpResult(1)) || !l.holdUntil.IsZero() {
				t.Fatal(header, err)
			}
		}
		check(time.Time{})
		f.change = nil
		first, err := l.refresh(t.Context(), n)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Until(first.renewAt))
		check(first.expires)
	})
}

func TestPCPRefusal(t *testing.T) {
	for _, code := range []byte{1, 4, 8, 9, 10, 12} {
		l, f := newPCP(t)
		f.change = func(b []byte) ([]byte, error) {
			b[3] = code
			if code == 1 || code == 4 {
				return b[:24], nil
			}
			return b, nil
		}
		if g, err := l.refresh(t.Context(), pmpLAN()); !errors.Is(err, pcpResult(code)) || g.endpoint.IsValid() || !l.holdUntil.IsZero() {
			t.Fatal(code, g, err)
		}
	}
}

func TestPCPLongGrant(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, f := newPCP(t)
		f.seconds = 7200
		path, _ := pmpLAN().path()
		if g, err := l.refresh(t.Context(), pmpLAN()); err == nil || g.endpoint.IsValid() || time.Until(l.blockedUntil(path)) != 2*lease {
			t.Fatal(g, err, l.blockedUntil(path))
		}
		time.Sleep(lease)
		if _, err := l.refresh(t.Context(), pmpLAN()); !errors.Is(err, errPCPHeld) || f.calls != 1 {
			t.Fatal("early replacement", err)
		}
		time.Sleep(lease)
		f.seconds = 60
		if _, err := l.refresh(t.Context(), pmpLAN()); err != nil || f.calls != 2 {
			t.Fatal(err)
		}
	})
}

func TestPCPLongGrantMove(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, f := newPCP(t)
		n := pmpLAN()
		f.seconds = 0xffffffff
		if g, err := l.refresh(t.Context(), n); err == nil || g.endpoint.IsValid() {
			t.Fatal(g, err)
		}
		time.Sleep(lease)
		other := n
		other.generation++
		other.routes = fmt.Sprintf("eth0 00000000 %08X 0003 0 0 100 00000000\n",
			binary.NativeEndian.Uint32([]byte{192, 168, 1, 3}))
		l.exchange = func(_ context.Context, _ netip.Addr, to netip.AddrPort, b []byte) ([]byte, error) {
			if to.String() != "192.168.1.3:5351" {
				t.Fatal("contacted excluded gateway")
			}
			return mapAnswer(b, f.external, 20, 30), nil
		}
		if g, err := l.refresh(t.Context(), other); err != nil || !g.endpoint.IsValid() {
			t.Fatal(g, err)
		}
		time.Sleep(31 * time.Second)
		n.generation += 2
		if _, err := l.refresh(t.Context(), n); !errors.Is(err, errPCPHeld) {
			t.Fatal("forgot previous gateway", err)
		}
	})
}

func TestPCPUncertainCreation(t *testing.T) {
	for _, mode := range []string{"lost", "cancel", "late", "private"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l, f := newPCP(t)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				f.change = func(b []byte) ([]byte, error) {
					switch mode {
					case "lost":
						return nil, context.DeadlineExceeded
					case "cancel":
						cancel()
					case "late":
						time.Sleep(4 * time.Second)
					case "private":
						b[56] = 10
					}
					return b, nil
				}
				if g, err := l.refresh(ctx, pmpLAN()); err == nil || g.endpoint.IsValid() {
					t.Fatal(g, err)
				}
				nonce := f.nonce
				wait := lease
				if mode == "late" || mode == "private" {
					wait = 8 * time.Second
				}
				if time.Until(l.holdUntil) != wait || l.nonce != [12]byte{} {
					t.Fatal("wrong exclusion or retained nonce")
				}
				time.Sleep(wait - time.Millisecond)
				if _, err := l.refresh(t.Context(), pmpLAN()); !errors.Is(err, errPCPHeld) || f.calls != 1 {
					t.Fatal(err)
				}
				time.Sleep(time.Millisecond)
				f.change = nil
				if _, err := l.refresh(t.Context(), pmpLAN()); err != nil || f.nonce == nonce {
					t.Fatal("failed fresh allocation", err)
				}
			})
		})
	}
}

func TestPCPRenewal(t *testing.T) {
	for _, mode := range []string{"lost", "cancel", "malformed", "quota", "restart", "jump", "move", "withdraw", "disabled", "port", "late"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l, f := newPCP(t)
				n := pmpLAN()
				first, err := l.refresh(t.Context(), n)
				if err != nil {
					t.Fatal(err)
				}
				nonce := f.nonce
				time.Sleep(time.Until(first.renewAt))
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				f.epoch = 54
				switch mode {
				case "move":
					n.generation++
				case "port":
					l.port++
				case "disabled":
					l.allowed = false
				case "withdraw":
					l.withdraw()
				case "restart":
					f.epoch = 1
				case "jump":
					f.epoch = 500
				}
				f.change = func(b []byte) ([]byte, error) {
					switch mode {
					case "lost":
						return nil, context.DeadlineExceeded
					case "cancel":
						cancel()
					case "malformed":
						b[24]++
					case "quota":
						b[3] = 10
					case "late":
						b[7] = 1
						time.Sleep(600 * time.Millisecond)
					}
					return b, nil
				}
				g, err := l.refresh(ctx, n)
				if err == nil || g.endpoint.IsValid() != (mode == "lost") || f.nonce != nonce {
					t.Fatal(g, err)
				}
				switch mode {
				case "move", "withdraw", "disabled", "port", "late", "restart", "jump":
					if l.nonce != [12]byte{} || l.grant.endpoint.IsValid() {
						t.Fatal("binding survived withdrawal")
					}
					l.allowed = true
					l.port = 4660
					if _, err := l.refresh(t.Context(), n); !errors.Is(err, errPCPHeld) {
						t.Fatal(err)
					}
					time.Sleep(time.Until(l.holdUntil))
					f.change = nil
					if _, err := l.refresh(t.Context(), n); err != nil || f.nonce == nonce || f.suggestion.Port() != 0 {
						t.Fatal("stale binding", err)
					}
					return
				case "lost":
					if g.expires != first.expires || g.endpoint != first.endpoint || !g.renewAt.Before(g.expires) {
						t.Fatal(g)
					}
					time.Sleep(time.Until(g.renewAt))
					f.epoch += 2
				default:
					f.change = func([]byte) ([]byte, error) { return nil, context.DeadlineExceeded }
					if g, err := l.refresh(t.Context(), n); err == nil || g.endpoint.IsValid() {
						t.Fatal("revived stale endpoint")
					}
				}
				f.change = nil
				if g, err := l.refresh(t.Context(), n); err != nil || g.endpoint != first.endpoint || f.nonce != nonce || f.suggestion != first.endpoint {
					t.Fatal(g, err)
				}
			})
		})
	}
}

func TestPCPLoopback(t *testing.T) {
	for _, mode := range []string{"source", "retry", "retry refusal", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			listen := func() *net.UDPConn {
				conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { conn.Close() })
				if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
					t.Fatal(err)
				}
				return conn
			}
			conn, other := listen(), listen()
			to := conn.LocalAddr().(*net.UDPAddr).AddrPort()
			l, f := newPCP(t)
			l.exchange = func(ctx context.Context, _ netip.Addr, _ netip.AddrPort, b []byte) ([]byte, error) {
				if mode == "retry" || mode == "retry refusal" {
					return gatewayUDP(ctx, to.Addr(), to, b, pcpMax, 100*time.Millisecond, time.Second)
				}
				return pcpUDP(ctx, to.Addr(), to, b)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			serve := func() error {
				var buf [61]byte
				size, from, err := conn.ReadFromUDPAddrPort(buf[:])
				if err != nil {
					return err
				}
				if size != 60 {
					return errors.New("bad MAP size")
				}
				answer := mapAnswer(buf[:60], f.external, 10, 30)
				switch mode {
				case "source":
					if _, err := other.WriteToUDPAddrPort([]byte{1}, from); err != nil {
						return err
					}
				case "cancel":
					cancel()
					return nil
				default:
					var retry [61]byte
					size, again, err := conn.ReadFromUDPAddrPort(retry[:])
					if err != nil {
						return err
					}
					if size != 60 || from != again || retry != buf {
						return errors.New("MAP changed on retransmission")
					}
					if mode == "retry refusal" {
						answer[3] = 10
					} else {
						answer[2] = 1 // reserved in PCP, not the result code
					}
				}
				_, err = conn.WriteToUDPAddrPort(answer, from)
				return err
			}
			done := make(chan error, 1)
			go func() { done <- serve() }()
			g, err := l.refresh(ctx, pmpLAN())
			if serverErr := <-done; serverErr != nil {
				t.Fatal(serverErr)
			}
			switch mode {
			case "cancel", "retry refusal":
				want := errRetryRefused
				if mode == "cancel" {
					want = context.Canceled
				}
				if !errors.Is(err, want) || g.endpoint.IsValid() || !l.holdUntil.After(time.Now()) {
					t.Fatal(g, err)
				}
			default:
				if err != nil || g.endpoint != f.external {
					t.Fatal(g, err)
				}
			}
		})
	}
}
