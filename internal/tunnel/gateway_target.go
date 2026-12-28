package tunnel

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/zephyr-zdz/vlan/internal/pipe"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// fixedTarget is internal only. The caller supplies the explicit overlay,
// which run also checks against each grant. No client bytes enter the dial.
func fixedTarget(network netip.Prefix, address string, dial func(context.Context, string, string) (net.Conn, error)) (gatewayHandler, error) {
	target, err := netip.ParseAddrPort(address)
	ip := target.Addr()
	if err != nil || wire.CheckNetwork(network) != nil || !ip.Is4() || !ip.IsPrivate() ||
		target.Port() == 0 || network.Contains(ip) || target.String() != address {
		return gatewayHandler{}, errors.New("expected a fixed RFC1918 IPv4 address and port outside the virtual network")
	}
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	return gatewayHandler{
		network: network,
		prepare: func(ctx context.Context, _ wire.Key) (net.Conn, error) {
			c, err := dial(ctx, "tcp4", target.String())
			// Guard against a dial that loops back to its own interface.
			// This check precedes payload transfer, not the TCP handshake.
			if err == nil && c != nil {
				if local, ok := c.LocalAddr().(*net.TCPAddr); ok && local.AddrPort().Addr().Unmap() == ip {
					return c, errors.New("gateway target matches the local interface")
				}
			}
			return c, err
		},
		serve: func(_ context.Context, _ wire.Key, front, back *guardedConn) {
			if back != nil {
				// handle owns cancellation and joins both closes. The wrappers
				// expose neither ReaderFrom nor WriterTo, so neither copy can
				// bypass authorization checks or use a socket fast path.
				_ = pipe.Join(context.Background(), front, back)
			}
		},
	}, nil
}

func closeOnCancel(ctx context.Context, c net.Conn) func() {
	closed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { c.Close(); close(closed) })
	return func() {
		if stop() {
			c.Close()
		} else {
			<-closed
		}
	}
}

const gatewayIdle = 30 * time.Second

type gatewaySession struct {
	guard       *memberGuard
	front, back net.Conn
	mu          sync.Mutex
	until       time.Time
}

// Both directions share an idle deadline. A continuous download can
// keep an otherwise silent request side open. Never revive an idle pair.
func (s *gatewaySession) touch() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if !s.until.IsZero() && !now.Before(s.until) {
		return net.ErrClosed
	}
	s.until = now.Add(gatewayIdle)
	if err := s.front.SetDeadline(s.until); err != nil {
		return err
	}
	if s.back != nil {
		return s.back.SetDeadline(s.until)
	}
	return nil
}

type guardedConn struct {
	net.Conn
	session *gatewaySession
}

func (c guardedConn) Read(b []byte) (int, error) {
	if !c.session.guard.valid() {
		return 0, net.ErrClosed
	}
	n, err := c.Conn.Read(b)
	if !c.session.guard.valid() {
		return 0, net.ErrClosed
	}
	if n > 0 {
		if e := c.session.touch(); e != nil {
			return 0, e
		}
	}
	return n, err
}

func (c guardedConn) Write(b []byte) (int, error) {
	if !c.session.guard.valid() {
		return 0, net.ErrClosed
	}
	n, err := c.Conn.Write(b)
	if n > 0 && err == nil {
		err = c.session.touch()
	}
	return n, err
}

func (c guardedConn) CloseWrite() error {
	if !c.session.guard.valid() {
		return net.ErrClosed
	}
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return c.Close()
}
