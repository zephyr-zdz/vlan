// Package netcheck finds out how this machine is connected to the internet, which
// decides whether direct connections to other devices are possible.
package netcheck

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zephyr-zdz/vlan/internal/stun"
	"github.com/zephyr-zdz/vlan/internal/underlay"
	"github.com/zephyr-zdz/vlan/internal/upnp"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// NAT says how a NAT chooses the public port of a socket.
type NAT string

const (
	NATUnknown NAT = ""
	NATNone    NAT = "none"
	NATEasy    NAT = "easy" // the same port for all destinations
	NATHard    NAT = "hard" // another one for each destination, also called symmetric
)

// Report is what Run found out. What is missing could not be found out.
type Report struct {
	IPv4 netip.Addr `json:"ipv4,omitzero"`
	IPv6 netip.Addr `json:"ipv6,omitzero"`
	NAT  NAT        `json:"nat,omitempty"` // for IPv4
	// Country has two letters, DataCenter is the code of the nearest airport to the data
	// center of Cloudflare that answered.
	Country    string `json:"country,omitempty"`
	DataCenter string `json:"data_center,omitempty"`
	// Router is the router that offers to open ports with UPnP, if any.
	Router *Router `json:"upnp_router,omitempty"`
	// Proxy is the interface of a VPN or proxy that takes all traffic, and Bypass the
	// physical one that the checks used instead.
	Proxy  string `json:"proxy,omitempty"`
	Bypass string `json:"bypass,omitempty"`
}

// Router is a router with UPnP.
type Router struct {
	Name string `json:"name"`
	// External is its address towards the internet. If the internet sees another one,
	// there is a second NAT behind the router.
	External netip.Addr `json:"external,omitzero"`
}

// The two servers need different addresses, so that a hard NAT shows. Both belong to
// the operator that also answers traceURL.
var stunServers = []string{"stun.cloudflare.com:3478", "turn.cloudflare.com:3478"}

const (
	traceHost = "www.cloudflare.com"
	timeout   = 5 * time.Second
	maxReply  = 1 << 18
)

// Run makes all checks. It takes up to five seconds.
func Run(ctx context.Context) Report {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	way := underlay.Find()
	r := Report{Proxy: way.Proxy, Bypass: way.Bypass}
	var group sync.WaitGroup
	group.Go(func() { r.IPv4, r.NAT = checkIPv4(ctx, resolve(ctx, way, "ip4", stunServers), way.Bypass) })
	group.Go(func() { r.IPv6 = checkIPv6(ctx, resolve(ctx, way, "ip6", stunServers), way.Bypass) })
	group.Go(func() { r.Country, r.DataCenter, _ = trace(ctx, client(way), traceHost) })
	group.Go(func() { r.Router = findRouter(ctx) })
	group.Wait()
	return r
}

func findRouter(ctx context.Context) *Router {
	found := upnp.Find(ctx)
	if found == nil {
		return nil
	}
	ip, _ := found.External(ctx) // stays invalid if the router does not tell it
	return &Router{Name: found.Name, External: ip}
}

func resolve(ctx context.Context, way underlay.Way, network string, servers []string) []netip.AddrPort {
	var addrs []netip.AddrPort
	for _, server := range servers {
		host, port, _ := net.SplitHostPort(server)
		number, _ := net.LookupPort("udp", port)
		if ips, err := way.Lookup(ctx, network, host); err == nil {
			addrs = append(addrs, netip.AddrPortFrom(ips[0].Unmap(), uint16(number)))
		}
	}
	return addrs
}

func checkIPv4(ctx context.Context, servers []netip.AddrPort, bypass string) (netip.Addr, NAT) {
	seen, port := ask(ctx, "udp4", servers, bypass)
	if len(seen) == 0 {
		return netip.Addr{}, NATUnknown
	}
	ip := seen[0].Addr()
	switch {
	case isLocal(ip) && seen[0].Port() == port:
		return ip, NATNone
	case len(seen) < 2:
		return ip, NATUnknown
	case seen[0] == seen[1]:
		return ip, NATEasy
	}
	return ip, NATHard
}

func checkIPv6(ctx context.Context, servers []netip.AddrPort, bypass string) netip.Addr {
	if seen, _ := ask(ctx, "udp6", servers, bypass); len(seen) > 0 {
		return seen[0].Addr()
	}
	return netip.Addr{}
}

// ask returns the public endpoints of one socket as seen by the servers that answer, and
// its local port. The socket uses the interface bypass, or any if that is empty.
func ask(ctx context.Context, network string, servers []netip.AddrPort, bypass string) ([]netip.AddrPort, uint16) {
	if len(servers) == 0 {
		return nil, 0
	}
	conn, err := net.ListenUDP(network, nil)
	if err != nil {
		return nil, 0
	}
	defer conn.Close()
	if bypass != "" && underlay.Bind(conn, bypass) != nil {
		return nil, 0
	}
	seen := map[netip.AddrPort]netip.AddrPort{}
	requests := map[stun.ID]netip.AddrPort{}
	buf := make([]byte, 2048)
	for range 3 { // packets can get lost
		for _, server := range servers {
			if _, answered := seen[server]; !answered {
				id, packet := stun.Request()
				requests[id] = server
				conn.WriteToUDPAddrPort(packet, server) // a failure shows as no answer
			}
		}
		conn.SetReadDeadline(soon(ctx, time.Second))
		for len(seen) < len(servers) {
			size, src, err := conn.ReadFromUDPAddrPort(buf)
			if err != nil {
				break
			}
			id, public, ok := stun.Answer(buf[:size])
			if server := wire.Normalize(src); ok && requests[id] == server && server.IsValid() {
				seen[server] = public
			}
		}
	}
	var list []netip.AddrPort
	for _, server := range servers {
		if public, ok := seen[server]; ok {
			list = append(list, public)
		}
	}
	return list, conn.LocalAddr().(*net.UDPAddr).AddrPort().Port()
}

// soon returns the time after d, or the end of the context if that comes first.
func soon(ctx context.Context, d time.Duration) time.Time {
	at := time.Now().Add(d)
	if end, ok := ctx.Deadline(); ok && end.Before(at) {
		return end
	}
	return at
}

func isLocal(ip netip.Addr) bool {
	addrs, _ := net.InterfaceAddrs()
	return slices.ContainsFunc(addrs, func(a net.Addr) bool {
		prefix, err := netip.ParsePrefix(a.String())
		return err == nil && prefix.Addr().Unmap() == ip
	})
}

var (
	country    = regexp.MustCompile(`^[A-Z]{2}$`)
	dataCenter = regexp.MustCompile(`^[A-Z]{3}$`)
)

// Trace asks a host behind Cloudflare in which country this machine seems to be, and
// which data center answers.
func Trace(ctx context.Context, host string) (in, center string, err error) {
	return trace(ctx, &http.Client{CheckRedirect: noRedirect}, host)
}

// client returns a client that goes past a VPN or proxy.
func client(way underlay.Way) *http.Client {
	c := &http.Client{CheckRedirect: noRedirect}
	if way.Bypass == "" {
		return c
	}
	c.Transport = &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			ips, err := way.Lookup(ctx, "ip4", host)
			if err != nil {
				return nil, err
			}
			return underlay.Dialer(way.Bypass).DialContext(ctx, network, net.JoinHostPort(ips[0].Unmap().String(), port))
		},
	}
	return c
}

func trace(ctx context.Context, client *http.Client, host string) (in, center string, err error) {
	text, err := get(ctx, client, "https://"+host+"/cdn-cgi/trace")
	if err != nil {
		return "", "", err
	}
	for line := range strings.Lines(string(text)) {
		switch key, value, _ := strings.Cut(strings.TrimSpace(line), "="); {
		// Cloudflare uses XX for an unknown country and T1 for Tor.
		case key == "loc" && country.MatchString(value) && value != "XX":
			in = value
		case key == "colo" && dataCenter.MatchString(value):
			center = value
		}
	}
	if in == "" {
		return "", center, errors.New("the answer names no country")
	}
	return in, center, nil
}

// TraceURL is like Trace, for the host of a URL. Errors contain only the host.
func TraceURL(ctx context.Context, address string) (string, error) {
	u, err := url.Parse(address)
	if err != nil {
		return "", errors.New("invalid URL")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	in, _, err := Trace(ctx, u.Host)
	return in, err
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func get(ctx context.Context, client *http.Client, address string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "vlan")
	return do(client, request)
}

func do(client *http.Client, request *http.Request) ([]byte, error) {
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered with status %d", request.URL.Host, response.StatusCode)
	}
	return io.ReadAll(io.LimitReader(response.Body, maxReply))
}
