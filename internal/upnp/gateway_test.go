package upnp

import (
	"context"
	"encoding/binary"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/simnet"
)

const fixturePort = 4660

// Exactly one LAN, gateway and internal UDP socket per trial. Count
// allocations on the gateway side, before any reply can be lost.
// Different protocols and PCP nonces count separately even on one port.
type allocation struct {
	protocol string
	nonce    [12]byte
}

type trialGateway struct {
	t            *testing.T
	host         *simnet.Host
	scenario     string
	since        time.Time
	live         map[allocation]time.Time
	writes, peak int
	late         func()
	soap         router
}

func gateway(t *testing.T, host *simnet.Host, scenario string) *trialGateway {
	g := &trialGateway{t: t, host: host, scenario: scenario, since: time.Now(), live: make(map[allocation]time.Time)}
	g.soap.external = "8.8.8.8"
	if scenario == "double" {
		g.soap.external = "100.64.0.1"
	}
	g.soap.ports = map[string]string{}
	return g
}

func (g *trialGateway) grant(id allocation, ttl time.Duration) {
	now := time.Now()
	for key, end := range g.live {
		if !now.Before(end) {
			delete(g.live, key)
		}
	}
	g.writes++
	g.live[id] = now.Add(ttl)
	g.peak = max(g.peak, len(g.live))
	if g.peak > 1 {
		g.t.Error("overlapping gateway allocations")
	}
	if g.scenario != "double" && g.scenario != "filtered" {
		g.host.Forward(fixturePort, now.Add(ttl))
	}
}

// Use the real SOAP client and existing router fixture. Router.self
// selects a source via a loopback UDP dial (no datagram).
func (g *trialGateway) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	rec := httptest.NewRecorder()
	g.soap.serve(rec, r)
	if rec.Code == http.StatusOK {
		switch {
		case strings.Contains(r.Header.Get("SOAPAction"), "#AddPortMapping"):
			if g.soap.ports["4660"] != "127.0.0.1:4660" || g.soap.lease != "3600" {
				g.t.Error("unexpected UPnP binding")
			}
			g.grant(allocation{protocol: "upnp"}, lease)
		case strings.Contains(r.Header.Get("SOAPAction"), "#DeletePortMapping"):
			delete(g.live, allocation{protocol: "upnp"})
			g.host.Forward(0, time.Time{})
		}
	}
	return rec.Result(), nil
}

func (g *trialGateway) exchange(_ context.Context, local netip.Addr, to netip.AddrPort, b []byte) ([]byte, error) {
	if local.String() != "192.168.1.2" || to.String() != "192.168.1.1:5351" {
		g.t.Error("wrong simulated gateway")
	}
	ip := netip.MustParseAddr(g.soap.external)
	epoch := uint32(50 + time.Since(g.since)/time.Second)
	const seconds = 4
	var answer []byte
	var id allocation
	switch {
	case len(b) == 60 && b[0] == 2 && b[1] == 1:
		if g.scenario == "unsupported" || g.scenario == "pmp-only" {
			return []byte{0, 129, 0, 1, 0, 0, 0, 0}, nil
		}
		if binary.BigEndian.Uint16(b[40:]) != fixturePort || binary.BigEndian.Uint32(b[4:]) != 3600 {
			g.t.Error("unexpected PCP binding")
		}
		id = allocation{"pcp", [12]byte(b[24:])}
		if g.scenario == "restart" && g.writes == 2 {
			clear(g.live)
			epoch = 1
		}
		answer = mapAnswer(b, netip.AddrPortFrom(ip, fixturePort), epoch, seconds)
	case len(b) == 2 && b[0] == 0 && b[1] == 0:
		answer = newPMP().address
		if g.scenario == "unsupported" || g.scenario == "pcp-only" {
			answer[3] = 5
		}
		binary.BigEndian.PutUint32(answer[4:], epoch)
		a := ip.As4()
		copy(answer[8:], a[:])
		return answer, nil
	case len(b) == 12 && b[0] == 0 && b[1] == 1:
		if binary.BigEndian.Uint16(b[4:]) != fixturePort || binary.BigEndian.Uint32(b[8:]) != 3600 {
			g.t.Error("unexpected NAT-PMP binding")
		}
		id.protocol = "nat-pmp"
		answer = newPMP().mapping
		binary.BigEndian.PutUint32(answer[4:], epoch)
		binary.BigEndian.PutUint16(answer[10:], fixturePort)
		binary.BigEndian.PutUint32(answer[12:], seconds)
	default:
		g.t.Error("unexpected gateway request")
		return nil, errPMPReply
	}
	g.grant(id, seconds*time.Second)
	if g.writes == 1 {
		switch g.scenario {
		case "lost":
			return nil, context.DeadlineExceeded
		case "late":
			g.late()
		}
	}
	return answer, nil
}

func (g *trialGateway) start(ctx context.Context, mode string, publish func(netip.AddrPort)) *Keeper {
	log := slog.New(slog.DiscardHandler)
	var k *Keeper
	switch mode {
	case "off":
		return nil
	case "upnp":
		k = &Keeper{Port: fixturePort, Opened: publish, Log: log,
			Local: func() []netip.AddrPort { return []netip.AddrPort{netip.MustParseAddrPort("192.168.1.2:4660")} },
			find: func(context.Context) *Router {
				if g.scenario == "pmp-only" || g.scenario == "pcp-only" || g.scenario == "unsupported" {
					return nil
				}
				return &Router{service: servicePrefix + "WANIPConnection:1", control: "http://127.0.0.1/control", client: &http.Client{Transport: g}}
			}}
	default:
		var err error
		k, err = NewLeaseKeeper(fixturePort, false, strings.Split(mode, ","), testLAN, publish, log)
		if err != nil {
			g.t.Fatal(err)
		}
		k.owner.pcp.exchange, k.owner.pmp.exchange = g.exchange, g.exchange
		g.late = k.Moved
	}
	go k.Run(ctx)
	synctest.Wait()
	return k
}

func TestTrialLeaseLifecycle(t *testing.T) {
	for _, scenario := range []string{"restart", "lost", "late"} {
		for _, order := range []string{"pcp,nat-pmp", "nat-pmp,pcp"} {
			if scenario == "restart" && order != "pcp,nat-pmp" {
				continue
			}
			t.Run(scenario+"/"+order, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					var sim simnet.Network
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					g := gateway(t, sim.Host("8.8.8.8", simnet.Symmetric), scenario)
					var events []netip.AddrPort
					k := g.start(ctx, order, func(a netip.AddrPort) { events = append(events, a) })
					tick := func(d time.Duration) { time.Sleep(d); synctest.Wait() }
					wait := lease
					if scenario == "restart" {
						tick(2 * time.Second)
						if g.writes != 2 || len(events) != 1 || time.Until(k.LeaseStatus().Expires) != 4*time.Second {
							t.Fatal("short grant not renewed")
						}
						tick(2 * time.Second)
						if g.writes != 3 || len(events) != 2 || events[1].IsValid() {
							t.Fatal("epoch reset did not withdraw")
						}
						wait = 4 * time.Second
					} else if g.writes != 1 || len(events) != 0 {
						t.Fatal("uncertain allocation published")
					}
					before := g.writes
					tick(wait - time.Millisecond)
					if g.writes != before || k.LeaseStatus().Protocol != "" {
						t.Fatal("early reuse")
					}
					tick(time.Millisecond)
					names := strings.Split(order, ",")
					want := names[1]
					if scenario == "late" {
						want = names[0]
					}
					if g.peak != 1 || g.writes != before+1 || k.LeaseStatus().Protocol != want || events[len(events)-1].Port() != fixturePort {
						t.Fatal("wrong replacement", k.LeaseStatus())
					}
				})
			})
		}
	}
}
