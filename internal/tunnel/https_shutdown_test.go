package tunnel

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// Force a gap between participants seeing cancellation. No DATA or TLS
// timing is needed to exercise the cold fixture's blocked reads.
func TestPrivateHTTPSShutdown(t *testing.T) {
	privateExperiment(t)
	for _, first := range []string{"server", "peer", "early-close", "withdraw"} {
		t.Run(first, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newLab(t.Context())
				defer s.shutdown()
				server, peers := s.coldEndpoints()
				log := slog.New(slog.DiscardHandler)
				id := func() *wire.Identity {
					k, err := wire.NewIdentity()
					if err != nil {
						t.Fatal("identity setup")
					}
					return k
				}
				key := id()
				srv, err := coord.New(key, coord.Config{Network: network}, log)
				if err != nil {
					t.Fatal("server setup")
				}
				var stops [3]context.CancelFunc
				var results [3]chan error
				for i := range results {
					ctx, stop := context.WithCancel(t.Context())
					defer stop()
					stops[i] = stop
					results[i] = make(chan error, 1)
					if i == 2 {
						go func() { results[i] <- srv.Serve(ctx, server) }()
						continue
					}
					n, err := node.New(node.Config{Identity: id(), ServerKey: key.Public(), Log: log,
						Resolve:        func(context.Context) ([]netip.AddrPort, error) { return []netip.AddrPort{serverAddr}, nil },
						LocalEndpoints: func(netip.Prefix) []netip.AddrPort { return nil }})
					if err != nil {
						t.Fatal("node setup")
					}
					go func() { results[i] <- n.Run(ctx, peers[i]) }()
				}
				synctest.Wait()
				check := func(i int, closed bool) {
					select {
					case err := <-results[i]:
						if closed && !errors.Is(err, net.ErrClosed) || !closed && err != nil {
							t.Errorf("participant %d: want closed=%t, got type %T closed=%t", i, closed, err, errors.Is(err, net.ErrClosed))
						}
					case <-time.After(time.Second):
						t.Fatal("shutdown stuck")
					}
				}
				if first == "withdraw" {
					s.peers[0].Close()
					for i := range results {
						check(i, true)
					}
					return
				}
				leader := 0
				if first == "server" {
					leader = 2
				}
				if first == "early-close" {
					// An unexpected endpoint close must fail its live owner.
					peers[leader].Close()
					check(leader, true)
				} else {
					stops[leader]()
					check(leader, false)
				}
				synctest.Wait()
				if s.ctx.Err() != nil {
					t.Error("participant revoked shared session")
				}
				for i := range results {
					if i == leader {
						continue
					}
					if len(results[i]) != 0 {
						t.Errorf("participant %d stopped early", i)
					}
					stops[i]()
					check(i, false)
				}
			})
		})
	}
}
