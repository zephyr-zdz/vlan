//go:build linux || darwin

package node

import (
	"bytes"
	"context"
	"net/netip"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/unix"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

func TestWakeUDP(t *testing.T) {
	f := grants(t, 2)
	if registeredWakeWriter(f.socket, &wakeCall{n: f.Node, addr: f.r.Observed, b: wakeBinding{server: f.addr}}) != nil {
		t.Fatal("unsupported connection acquired a sender")
	}
	packet := f.server.Seal(wire.TypeWakeBegin, wire.Wake{Request: [16]byte{1}}.Body())
	v4, v6 := f.addr, netip.MustParseAddrPort("[2001:db8::7]:4040")
	src4, src6 := &unix.SockaddrInet4{Port: 9001}, &unix.SockaddrInet6{Port: 9001}
	for _, tc := range []struct {
		name  string
		local unix.Sockaddr
		to    netip.AddrPort
		want  unix.Sockaddr
	}{
		{"ipv4", src4, v4, &unix.SockaddrInet4{Addr: v4.Addr().As4(), Port: 1000}},
		{"dual", src6, v4, &unix.SockaddrInet6{Addr: v4.Addr().As16(), Port: 1000}},
		{"ipv6", src6, v6, &unix.SockaddrInet6{Addr: v6.Addr().As16(), Port: 4040}},
		{"wrong family", src4, v6, nil},
		{"unbound", &unix.SockaddrInet4{}, v4, nil},
		{"not UDP", &unix.SockaddrUnix{}, v4, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			w := wakeUDP{server: v4, peer: v6, run: t.Context(), self: f.cfg.Identity.Public(),
				control: func(fn func(uintptr)) error { fn(91); return nil },
				local: func(fd int) (unix.Sockaddr, error) {
					if fd != 91 {
						t.Fatal("changed descriptor")
					}
					return tc.local, nil
				},
				send: func(fd int, p, oob []byte, dst unix.Sockaddr, flags int) (int, error) {
					calls++
					if fd != 91 || !reflect.DeepEqual(dst, tc.want) || flags != unix.MSG_DONTWAIT || oob != nil || !bytes.Equal(p, packet) {
						t.Fatal("unexpected datagram")
					}
					return len(p), nil
				}}
			ctx, cancel := context.WithTimeout(t.Context(), wakeWriteLimit)
			defer cancel()
			if got := w.WriteWake(ctx, packet, tc.to); got != (tc.want != nil) || calls > 1 || got != (calls == 1) {
				t.Fatal("unexpected send result")
			}
		})
	}
	w := wakeUDP{server: v4, peer: v6, run: t.Context(), self: f.cfg.Identity.Public(), control: func(func(uintptr)) error { t.Fatal("unexpected descriptor access"); return nil }}
	ctx, cancel := context.WithTimeout(t.Context(), wakeWriteLimit)
	defer cancel()
	for _, s := range []string{"127.0.0.1:80", "0.0.0.0:1", "255.255.255.255:7", "224.0.0.1:9", "192.0.2.1:0", "[::ffff:192.0.2.1]:9", "[fe80::1%en0]:9", "[2001:db8::1%en0]:9"} {
		if wakeEndpoint(netip.MustParseAddrPort(s)) {
			t.Fatal("unsupported endpoint")
		}
	}
	w.WriteWake(ctx, packet, netip.MustParseAddrPort("192.0.2.9:1000"))
	w.WriteWake(ctx, nil, v4)
	w.WriteWake(ctx, append(packet, make([]byte, 512)...), v4)
	w.WriteWake(ctx, f.channel.Seal(wire.TypeWakeBegin, nil), v4)
	w.WriteWake(context.Background(), packet, v4)
	long, stop := context.WithTimeout(t.Context(), time.Minute)
	defer stop()
	w.WriteWake(long, packet, v4)
	cancel()
	w.WriteWake(ctx, packet, v4)
}

func TestWakeUDPFailure(t *testing.T) {
	for _, name := range []string{"closed", "local", "shutdown", "expired", "cancel", "short", "congested", "interrupted", "late", "closing"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := grants(t, 2)
				packet := f.server.Seal(wire.TypeWakeCheck, wire.Wake{}.Body())
				run, stop := context.WithCancel(t.Context())
				defer stop()
				ctx, cancel := context.WithTimeout(t.Context(), wakeWriteLimit)
				defer cancel()
				calls, want := 0, 0
				w := wakeUDP{server: f.addr, peer: f.r.Observed, run: run, self: f.cfg.Identity.Public(),
					control: func(fn func(uintptr)) error {
						if name == "closed" {
							return unix.EBADF
						}
						fn(42)
						return nil
					},
					local: func(int) (unix.Sockaddr, error) {
						switch name {
						case "local":
							return nil, unix.EBADF
						case "shutdown":
							stop()
						case "expired":
							time.Sleep(wakeWriteLimit)
						case "cancel":
							cancel()
						default:
							want = 1
						}
						return &unix.SockaddrInet4{Port: 1000}, nil
					},
					send: func(_ int, p, _ []byte, _ unix.Sockaddr, _ int) (int, error) {
						calls++
						switch name {
						case "short":
							return len(p) - 1, nil
						case "congested":
							return 0, unix.EAGAIN
						case "interrupted":
							return 0, unix.EINTR
						case "late":
							time.Sleep(wakeWriteLimit)
						case "closing":
							stop()
						}
						return len(p), nil
					}}
				if w.WriteWake(ctx, packet, f.addr) || calls != want {
					t.Fatal("unexpected retry or success")
				}
			})
		})
	}
}
