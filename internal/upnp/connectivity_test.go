package upnp

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/simnet"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

type trialResult struct {
	direct       time.Duration
	relayed      bool
	writes, peak int
	protocol     string
}

// SendTunnel carries opaque payloads. Use a tunnel discriminator and a
// peer-sealed test message instead of a WireGuard device (whose finalizers
// cannot run in synctest). Require authentication at both receiving nodes.
func connectivity(t *testing.T, scenario, mode string, seed uint64, first int) trialResult {
	var result trialResult
	synctest.Test(t, func(t *testing.T) {
		var sim simnet.Network
		delay := time.Duration(5+rand.New(rand.NewPCG(seed, 35)).IntN(16)) * time.Millisecond
		// Serialize simultaneous arrivals at each receiver in send order.
		last := map[netip.Addr]time.Time{}
		sim.SetLatency(func(_ netip.Addr, to netip.Addr) time.Duration {
			at := time.Now().Add(delay)
			if !at.After(last[to]) {
				at = last[to].Add(time.Microsecond)
			}
			last[to] = at
			return time.Until(at)
		})
		server := netip.MustParseAddrPort("203.0.113.1:1000")
		serverConn := sim.Host(server.Addr().String(), simnet.Open)
		a, b := simnet.Symmetric, simnet.Symmetric
		if scenario == "punch" {
			a = simnet.PortRestricted
		}
		if scenario == "punch" || scenario == "mixed" {
			b = simnet.PortRestricted
		}
		hosts := [2]*simnet.Host{sim.Host("8.8.8.8", a), sim.Host("198.51.100.2", b)}
		g := gateway(t, hosts[0], scenario)
		identity := func() *wire.Identity {
			id, err := wire.NewIdentity()
			if err != nil {
				t.Fatal(err)
			}
			return id
		}
		log := slog.New(slog.DiscardHandler)
		root := identity()
		ids := [2]*wire.Identity{identity(), identity()}
		var members []coord.NodeConfig
		for i, id := range ids {
			members = append(members, coord.NodeConfig{Name: fmt.Sprintf("n%d", i), PublicKey: id.Public(), IP: netip.AddrFrom4([4]byte{10, 77, 0, byte(i + 2)})})
		}
		s, err := coord.New(root, coord.Config{Network: netip.MustParsePrefix("10.77.0.0/24"), Nodes: members, Relay: scenario == "filtered"}, log)
		if err != nil {
			t.Fatal(err)
		}
		var peers [2]*node.Node
		var channels [2]*wire.Channel
		var direct, relay [2]time.Time
		var payload [2]string
		for i := range peers {
			payload[i] = fmt.Sprintf("fixture-%d-direction-%d", seed, i)
		}
		for i := range peers {
			channels[i], err = ids[i].Channel(ids[1-i].Public())
			if err != nil {
				t.Fatal(err)
			}
			peers[i], err = node.New(node.Config{Identity: ids[i], ServerKey: root.Public(), Log: log,
				LocalEndpoints: func(netip.Prefix) []netip.AddrPort { return nil },
				Resolve:        func(context.Context) ([]netip.AddrPort, error) { return []netip.AddrPort{server}, nil },
				OnTunnel: func(packet []byte, from node.Source) {
					if !wire.IsTunnel(packet) {
						t.Error("unexpected frame")
						return
					}
					typ, body, err := channels[i].Open(packet[4:])
					if err != nil || typ != wire.TypePing || string(body) != payload[1-i] {
						t.Error("peer authentication or payload mismatch")
						return
					}
					if from.Addr.IsValid() && from.Origin == (wire.Key{}) {
						if direct[i].IsZero() {
							direct[i] = time.Now()
						}
					} else if from.Origin == ids[1-i].Public() {
						relay[i] = time.Now()
					}
				},
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 3)
		go func() { done <- s.Serve(ctx, serverConn) }()
		start := time.Now()
		// Stagger registration to avoid ordering two arrivals at one instant.
		for offset := range 2 {
			i := first ^ offset
			if offset == 1 {
				synctest.Wait()
				time.Sleep(2 * time.Millisecond)
			}
			go func() { done <- peers[i].Run(ctx, hosts[i]) }()
		}
		defer func() {
			cancel()
			for range 3 {
				if err := <-done; err != nil {
					t.Error(err)
				}
			}
		}()
		synctest.Wait()
		// The first registrations are already in flight when mapping starts.
		time.Sleep(time.Millisecond)
		k := g.start(ctx, mode, peers[0].SetMapped)
		if k != nil {
			result.protocol = k.LeaseStatus().Protocol
		}
		for tick := 25 * time.Millisecond; tick <= 5*time.Second; tick += 25 * time.Millisecond {
			time.Sleep(time.Until(start.Add(tick)))
			synctest.Wait()
			if !direct[0].IsZero() && !direct[1].IsZero() {
				result.direct = max(direct[0].Sub(start), direct[1].Sub(start))
				break
			}
			if tick == 5*time.Second {
				break
			}
			for i, p := range peers {
				frame := append([]byte{4, 0, 0, 0}, channels[i].Seal(wire.TypePing, []byte(payload[i]))...)
				p.SendTunnel(ids[1-i].Public(), [][]byte{frame})
			}
		}
		result.relayed = result.direct == 0 && !relay[0].IsZero() && !relay[1].IsZero()
		result.writes, result.peak = g.writes, g.peak
		for _, p := range peers {
			status := p.Status()
			if !status.Connected || len(status.Peers) != 1 {
				t.Fatal("invalid trial: failed membership")
			}
		}
	})
	return result
}

func TestRouterConnectivity(t *testing.T) {
	for _, mode := range []string{"off", "upnp", "pcp", "nat-pmp", "pcp,nat-pmp", "nat-pmp,pcp"} {
		t.Run(mode, func(t *testing.T) {
			var times []time.Duration
			var relay, failed, peak int
			for _, scenario := range []string{"punch", "mixed", "symmetric", "pcp-only", "pmp-only", "double", "filtered", "unsupported"} {
				for _, seed := range []uint64{1, 2, 3} {
					for first := range 2 {
						r := connectivity(t, scenario, mode, seed, first)
						t.Logf("%s seed=%d first=%d protocol=%q direct=%v relayOnly=%t writes=%d peak=%d", scenario, seed, first, r.protocol, r.direct, r.relayed, r.writes, r.peak)
						want := ""
						for _, p := range strings.Split(mode, ",") {
							if p == "off" || scenario == "double" || scenario == "unsupported" ||
								scenario == "pcp-only" && p != "pcp" || scenario == "pmp-only" && p != "nat-pmp" {
								continue
							}
							want = p
							break
						}
						if r.protocol != want || (r.direct > 0) != (scenario == "punch" || (want != "" && scenario != "filtered")) || r.relayed != (scenario == "filtered") {
							t.Errorf("%s seed=%d first=%d unexpected connectivity", scenario, seed, first)
						}
						// Even an unusable private PCP reply can consume a lease.
						allocated := want != "" || scenario == "double" && strings.Contains(mode, "pcp")
						if r.peak > 1 || (r.peak == 1) != allocated || (r.writes != 0) != allocated {
							t.Error("wrong lease count")
						}
						peak = max(peak, r.peak)
						switch {
						case r.direct > 0:
							times = append(times, r.direct)
						case r.relayed:
							relay++
						default:
							failed++
						}
					}
				}
			}
			slices.Sort(times)
			if len(times) == 0 {
				t.Fatal("no direct samples")
			}
			t.Logf("summary %s direct=%d relayOnly=%d timeout=%d p50=%v p95=%v peak=%d", mode, len(times), relay, failed, times[(len(times)-1)/2], times[(95*len(times)-1)/100], peak)
		})
	}
}
