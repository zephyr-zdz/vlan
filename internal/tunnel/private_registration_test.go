package tunnel

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"net"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

func privateExperiment(t *testing.T) {
	t.Helper()
	if os.Getenv("VLAN_TEST_PRIVATE_HTTPS") != "1" {
		t.Skip("explicit in-process HTTPS experiment only")
	}
}

func TestPrivateHTTPSAdmission(t *testing.T) {
	privateExperiment(t)
	a := newLabTrust(t)
	id, err := wire.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"wrong host", "unknown root", "missing client", "other member", "untrusted client"} {
		t.Run(name, func(t *testing.T) {
			s := newLab(t.Context())
			defer s.shutdown()
			c := a.client(0)
			switch name {
			case "wrong host":
				c.ServerName = "other.invalid"
			case "unknown root":
				c.RootCAs = x509.NewCertPool()
			case "missing client":
				c.Certificates = nil
			case "other member":
				c = a.client(1)
			case "untrusted client":
				c.Certificates = newLabTrust(t).client(0).Certificates
			}
			err := s.start(a, 0, id.Public(), c)
			if err == nil || len(s.server) != 0 {
				t.Fatal("unexpected admission")
			}
			var host x509.HostnameError
			var issuer x509.UnknownAuthorityError
			switch name {
			case "wrong host":
				if !errors.As(err, &host) {
					t.Fatal("expected hostname rejection")
				}
			case "unknown root", "untrusted client":
				if !errors.As(err, &issuer) {
					t.Fatal("expected untrusted issuer")
				}
			case "other member":
				if !errors.Is(err, labDenied) {
					t.Fatal("expected certificate pin rejection")
				}
			case "missing client":
				if !strings.Contains(err.Error(), "client didn't provide a certificate") {
					t.Fatal("expected missing certificate")
				}
			}
		})
	}
	t.Run("wrong VLAN sender", func(t *testing.T) {
		s := newLab(t.Context())
		defer s.shutdown()
		if err := s.start(a, 0, id.Public(), a.client(0)); err != nil {
			t.Fatal(err)
		}
		if s.start(a, 1, id.Public(), a.client(1)) == nil {
			t.Fatal("duplicate enrollment")
		}
		other, err := wire.NewIdentity()
		if err != nil {
			t.Fatal(err)
		}
		ch, err := other.Channel(id.Public())
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.peers[0].WriteToUDPAddrPort(ch.Seal(wire.TypeRegister, nil), serverAddr); err != nil {
			t.Fatal(err)
		}
		select {
		case <-s.ctx.Done():
			if len(s.server) != 0 {
				t.Fatal("foreign frame reached coordinator")
			}
		case <-time.After(time.Second):
			t.Fatal("foreign sender not rejected")
		}
	})
}

func TestPrivateHTTPSBounds(t *testing.T) {
	privateExperiment(t)
	s := newLab(t.Context())
	defer s.shutdown()
	p := &s.peers[0]
	b := make([]byte, labBody)
	if _, err := p.WriteToUDPAddrPort(b, labSlot(1)); err == nil {
		t.Fatal("arbitrary destination")
	}
	if _, err := s.WriteToUDPAddrPort(b, serverAddr); err == nil {
		t.Fatal("unknown slot")
	}
	if _, err := labRead(bytes.NewReader(b), -1); err == nil {
		t.Fatal("unbounded body")
	}
	if _, err := labRead(bytes.NewReader(b), labBody+1); err != labDenied {
		t.Fatal("oversized body")
	}
	for _, q := range []labQueue{s.server, p.up, p.down, p.in} {
		if q.put(serverAddr, append(b, 0)) == nil {
			t.Fatal("oversized frame")
		}
		for i := 0; i < labDepth*10; i++ {
			if (q.put(serverAddr, b) == nil) != (i < labDepth) {
				t.Fatal("queue did not enforce cap")
			}
		}
	}
	now := time.Now()
	for dir := 0; dir < 2; dir++ {
		pipe := labPipe{budget: &s.budget, dir: dir}
		if !pipe.reserve(labBurst, now) || pipe.reserve(1, now) || !pipe.reserve(1024, now.Add(time.Second/64)) || pipe.reserve(1, now.Add(time.Second/64)) {
			t.Fatal("incorrect burst or refill")
		}
	}
	s.budget.used = labTotal - 1
	left, right := labPipe{budget: &s.budget}, labPipe{budget: &s.budget, dir: 1}
	if !left.reserve(1, now) || right.reserve(1, now) {
		t.Fatal("shared limit exceeded")
	}
	s.revoke()
	if _, _, err := p.ReadFromUDPAddrPort(b); !errors.Is(err, net.ErrClosed) {
		t.Fatal("queued data survived revocation")
	}
	if _, err := p.WriteToUDPAddrPort(b, serverAddr); !errors.Is(err, net.ErrClosed) {
		t.Fatal("write after revocation")
	}
	if _, _, err := s.ReadFromUDPAddrPort(b); !errors.Is(err, net.ErrClosed) {
		t.Fatal("server read after revocation")
	}
}

// A worker failing admission retires the pair, including the other
// client. Exercise both directions without starting a coordinator reader.
func TestPrivateHTTPSPressure(t *testing.T) {
	privateExperiment(t)
	for _, name := range []string{"coordinator inbox", "client inbox", "shared quota"} {
		t.Run(name, func(t *testing.T) {
			a := newLabTrust(t)
			s := newLab(t.Context())
			defer s.shutdown()
			var ids [2]*wire.Identity
			for i := range ids {
				id, err := wire.NewIdentity()
				if err != nil {
					t.Fatal(err)
				}
				ids[i] = id
				if s.start(a, i, id.Public(), a.client(i)) != nil {
					t.Fatal("admission failed")
				}
			}
			p := &s.peers[0]
			ch, err := ids[0].Channel(ids[1].Public())
			if err != nil {
				t.Fatal(err)
			}
			frame := ch.Seal(wire.TypePing, nil)
			switch name {
			case "shared quota":
				s.budget.mu.Lock()
				s.budget.used = labTotal
				s.budget.mu.Unlock()
				// The next poll on either pipe must fail.
			case "coordinator inbox", "client inbox":
				q := s.server
				if name == "client inbox" {
					q = p.in
				}
				for range labDepth {
					if q.put(serverAddr, frame) != nil {
						t.Fatal("early overflow")
					}
				}
				if name == "client inbox" {
					_, err = s.WriteToUDPAddrPort(frame, labSlot(0))
				} else {
					_, err = p.WriteToUDPAddrPort(frame, serverAddr)
				}
				if err != nil {
					t.Fatal("frame never reached worker queue")
				}
			}
			select {
			case <-s.ctx.Done():
			case <-time.After(time.Second):
				t.Fatal("pressure did not retire pair")
			}
			if _, err := s.peers[1].WriteToUDPAddrPort(frame, serverAddr); !errors.Is(err, net.ErrClosed) {
				t.Fatal("second pipe survived")
			}
		})
	}
}

func TestPrivateHTTPSLifetime(t *testing.T) {
	privateExperiment(t)
	a := newLabTrust(t)
	for _, name := range []string{"cancel", "expire", "withdraw"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			if name == "expire" {
				cancel()
				ctx, cancel = context.WithTimeout(t.Context(), 500*time.Millisecond)
			}
			defer cancel()
			s := newLab(ctx)
			defer s.shutdown()
			id, err := wire.NewIdentity()
			if err != nil {
				t.Fatal(err)
			}
			if err = s.start(a, 0, id.Public(), a.client(0)); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { _, _, err := s.peers[0].ReadFromUDPAddrPort(make([]byte, labBody)); done <- err }()
			switch name {
			case "cancel":
				cancel()
			case "expire":
				// Let the parent deadline expire during active polling.
			case "withdraw":
				s.peers[0].Close()
			}
			select {
			case err := <-done:
				if !errors.Is(err, net.ErrClosed) {
					t.Fatal("read remained active")
				}
			case <-time.After(time.Second):
				t.Fatal("reader stuck")
			}
			if name == "expire" && !errors.Is(s.ctx.Err(), context.DeadlineExceeded) {
				t.Fatal("not expired")
			}
			next, err := wire.NewIdentity()
			if err != nil {
				t.Fatal(err)
			}
			if s.start(a, 1, next.Public(), a.client(1)) == nil || s.ctx.Err() == nil {
				t.Fatal("session resumed")
			}
		})
	}
}

// Simulate loss of the whole lab, never reconnect a retired pipe.
func TestPrivateHTTPSRestart(t *testing.T) {
	privateExperiment(t)
	old, fresh := newLabTrust(t), newLabTrust(t)
	id, err := wire.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	s := newLab(t.Context())
	defer s.shutdown()
	if s.start(old, 0, id.Public(), old.client(0)) != nil {
		t.Fatal("first connection failed")
	}
	s.shutdown()
	if _, err := s.peers[0].WriteToUDPAddrPort([]byte{1}, serverAddr); !errors.Is(err, net.ErrClosed) {
		t.Fatal("retired pipe accepted a write")
	}
	denied := newLab(t.Context())
	defer denied.shutdown()
	stale := fresh.client(0)
	stale.Certificates = old.client(0).Certificates
	var issuer x509.UnknownAuthorityError
	if !errors.As(denied.start(fresh, 0, id.Public(), stale), &issuer) {
		t.Fatal("expected old certificate rejection")
	}
	restarted := newLab(t.Context())
	defer restarted.shutdown()
	if restarted.start(fresh, 0, id.Public(), fresh.client(0)) != nil {
		t.Fatal("fresh connection failed")
	}
}

// Cold participants share the TLS session, but own only their endpoint.
// Cancellation can reach the coordinator or either Node.Run first. Its
// read interrupt must not revoke the session under the remaining readers.
// Session failure or explicit withdrawal still closes every child.
type coldConn struct {
	session, ctx context.Context
	cancel       context.CancelFunc
	in           labQueue
	write        func([]byte, netip.AddrPort) (int, error)
}

func (s *labSession) coldEndpoints() (coord.Conn, [2]node.Conn) {
	endpoint := func(in labQueue, writer node.Conn) *coldConn {
		ctx, cancel := context.WithCancel(s.ctx)
		return &coldConn{s.ctx, ctx, cancel, in, writer.WriteToUDPAddrPort}
	}
	return endpoint(s.server, s), [2]node.Conn{
		endpoint(s.peers[0].in, &s.peers[0]),
		endpoint(s.peers[1].in, &s.peers[1]),
	}
}

func (c *coldConn) ReadFromUDPAddrPort(b []byte) (int, netip.AddrPort, error) {
	n, src, err := c.in.read(c.ctx, b)
	// Revocation may still be propagating to the child on a queued read.
	if c.session.Err() != nil {
		return 0, netip.AddrPort{}, net.ErrClosed
	}
	return n, src, err
}

func (c *coldConn) WriteToUDPAddrPort(b []byte, to netip.AddrPort) (int, error) {
	if c.ctx.Err() != nil {
		return 0, net.ErrClosed
	}
	return c.write(b, to)
}

func (c *coldConn) Close() error { c.cancel(); return nil }

func (c *coldConn) SetReadDeadline(t time.Time) error {
	if t.After(time.Now()) {
		return labDenied
	}
	return c.Close()
}

func TestPrivateHTTPSCold(t *testing.T) {
	privateExperiment(t)
	for _, name := range []string{"fresh", "full-restart"} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			a := newLabTrust(t)
			// Cleanup runs in reverse order: join all participants first,
			// then revoke the shared session and join its workers.
			s := newLab(context.Background())
			t.Cleanup(func() {
				s.shutdown()
				total := s.budget.written[0] + s.budget.written[1]
				t.Logf("final TLS written up/down=%v reserved=%d", s.budget.written, s.budget.used)
				if total > s.budget.used || s.budget.used > labTotal {
					t.Fatal("accounting mismatch")
				}
			})
			configure := func(i int, c *node.Config) {
				c.NoRelay = true
				if wire.UsableEndpoint(labSlot(i)) {
					t.Fatal("dialable slot")
				}
				if err := s.start(a, i, c.Identity.Public(), a.client(i)); err != nil {
					t.Fatal(err)
				}
			}
			server, peers := s.coldEndpoints()
			m := startWithCoordinator(t, coord.Config{Relay: true}, configure, server, serverAddr, peers[0], peers[1])
			for i := range m {
				wait := time.NewTimer(10 * time.Second)
				defer wait.Stop()
				for len(m[i].node.Reachable()) == 0 {
					select {
					case <-s.ctx.Done():
						t.Fatal("transport stopped")
					case <-wait.C:
						t.Fatal("no server path")
					case <-time.After(10 * time.Millisecond):
					}
				}
				st := m[i].node.Status()
				if !st.Connected || st.IP != m[i].ip || len(st.Peers) != 1 || st.Peers[0].Key != s.peers[1-i].key || st.Peers[0].RelayKind != "server" || len(st.Peers[0].Public) != 0 {
					t.Fatal("missing registered server path")
				}
			}
			ready := time.Since(start)
			for i := range m {
				b := udp(m[i].ip, m[1-i].ip, "private-"+name)
				m[i].fromOS <- b
				select {
				case got := <-m[1-i].toOS:
					if !bytes.Equal(got, b) {
						t.Fatal("payload mismatch")
					}
				case <-time.After(10 * time.Second):
					t.Fatal("missing application data")
				}
			}
			s.budget.mu.Lock()
			defer s.budget.mu.Unlock()
			t.Logf("transport=private-https reason=fixture-no-udp ready=%v reciprocal=%v TLS written up/down=%v reserved=%d", ready, time.Since(start), s.budget.written, s.budget.used)
			if s.budget.written[0] <= 0 || s.budget.written[1] <= 0 || s.budget.used > labTotal {
				t.Fatal("invalid accounting")
			}
		})
	}
}
