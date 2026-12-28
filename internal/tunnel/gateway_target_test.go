package tunnel

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/simnet"
	"github.com/zephyr-zdz/vlan/internal/userspace"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

const printer = "192.168.23.4:631"

func TestFixedTargetPolicy(t *testing.T) {
	for _, s := range []string{
		"", ":631", "*:631", "printer:631", "ipp://192.168.1.1:631", "0.0.0.0:1",
		"127.0.0.1:631", "169.254.1.2:80", "10.77.0.2:631", "10.77.0.99:80", "100.64.0.1:80",
		"172.32.0.1:22", "192.168.1.1:0", "10.0.0.1:65536", "10.0.0.1:+1", "10.0.0.1:080",
		"10.0.0.1:1-2", "10.0.0.1:1,10.1.1.1:2", "10.0.0.0/8:80",
		"[::ffff:10.0.0.1]:80", "[fd00::1]:80",
	} {
		if _, err := fixedTarget(network, s, nil); err == nil {
			t.Fatalf("accepted %q", s)
		}
	}
	for _, s := range []string{printer, "172.16.0.1:1", "172.31.1.2:65535", "10.0.0.1:443"} {
		if _, err := fixedTarget(network, s, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fixedTarget(netip.Prefix{}, printer, nil); err == nil {
		t.Fatal("accepted missing overlay")
	}
}

type localDial struct{ net.Conn }

func (localDial) LocalAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(192, 168, 23, 4), Port: 54321}
}

type virtualConn struct{ net.Conn }

func (virtualConn) LocalAddr() net.Addr {
	return net.TCPAddrFromAddrPort(netip.MustParseAddrPort("10.77.0.2:631"))
}
func (virtualConn) RemoteAddr() net.Addr {
	return net.TCPAddrFromAddrPort(netip.MustParseAddrPort("10.77.0.3:5432"))
}

func TestFixedTargetLifetime(t *testing.T) {
	for _, mode := range []string{"timeout", "shutdown", "idle", "self", "overlay"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				guard := &memberGuard{ctx: ctx, network: network, live: func() bool { return true }, local: netip.MustParseAddrPort("10.77.0.2:631"), peer: addr("10.77.0.3")}
				front, client := net.Pipe()
				back, server := net.Pipe()
				defer client.Close()
				defer server.Close()
				h, err := fixedTarget(network, printer, func(pending context.Context, proto, dst string) (net.Conn, error) {
					if mode == "overlay" {
						t.Error("unexpected dial for changed overlay")
					}
					if mode == "self" {
						return localDial{back}, nil
					}
					if mode == "timeout" {
						<-pending.Done()
					}
					return back, nil
				})
				if err != nil {
					t.Fatal(err)
				}
				if mode == "overlay" {
					guard.network = netip.MustParsePrefix("10.77.0.0/16")
					back.Close()
				}
				done := make(chan struct{})
				go func() { guard.handle(virtualConn{front}, h); close(done) }()
				synctest.Wait()
				switch mode {
				case "timeout":
					time.Sleep(5*time.Second - time.Nanosecond)
				case "idle":
					for range 4 {
						time.Sleep(20 * time.Second)
						go func() { server.Write([]byte{1}) }()
						var b [1]byte
						if _, err := io.ReadFull(client, b[:]); err != nil {
							t.Fatal("active download closed", err)
						}
						synctest.Wait()
					}
					time.Sleep(30*time.Second - time.Nanosecond)
				}
				if mode != "overlay" && mode != "self" {
					select {
					case <-done:
						t.Fatal("closed early")
					default:
					}
				}
				if mode == "shutdown" {
					cancel()
				} else {
					time.Sleep(time.Nanosecond)
				}
				synctest.Wait()
				select {
				case <-done:
				default:
					t.Fatal("session did not drain")
				}
				for _, c := range []net.Conn{server, client} {
					if _, err := c.Read(make([]byte, 1)); err != io.EOF {
						t.Fatal("open connection after close", err)
					}
				}
			})
		})
	}
}

func TestGatewayFixed(t *testing.T) { testGatewayIdentity(t, 2, &targetTest{}) }

type targetTest struct {
	ln       *net.TCPListener
	calls    atomic.Int32
	pending  atomic.Bool
	waiting  chan struct{}
	canceled chan error
}

func (f *targetTest) handler(t *testing.T) gatewayHandler {
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	f.ln = ln
	f.waiting = make(chan struct{})
	f.canceled = make(chan error, 1)
	h, err := fixedTarget(network, printer, func(ctx context.Context, proto, dst string) (net.Conn, error) {
		if proto != "tcp4" || dst != printer {
			t.Error("unexpected dial")
			return nil, net.ErrClosed
		}
		f.calls.Add(1)
		c, err := (&net.Dialer{}).DialContext(ctx, "tcp4", ln.Addr().String())
		if err == nil && f.pending.CompareAndSwap(true, false) {
			close(f.waiting)
			<-ctx.Done()
			f.canceled <- ctx.Err()
		}
		return c, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func (f *targetTest) exercise(t *testing.T, ctx context.Context, sim *simnet.Network, owner *gateway, keys []wire.Key, clients [4]*userspace.Stack, server *wire.Channel, local netip.AddrPort, denied *atomic.Int64) {
	deny, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	if c, err := clients[3].Dial(deny, local); err == nil {
		c.Close()
		t.Fatal("unauthorized connection")
	}
	if denied.Load() == 0 || f.calls.Load() != 0 {
		t.Fatal("denial did not precede dial")
	}
	open := func(i int) (net.Conn, *net.TCPConn) {
		t.Helper()
		dial, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		c, err := clients[i].Dial(dial, local)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		f.ln.SetDeadline(time.Now().Add(5 * time.Second))
		backend, err := f.ln.AcceptTCP()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { backend.Close() })
		return c.(net.Conn), backend
	}
	pass := func(from, to net.Conn, s string) {
		t.Helper()
		until := time.Now().Add(5 * time.Second)
		from.SetWriteDeadline(until)
		to.SetReadDeadline(until)
		if _, err := io.WriteString(from, s); err != nil {
			t.Fatal(err)
		}
		b := make([]byte, len(s))
		if _, err := io.ReadFull(to, b); err != nil || string(b) != s {
			t.Fatal("wrong stream", err)
		}
	}
	end := func(c net.Conn) {
		t.Helper()
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := c.Read(make([]byte, 1)); err != io.EOF {
			t.Fatal("expected EOF", err)
		}
	}
	c, b := open(1)
	pass(c, b, "POST /ipp/print HTTP/1.1\r\nHost: other.invalid\r\nContent-Type: application/ipp\r\nContent-Length: 9\r\n\r\n\x02\x00\x00\x0b\x00\x00\x00\x01\x03")
	if err := c.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	end(b)
	pass(b, c, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
	b.CloseWrite()
	end(c)
	cert, roots := printerCertificate(t)
	for _, name := range []string{"printer.test", "wrong.test"} {
		raw, backend := open(1)
		raw.SetDeadline(time.Now().Add(6 * time.Second))
		backend.SetDeadline(time.Now().Add(6 * time.Second))
		client := tls.Client(raw, &tls.Config{ServerName: name, RootCAs: roots})
		target := tls.Server(backend, &tls.Config{Certificates: []tls.Certificate{cert}})
		result := make(chan error, 1)
		go func() { result <- target.Handshake() }()
		err := client.Handshake()
		remoteErr := <-result
		if name == "printer.test" {
			if err != nil || remoteErr != nil {
				t.Fatal(err, remoteErr)
			}
			pass(client, target, "Get-Printer-Attributes")
		} else {
			var mismatch x509.HostnameError
			if !errors.As(err, &mismatch) {
				t.Fatal("expected name mismatch", err)
			}
		}
		raw.Close()
		backend.Close()
	}
	one, a := open(1)
	two, stable := open(2)
	pass(one, a, "CONNECT other.invalid:9090 HTTP/1.1\r\n\r\n")
	pass(two, stable, "before")
	if f.calls.Load() != 5 {
		t.Fatal("payload triggered another dial")
	}
	old := owner.current.Load().table()[keys[0]]
	survivor := owner.current.Load().table()[keys[1]]
	f.pending.Store(true)
	late, held := open(1)
	// AcceptTCP can finish before DialContext returns. Withdrawing then
	// can cancel the real loopback dial before the late-result hook runs.
	select {
	case <-f.waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("dial did not enter the pending hook")
	}
	late.SetWriteDeadline(time.Now().Add(time.Second))
	if _, err := late.Write([]byte("must not pass")); err != nil {
		t.Fatal(err)
	}
	restore := withdraw(t, sim, server, old)
	select {
	case err := <-f.canceled:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pending dial survived")
	}
	select {
	case <-old.joined:
	case <-time.After(5 * time.Second):
		t.Fatal("workers survived")
	}
	restore()
	end(a)
	end(held)
	for {
		if d := owner.current.Load(); d != nil && d.table()[keys[0]] != nil && d.table()[keys[0]] != old {
			if d.table()[keys[1]] != survivor {
				t.Fatal("rotated unaffected grant")
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("missing reapproval")
		case <-time.After(10 * time.Millisecond):
		}
	}
	pass(stable, two, "after")
	// No further authority. Wait for the unchanged member's actual grant to expire.
	sim.SetDrop(func(from, to netip.AddrPort) bool { return from == serverAddr || to == serverAddr })
	stable.SetReadDeadline(time.Now().Add(16 * time.Second))
	if _, err := stable.Read(make([]byte, 1)); err != io.EOF {
		t.Fatal("backend survived expiry", err)
	}
	if survivor.valid() {
		t.Fatal("closed before grant expiry")
	}
}

func printerCertificate(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Fixture CA"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	root, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(root)
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), DNSNames: []string{"printer.test"}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	leafPub, leafKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	data, err := x509.CreateCertificate(rand.Reader, leaf, root, leafPub, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{data}, PrivateKey: leafKey}, pool
}
