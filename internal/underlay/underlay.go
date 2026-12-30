// Package underlay keeps the packets of a node out of a VPN or proxy that takes all
// traffic of the machine. Such a program hides the port that others see, and may let
// only some packets through, so that direct connections fail. See docs/design.md, section 7.
package underlay

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zephyr-zdz/vlan/internal/node"
)

const (
	checkEvery = 5 * time.Second
	// patience is how long nobody may answer on the physical interface. Some networks can
	// be left only through the VPN.
	patience = 15 * time.Second
	holdFor  = 10 * time.Minute // until the next attempt after that

	lookupTimeout = 2 * time.Second // for each DNS server
)

// probe stands for the internet when looking for its route. Nothing is sent there. Proxies
// leave out the ranges for documentation, so it has to be a real address.
var probe = netip.MustParseAddr("1.1.1.1")

// fakeRange has the addresses that proxies make up as answers to DNS queries.
// They often give their own interface one of them too.
var fakeRange = netip.MustParsePrefix("198.18.0.0/15")

// ProxyAddress tells whether ip is one that only a proxy on this machine uses.
func ProxyAddress(ip netip.Addr) bool { return fakeRange.Contains(ip.Unmap()) }

// Way is how packets leave this machine.
type Way struct {
	// Proxy is the interface of a VPN or proxy that takes all traffic, if there is one.
	Proxy string
	// Bypass is the physical interface that is used instead.
	Bypass string
}

// system is what the operating system has to do. Tests replace it.
type system struct {
	// outgoing returns the interface that packets to an address would take.
	outgoing func(netip.Addr) string
	physical func() string
	bind     func(name string) error // to an interface, or to none if it is empty
	lookup   func(ctx context.Context, network, host string) ([]netip.Addr, error)
	// lookupPast asks the DNS servers of a physical interface through that one.
	lookupPast func(ctx context.Context, name, network, host string) ([]netip.Addr, error)
}

func realSystem(conn syscall.Conn) system {
	return system{
		outgoing: outgoing, physical: physical, lookup: net.DefaultResolver.LookupNetIP, lookupPast: lookupPast,
		bind: func(name string) error { return Bind(conn, name) },
	}
}

// Find returns the way for new sockets that Bind ties to the physical interface.
func Find() Way {
	if !supported {
		return Way{}
	}
	return find(realSystem(nil), nil)
}

func find(s system, servers []netip.Addr) Way {
	var w Way
	local := "" // the interface to a server in a local network
	for _, ip := range append(slices.Clone(servers), probe) {
		name, near := s.outgoing(ip), isInternal(ip) && !fakeRange.Contains(ip)
		if !node.IsTunnel(name) {
			if near {
				local = name
			}
			continue
		}
		if near {
			return Way{} // the server itself is inside this VPN
		}
		if w.Proxy == "" {
			w.Proxy = name
		}
	}
	if w.Proxy != "" {
		w.Bypass = s.physical()
	}
	if local != "" && local != w.Bypass {
		w.Bypass = "" // a bound socket would not reach the server
	}
	return w
}

var carrierNAT = netip.MustParsePrefix("100.64.0.0/10") // also used by Tailscale

func isInternal(ip netip.Addr) bool {
	return !ip.IsGlobalUnicast() || ip.IsPrivate() || carrierNAT.Contains(ip) || fakeRange.Contains(ip)
}

// Lookup is like the method of net.Resolver, but does not trust made-up answers of a proxy.
func (w Way) Lookup(ctx context.Context, network, host string) ([]netip.Addr, error) {
	return w.lookup(ctx, realSystem(nil), network, host)
}

func (w Way) lookup(ctx context.Context, s system, network, host string) ([]netip.Addr, error) {
	if _, literal := netip.ParseAddr(host); literal == nil || w.Bypass == "" {
		return s.lookup(ctx, network, host)
	}
	// The DNS server of the VPN may be silent, which must not use up all the time.
	first, cancel := context.WithTimeout(ctx, lookupTimeout)
	ips, err := s.lookup(first, network, host)
	cancel()
	unmapped := func(ip netip.Addr) bool { return isInternal(ip.Unmap()) }
	if err == nil && !slices.ContainsFunc(ips, unmapped) {
		return ips, nil
	}
	if past, problem := s.lookupPast(ctx, w.Bypass, network, host); problem == nil && len(past) > 0 {
		return past, nil
	}
	if slices.ContainsFunc(ips, func(ip netip.Addr) bool { return fakeRange.Contains(ip.Unmap()) }) {
		return nil, errors.New("the proxy made up the address of " + host + ", and no DNS server past it answers")
	}
	return ips, err // perhaps a name that only the VPN knows
}

// Keeper keeps one socket on the physical interface while a VPN or proxy takes all traffic.
// Otherwise it leaves the socket alone.
type Keeper struct {
	Conn syscall.Conn
	Off  bool // only find out, and change nothing
	// Reached reports whether the server or another device answers.
	Reached func() bool
	// Changed is called when packets take another way.
	Changed func()
	Log     *slog.Logger

	system  system
	since   time.Time // when the present way began
	held    string    // the interface on which nobody answered
	holdEnd time.Time
	problem string // the latest one, to report it only once
	bound   bool   // whether the socket is tied to an interface

	mu      sync.Mutex
	way     Way
	servers []netip.Addr
	learned chan struct{} // receives a value when the servers have changed
}

// Start chooses the way for the first packets. Call it before Run.
func (k *Keeper) Start() {
	k.learned = make(chan struct{}, 1)
	if supported {
		k.system = realSystem(k.Conn)
		k.check(time.Now())
	}
}

// Run follows changes until ctx is cancelled.
func (k *Keeper) Run(ctx context.Context) {
	if !supported {
		<-ctx.Done()
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-k.learned:
		case <-time.After(checkEvery):
		}
		k.check(time.Now())
	}
}

// Way returns the present way.
func (k *Keeper) Way() Way {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.way
}

// Lookup finds the addresses of a host like Way.Lookup.
func (k *Keeper) Lookup(ctx context.Context, network, host string) ([]netip.Addr, error) {
	return k.Way().Lookup(ctx, network, host)
}

// LookupServer is Lookup for the server, whose addresses the Keeper has to know.
func (k *Keeper) LookupServer(ctx context.Context, network, host string) ([]netip.Addr, error) {
	ips, err := k.Lookup(ctx, network, host)
	if err != nil {
		return nil, err
	}
	var servers []netip.Addr
	for _, ip := range ips {
		servers = append(servers, ip.Unmap())
	}
	k.mu.Lock()
	changed := !slices.Equal(servers, k.servers)
	k.servers = servers
	k.mu.Unlock()
	if changed {
		select {
		case k.learned <- struct{}{}:
		default:
		}
	}
	return ips, nil
}

func (k *Keeper) check(now time.Time) {
	k.mu.Lock()
	old, servers := k.way, k.servers
	k.mu.Unlock()
	way := find(k.system, servers)
	if k.Off {
		way.Bypass = ""
	}
	if way.Bypass != k.held {
		k.held = "" // another network, or no proxy any more
	}
	switch {
	case way.Bypass == "":
	case k.held != "" && now.Before(k.holdEnd):
		way.Bypass = ""
	case way.Bypass == old.Bypass && now.Sub(k.since) >= patience && !k.Reached():
		k.Log.Warn("nobody answers past the VPN or proxy, so this node uses it for now", "proxy", way.Proxy, "interface", way.Bypass)
		k.held, k.holdEnd = way.Bypass, now.Add(holdFor)
		way.Bypass = ""
	}
	// Bind again each time, because an interface can come back under the same name.
	if way.Bypass != "" || k.bound {
		problem := ""
		if err := k.system.bind(way.Bypass); err != nil {
			problem, way.Bypass = err.Error(), ""
			if problem != k.problem {
				k.Log.Warn("cannot go past the VPN or proxy", "proxy", way.Proxy, "err", err)
			}
			// The socket may still be tied to the interface before.
			if k.bound && k.system.bind("") == nil {
				k.bound = false
			}
		} else {
			k.bound = way.Bypass != ""
		}
		k.problem = problem
	}
	if way == old {
		return
	}
	if way.Bypass != old.Bypass {
		k.since = now
	}
	k.mu.Lock()
	k.way = way
	k.mu.Unlock()
	switch {
	case way.Bypass != "":
		k.Log.Info("a VPN or proxy takes all traffic; this node goes past it", "proxy", way.Proxy, "interface", way.Bypass)
	case way.Proxy != "":
		k.Log.Warn("a VPN or proxy takes all traffic, also that of this node", "proxy", way.Proxy)
	default:
		k.Log.Info("no VPN or proxy takes all traffic any more")
	}
	if way.Bypass != old.Bypass {
		k.Changed()
	}
}

// outgoing connects a UDP socket, which sends nothing but chooses a route.
func outgoing(to netip.Addr) string {
	conn, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(netip.AddrPortFrom(to, 9)))
	if err != nil {
		return ""
	}
	defer conn.Close()
	from := conn.LocalAddr().(*net.UDPAddr).AddrPort().Addr().Unmap().WithZone("")
	interfaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, i := range interfaces {
		addrs, err := i.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Unmap() == from {
				return i.Name
			}
		}
	}
	return ""
}

// primary returns the physical interface that the system prefers, from the output of
// "scutil --nwi".
func primary(output string) string {
	for line := range strings.Lines(output) {
		names, ok := strings.CutPrefix(strings.TrimSpace(line), "Network interfaces:")
		if !ok {
			continue
		}
		for _, name := range strings.Fields(names) {
			if !node.IsTunnel(name) {
				return name
			}
		}
	}
	return ""
}

// nameservers returns the DNS servers of an interface, from the output of "scutil --dns".
func nameservers(output, name string) []netip.Addr {
	_, scoped, _ := strings.Cut(output, "(for scoped queries)")
	var found, block []netip.Addr
	for line := range strings.Lines(scoped) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), " : ")
		switch key = strings.TrimSpace(key); {
		case strings.HasPrefix(key, "resolver #"):
			block = nil
		case strings.HasPrefix(key, "nameserver["):
			if ip, err := netip.ParseAddr(value); err == nil {
				block = append(block, ip)
			}
		case key == "if_index" && strings.HasSuffix(value, "("+name+")"):
			found = append(found, block...)
		}
	}
	return found
}

// Dialer connects through an interface, or as usual if the name is empty.
func Dialer(name string) *net.Dialer {
	if name == "" {
		return new(net.Dialer)
	}
	return &net.Dialer{Control: func(_, _ string, c syscall.RawConn) error { return bindRaw(c, name) }}
}

// Bind makes a socket use only one interface, or any if the name is empty. It works on a
// socket in use, which keeps its port.
func Bind(conn syscall.Conn, name string) error {
	c, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	return bindRaw(c, name)
}

func lookupPast(ctx context.Context, name, network, host string) ([]netip.Addr, error) {
	err := errors.New("the interface " + name + " has no DNS server")
	for _, server := range serversOf(ctx, name) {
		resolver := net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return Dialer(name).DialContext(ctx, network, netip.AddrPortFrom(server, 53).String())
		}}
		attempt, cancel := context.WithTimeout(ctx, lookupTimeout)
		var ips []netip.Addr
		ips, err = resolver.LookupNetIP(attempt, network, strings.TrimSuffix(host, ".")+".") // no search domains
		cancel()
		if err == nil {
			return ips, nil
		}
	}
	return nil, err
}
