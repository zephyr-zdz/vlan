package tunnel

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

// One closed lab, two independent pipe connections. No listener, resolver,
// HTTP transport, redirects, client-provided destination or socket fallback.
const (
	labHost  = "coordinator.invalid"
	labURL   = "https://" + labHost + "/exchange"
	labBody  = 2048
	labDepth = 16
	labBurst = 8192
	labTotal = 4 << 20
)

var labDenied = errors.New("private fixture denied")

type labTrust struct {
	roots   *x509.CertPool
	server  tls.Certificate
	clients [2]tls.Certificate
}

func newLabTrust(t *testing.T) *labTrust {
	t.Helper()
	a := &labTrust{roots: x509.NewCertPool()}
	var ca *x509.Certificate
	var signer *ecdsa.PrivateKey
	for i := 0; i < 4; i++ {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		template := &x509.Certificate{SerialNumber: big.NewInt(int64(i + 1)), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(5 * time.Minute), KeyUsage: x509.KeyUsageDigitalSignature}
		switch i {
		case 0:
			template.BasicConstraintsValid, template.IsCA = true, true
			template.KeyUsage = x509.KeyUsageCertSign
			ca, signer = template, k
		case 1:
			template.DNSNames = []string{labHost}
			template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		default:
			template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
		}
		der, err := x509.CreateCertificate(rand.Reader, template, ca, &k.PublicKey, signer)
		if err != nil {
			t.Fatal(err)
		}
		leaf := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}
		switch i {
		case 0:
			ca, err = x509.ParseCertificate(der)
			if err != nil {
				t.Fatal(err)
			}
			a.roots.AddCert(ca)
		case 1:
			a.server = leaf
		default:
			a.clients[i-2] = leaf
		}
	}
	return a
}

func (a *labTrust) client(i int) *tls.Config {
	return &tls.Config{RootCAs: a.roots, ServerName: labHost, Certificates: []tls.Certificate{a.clients[i]}, MinVersion: tls.VersionTLS13}
}

// Charge each pipe writer once, including TLS setup and empty polls.
// Reserve before I/O to enforce a hard aggregate cap even across both peers.
type labBudget struct {
	mu      sync.Mutex
	used    int
	written [2]int
}

type labPipe struct {
	net.Conn
	budget *labBudget
	dir    int
	last   time.Time
	credit float64
}

// Called with the shared budget locked. Refused writes consume no tokens.
func (p *labPipe) reserve(n int, now time.Time) bool {
	if p.last.IsZero() {
		p.credit = labBurst
	}
	p.credit = min(labBurst, p.credit+now.Sub(p.last).Seconds()*65536)
	p.last = now
	if float64(n) > p.credit || n > labTotal-p.budget.used {
		return false
	}
	p.credit -= float64(n)
	p.budget.used += n
	return true
}

func (p *labPipe) Write(b []byte) (int, error) {
	a := p.budget
	a.mu.Lock()
	ok := p.reserve(len(b), time.Now())
	a.mu.Unlock()
	if !ok {
		return 0, labDenied
	}
	n, err := p.Conn.Write(b)
	a.mu.Lock()
	a.written[p.dir] += n
	a.mu.Unlock()
	return n, err
}

type labFrame struct {
	src  netip.AddrPort
	data []byte
}

type labQueue chan labFrame

func (q labQueue) put(src netip.AddrPort, p []byte) error {
	if len(p) == 0 || len(p) > labBody {
		return labDenied
	}
	select {
	case q <- labFrame{src, bytes.Clone(p)}:
		return nil
	default:
		return labDenied
	}
}

// Only the fixture routes these slots. They fail wire.UsableEndpoint,
// including when the coordinator advertises its observations to peers.
func labSlot(i int) netip.AddrPort { return netip.AddrPortFrom(netip.IPv4Unspecified(), uint16(i+1)) }

type labSession struct {
	ctx     context.Context
	revoke  context.CancelFunc
	budget  labBudget
	meter   *sessionMeter
	workers sync.WaitGroup
	server  labQueue
	peers   [2]labPeer
}

type labPeer struct {
	session      *labSession
	key          wire.Key
	up, down, in labQueue
}

func newLab(parent context.Context) *labSession {
	ctx, cancel := context.WithTimeout(parent, 120*time.Second)
	s := &labSession{ctx: ctx, revoke: cancel, server: make(labQueue, labDepth)}
	for i := range s.peers {
		s.peers[i] = labPeer{session: s, up: make(labQueue, labDepth), down: make(labQueue, labDepth), in: make(labQueue, labDepth)}
	}
	return s
}

func (s *labSession) shutdown() {
	s.revoke()
	s.workers.Wait()
}

func (s *labSession) start(a *labTrust, i int, key wire.Key, client *tls.Config) error {
	// Setup is serialized before launching each node. Each slot accepts one
	// exact certificate and one full coordinator-enrolled VLAN identity.
	p := &s.peers[i]
	if s.ctx.Err() != nil || key == (wire.Key{}) || p.key != (wire.Key{}) || key == s.peers[1-i].key {
		return labDenied
	}
	p.key = key
	x, y := net.Pipe()
	c := tls.Client(&labPipe{Conn: x, budget: &s.budget}, client)
	h := tls.Server(&labPipe{Conn: y, budget: &s.budget, dir: 1}, &tls.Config{
		Certificates: []tls.Certificate{a.server}, MinVersion: tls.VersionTLS13, SessionTicketsDisabled: true,
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: a.roots,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if !bytes.Equal(cs.PeerCertificates[0].Raw, a.clients[i].Certificate[0]) {
				return labDenied
			}
			return nil
		},
	})
	// Join the cancellation callback as well as the two HTTP workers.
	s.workers.Add(1)
	context.AfterFunc(s.ctx, func() {
		defer s.workers.Done()
		x.Close()
		y.Close()
	})
	deadline := time.Now().Add(2 * time.Second)
	x.SetDeadline(deadline)
	y.SetDeadline(deadline)
	result := make(chan error, 1)
	go func() {
		err := h.HandshakeContext(s.ctx)
		if err != nil {
			y.Close()
		}
		result <- err
	}()
	err := c.HandshakeContext(s.ctx)
	if err != nil {
		x.Close()
	}
	serverErr := <-result
	if err != nil || serverErr != nil {
		x.Close()
		y.Close()
		s.revoke()
		return errors.Join(err, serverErr)
	}
	s.workers.Go(func() {
		defer s.revoke()
		defer y.Close()
		for s.ctx.Err() == nil {
			h.SetDeadline(time.Now().Add(2 * time.Second))
			if s.exchange(h, i) != nil {
				return
			}
		}
	})
	s.workers.Go(func() {
		defer s.revoke()
		defer x.Close()
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for {
			var data []byte
			select {
			case <-s.ctx.Done():
				return
			case f := <-p.up:
				data = f.data
			case <-ticker.C:
			}
			c.SetDeadline(time.Now().Add(2 * time.Second))
			if p.post(c, data) != nil {
				return
			}
		}
	})
	return nil
}

// Exactly one outstanding request per pipe, no pipelining. Cap the
// entire HTTP message as well as the declared body, including on reads.
func labReader(r io.Reader) *bufio.Reader { return bufio.NewReader(io.LimitReader(r, labBody+1024)) }
func labRead(r io.Reader, n int64) ([]byte, error) {
	if n < 0 || n > labBody {
		return nil, labDenied
	}
	b := make([]byte, n)
	_, err := io.ReadFull(r, b)
	return b, err
}

func (p *labPeer) post(c io.ReadWriter, data []byte) error {
	req, err := http.NewRequestWithContext(p.session.ctx, http.MethodPost, labURL, bytes.NewReader(data))
	if err != nil {
		return err
	}
	if err = p.session.meter.write(c, data, req.Write); err != nil {
		return err
	}
	resp, err := http.ReadResponse(labReader(c), req)
	if err != nil || resp.StatusCode != http.StatusOK || len(resp.TransferEncoding) != 0 {
		return labDenied
	}
	b, err := labRead(resp.Body, resp.ContentLength)
	if err != nil || len(b) == 0 {
		return err
	}
	return p.in.put(serverAddr, b)
}

func (s *labSession) exchange(h io.ReadWriter, i int) error {
	req, err := http.ReadRequest(labReader(h))
	if err != nil || req.Method != http.MethodPost || req.Host != labHost || req.RequestURI != "/exchange" || len(req.TransferEncoding) != 0 {
		return labDenied
	}
	b, err := labRead(req.Body, req.ContentLength)
	if err != nil || s.ctx.Err() != nil {
		return labDenied
	}
	p := &s.peers[i]
	if len(b) > 0 {
		// Claimed sender is only an admission filter. The real coordinator
		// still authenticates both control and relay envelopes.
		key, ok := wire.Sender(b)
		if !ok {
			key, ok = wire.TunnelSender(b)
		}
		if !ok || key != p.key {
			return labDenied
		}
		if err := s.server.put(labSlot(i), b); err != nil {
			return err
		}
	}
	var reply []byte
	select {
	case f := <-p.down:
		reply = f.data
	default:
	}
	resp := http.Response{StatusCode: http.StatusOK, ProtoMajor: 1, ProtoMinor: 1, ContentLength: int64(len(reply)), Body: http.NoBody}
	if len(reply) > 0 {
		resp.Body = io.NopCloser(bytes.NewReader(reply))
	}
	return s.meter.write(h, reply, resp.Write)
}

func (q labQueue) read(ctx context.Context, b []byte) (int, netip.AddrPort, error) {
	select {
	case f := <-q:
		if ctx.Err() == nil && len(b) >= len(f.data) {
			return copy(b, f.data), f.src, nil
		}
	case <-ctx.Done():
	}
	return 0, netip.AddrPort{}, net.ErrClosed
}

func (s *labSession) ReadFromUDPAddrPort(b []byte) (int, netip.AddrPort, error) {
	return s.server.read(s.ctx, b)
}
func (s *labSession) WriteToUDPAddrPort(b []byte, to netip.AddrPort) (int, error) {
	if s.ctx.Err() != nil {
		return 0, net.ErrClosed
	}
	for i := range s.peers {
		if to == labSlot(i) {
			if err := s.peers[i].down.put(serverAddr, b); err != nil {
				return 0, err
			}
			return len(b), nil
		}
	}
	return 0, labDenied
}
func (s *labSession) Close() error { s.revoke(); return nil }
func (s *labSession) SetReadDeadline(t time.Time) error {
	if t.After(time.Now()) {
		return labDenied
	}
	return s.Close()
}

func (p *labPeer) ReadFromUDPAddrPort(b []byte) (int, netip.AddrPort, error) {
	return p.in.read(p.session.ctx, b)
}
func (p *labPeer) WriteToUDPAddrPort(b []byte, to netip.AddrPort) (int, error) {
	if p.session.ctx.Err() != nil {
		return 0, net.ErrClosed
	}
	if to != serverAddr {
		return 0, labDenied
	}
	if err := p.up.put(serverAddr, b); err != nil {
		return 0, err
	}
	return len(b), nil
}
func (p *labPeer) Close() error { return p.session.Close() }
