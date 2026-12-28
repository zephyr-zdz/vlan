package node_test

import (
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/simnet"
)

var (
	server4 = netip.MustParseAddrPort("203.0.113.1:1000")
	server6 = netip.MustParseAddrPort("[2001:db8::1]:1000")
)

// dual is the socket of a server with two addresses. It answers from the address that it
// was asked at.
type dual struct {
	hosts  [2]*simnet.Host
	in     chan arrival
	closed chan struct{}
	once   sync.Once

	mu  sync.Mutex
	via map[netip.AddrPort]*simnet.Host
}

type arrival struct {
	data []byte
	from netip.AddrPort
	err  error
}

func newDual(network *simnet.Network) *dual {
	return dualAt(network, server4.Addr(), server6.Addr())
}

func dualAt(network *simnet.Network, v4, v6 netip.Addr) *dual {
	d := &dual{in: make(chan arrival), closed: make(chan struct{}), via: map[netip.AddrPort]*simnet.Host{}}
	for i, addr := range []netip.Addr{v4, v6} {
		h := network.Host(addr.String(), simnet.Open)
		d.hosts[i] = h
		go func() {
			for {
				buf := make([]byte, 2048)
				n, from, err := h.ReadFromUDPAddrPort(buf)
				if err == nil {
					d.mu.Lock()
					d.via[from] = h
					d.mu.Unlock()
				}
				select {
				case d.in <- arrival{buf[:n], from, err}:
				case <-d.closed:
				}
				if err != nil {
					return
				}
			}
		}()
	}
	return d
}

func (d *dual) ReadFromUDPAddrPort(buf []byte) (int, netip.AddrPort, error) {
	select {
	case a := <-d.in:
		return copy(buf, a.data), a.from, a.err
	case <-d.closed:
		return 0, netip.AddrPort{}, net.ErrClosed
	}
}

func (d *dual) WriteToUDPAddrPort(data []byte, to netip.AddrPort) (int, error) {
	d.mu.Lock()
	h := d.via[to]
	d.mu.Unlock()
	return h.WriteToUDPAddrPort(data, to)
}

func (d *dual) SetReadDeadline(at time.Time) error {
	return errors.Join(d.hosts[0].SetReadDeadline(at), d.hosts[1].SetReadDeadline(at))
}

func (d *dual) Close() error {
	d.once.Do(func() { close(d.closed) })
	return errors.Join(d.hosts[0].Close(), d.hosts[1].Close())
}

type dualClient struct{ *dual }

func (d dualClient) WriteToUDPAddrPort(data []byte, to netip.AddrPort) (int, error) {
	if to.Addr().Is6() {
		return d.hosts[1].WriteToUDPAddrPort(data, to)
	}
	return d.hosts[0].WriteToUDPAddrPort(data, to)
}

// The working registration can arrive first or last. Both nodes need a return path.
func TestRelayWithOneWayIPv4(t *testing.T) {
	for _, first := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			var network simnet.Network
			v6 := netip.MustParseAddr("2001:db8::2")
			network.SetLatency(func(from, to netip.Addr) time.Duration {
				if (from.Is6() || to.Is6()) == first {
					return 50 * time.Millisecond
				}
				return 10 * time.Millisecond
			})
			network.SetDrop(func(from, to netip.AddrPort) bool {
				if from == server4 && to.Addr() == hostB || from.Addr() == hostA && to == server6 {
					return true
				}
				return from != server4 && to != server4 && from != server6 && to != server6
			})
			var arrived atomic.Bool
			nodes := startWith(t, options{
				serverRelays: true,
				resolve:      func() []netip.AddrPort { return []netip.AddrPort{server4, server6} },
				onTunnel: func(i int, _ []byte, _ node.Source) {
					if i == 1 {
						arrived.Store(true)
					}
				},
			}, newDual(&network), server4, network.Host(hostA.String(), simnet.Open), dualClient{dualAt(&network, hostB, v6)})
			time.Sleep(8 * time.Second)
			wantPath(t, nodes[0], node.PathRelay)
			nodes[0].SendTunnel(path(t, nodes[0], "n1").Key, [][]byte{append([]byte{4}, make([]byte, 40)...)})
			time.Sleep(time.Second)
			if !arrived.Load() {
				t.Errorf("IPv4 first %v: the server did not forward over the working return path", first)
			}
		})
	}
}

// Two devices reach each other only through the server, one of whose addresses may not
// work.
func TestRelayOverWorkingServerAddress(t *testing.T) {
	without := func(dead ...netip.AddrPort) func(from, to netip.AddrPort) bool {
		return func(from, to netip.AddrPort) bool {
			for _, d := range dead {
				if from == d || to == d {
					return true
				}
			}
			return false
		}
	}
	for name, test := range map[string]struct {
		before, after func(from, to netip.AddrPort) bool
		only4         bool
	}{
		"both work":        {},
		"only IPv6 works":  {before: without(server4), after: without(server4)},
		"only IPv4 works":  {before: without(server6), after: without(server6)},
		"only IPv4 exists": {only4: true},
		"IPv4 fails":       {after: without(server4)},
		"IPv6 fails":       {after: without(server6)},
		"IPv4 to IPv6":     {before: without(server6), after: without(server4)},
		"IPv6 to IPv4":     {before: without(server4), after: without(server6)},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var network simnet.Network
				network.SetDrop(test.before)
				var received atomic.Uint32
				nodes := startWith(t, options{
					serverRelays: true,
					onTunnel: func(i int, message []byte, _ node.Source) {
						if i == 1 {
							received.Store(binary.BigEndian.Uint32(message[4:]))
						}
					},
					resolve: func() []netip.AddrPort {
						if test.only4 {
							return []netip.AddrPort{server4}
						}
						return []netip.AddrPort{server4, server6}
					},
				}, newDual(&network), server4, network.Host("198.51.100.1", simnet.Symmetric), network.Host("198.51.100.2", simnet.Symmetric))
				sent := uint32(0)
				wantPayload := func(within time.Duration) {
					t.Helper()
					first, began := sent+1, time.Now()
					for received.Load() < first {
						if time.Since(began) > within {
							t.Fatalf("nothing arrived within %v; %+v", within, nodes[0].Status())
						}
						if peers := nodes[0].Status().Peers; len(peers) == 1 {
							sent++
							message := make([]byte, 64)
							message[0] = 4 // WireGuard data
							binary.BigEndian.PutUint32(message[4:], sent)
							nodes[0].SendTunnel(peers[0].Key, [][]byte{message})
						}
						time.Sleep(50 * time.Millisecond)
					}
					t.Logf("the first message arrived after %v", time.Since(began))
				}
				wantPayload(10 * time.Second)
				wantPath(t, nodes[0], node.PathRelay)
				time.Sleep(time.Minute)
				network.SetDrop(test.after)
				time.Sleep(time.Millisecond) // for what is on its way
				wantPayload(10 * time.Second)
				time.Sleep(5 * time.Minute)
				wantPath(t, nodes[0], node.PathRelay)
				wantPayload(time.Second)
			})
		})
	}
}

// The server gets another address, as after a move to another provider.
func TestRelayAfterServerMoves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var network simnet.Network
		var moved atomic.Bool
		gone := func(addr netip.AddrPort) func(from, to netip.AddrPort) bool {
			return func(from, to netip.AddrPort) bool { return from == addr || to == addr }
		}
		network.SetDrop(gone(server6))
		nodes := startWith(t, options{serverRelays: true, resolve: func() []netip.AddrPort {
			if moved.Load() {
				return []netip.AddrPort{server6}
			}
			return []netip.AddrPort{server4}
		}}, newDual(&network), server4, network.Host("198.51.100.1", simnet.Symmetric), network.Host("198.51.100.2", simnet.Symmetric))
		time.Sleep(10 * time.Second)
		wantPath(t, nodes[0], node.PathRelay)
		network.SetDrop(gone(server4))
		moved.Store(true)
		time.Sleep(3 * time.Minute)
		wantPath(t, nodes[0], node.PathRelay)
	})
}

// TestMovedResolvesAgain gives a node an address of the server that does not work, like one
// that a proxy made up, and the right one only after the node has moved.
func TestMovedResolvesAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var network simnet.Network
		var right atomic.Bool
		nodes := startWith(t, options{resolve: func() []netip.AddrPort {
			if right.Load() {
				return []netip.AddrPort{server4}
			}
			return []netip.AddrPort{netip.MustParseAddrPort("198.18.0.7:1000")}
		}}, network.Host(server4.Addr().String(), simnet.Open), server4, network.Host("198.51.100.1", simnet.PortRestricted))
		time.Sleep(5 * time.Second)
		right.Store(true)
		time.Sleep(5 * time.Second)
		if nodes[0].Status().Connected {
			t.Fatal("looked the server up without a reason")
		}
		nodes[0].Moved()
		time.Sleep(time.Second)
		if !nodes[0].Status().Connected {
			t.Error("still uses the address from before")
		}
	})
}

// A slow refresh must not stall probes or relay selection on the existing network.
func TestFailoverDuringLookup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var network simnet.Network
		var block atomic.Bool
		started := make(chan struct{}, 1)
		release := make(chan struct{})
		defer close(release)
		nodes := startWith(t, options{serverRelays: true, resolve: func() []netip.AddrPort {
			if block.Load() {
				started <- struct{}{}
				<-release
			}
			return []netip.AddrPort{serverAddr}
		}}, network.Host("203.0.113.1", simnet.Open), serverAddr,
			network.Host("198.51.100.1", simnet.PortRestricted), network.Host("198.51.100.2", simnet.PortRestricted))
		time.Sleep(30 * time.Second)
		wantPath(t, nodes[0], node.PathDirect)
		block.Store(true)
		nodes[0].Moved()
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("server lookup did not start")
		}
		network.SetDrop(func(from, to netip.AddrPort) bool { return from != serverAddr && to != serverAddr })
		time.Sleep(4 * time.Second)
		wantPath(t, nodes[0], node.PathRelay)
	})
}

// Only the newer IPv6 list can be reported if its reply wins the race.
func TestReceiptDualStackReordering(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var network simnet.Network
		var v4, v6 atomic.Int32
		network.SetLatency(func(from, to netip.Addr) time.Duration {
			if from == server4.Addr() {
				return 500 * time.Millisecond
			}
			return 10 * time.Millisecond
		})
		network.SetDrop(func(from, to netip.AddrPort) bool {
			switch to {
			case server4:
				v4.Add(1)
			case server6:
				v6.Add(1)
			}
			return false
		})
		client := dualClient{dualAt(&network, hostA, netip.MustParseAddr("2001:db8::2"))}
		nodes := startWith(t, options{resolve: func() []netip.AddrPort { return []netip.AddrPort{server4, server6} }}, newDual(&network), server4, client)
		time.Sleep(time.Second)
		if !nodes[0].Status().Connected || v4.Load() != 1 || v6.Load() != 2 {
			t.Fatalf("want one registration per path and one IPv6 report, got %d/%d", v4.Load(), v6.Load())
		}
	})
}
