package node

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/zephyr-zdz/vlan/internal/mailbox"
)

// What follows is only for people who look at the status. Nothing depends on it.

const (
	locateCheck = 10 * time.Second // whether the public address is another one
	locateRetry = 10 * time.Minute
)

// locateLoop finds out the country of this node, again whenever its public address
// changes. It asks the host of the mailbox, so that nobody else hears of the node.
func (n *Node) locateLoop(ctx context.Context) {
	if n.cfg.Locate == nil {
		return
	}
	var from [2]netip.Prefix // where the node was at the last answer
	var failedAt time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(locateCheck):
		}
		now := time.Now()
		n.mu.Lock()
		at, url, ready := place(n.observed), n.self.Mailbox, n.connected(now)
		generation := n.generation
		n.mu.Unlock()
		if !ready || at == [2]netip.Prefix{} || at == from || mailbox.Check(url) != nil || !failedAt.IsZero() && now.Sub(failedAt) < locateRetry {
			continue
		}
		country, err := n.cfg.Locate(ctx, url)
		n.mu.Lock()
		if n.generation != generation {
			n.mu.Unlock()
			continue
		}
		if err != nil {
			n.mu.Unlock()
			n.cfg.Log.Debug("cannot find out the country", "err", err)
			failedAt = now
			continue
		}
		from, failedAt = at, time.Time{}
		n.country = country
		n.mu.Unlock()
	}
}

// place leaves out the part of IPv6 addresses that changes within a network.
func place(observed [2]netip.AddrPort) [2]netip.Prefix {
	var at [2]netip.Prefix
	for i, bits := range []int{32, 48} {
		at[i], _ = observed[i].Addr().Prefix(bits) // stays zero without an address
	}
	return at
}

// harmless returns a short text of a peer, or nothing if it could confuse a terminal.
func harmless(text string) string {
	if len(text) > 40 || strings.ContainsFunc(text, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || strings.ContainsRune(".+-", r))
	}) {
		return ""
	}
	return text
}

var carrierNAT = netip.MustParsePrefix("100.64.0.0/10")

func publicAddrs(endpoints []netip.AddrPort) []netip.Addr {
	var public []netip.Addr
	for _, e := range endpoints {
		a := e.Addr().Unmap()
		if a.IsGlobalUnicast() && !a.IsPrivate() && !carrierNAT.Contains(a) && !slices.Contains(public, a) {
			public = append(public, a)
		}
	}
	return public
}

// isLocal reports whether the peer has this address in a local network of this node. The
// address has to come from the peer: through the public address of its router, a packet can
// seem to come from the router's address in the local network.
func (p *peer) isLocal(addr netip.AddrPort, local []netip.AddrPort) bool {
	return sameNetwork(addr.Addr(), local) && (slices.Contains(p.info.Endpoints, addr) || slices.Contains(p.told, addr))
}

// sameNetwork reports whether an address belongs to a local network of this node, which
// has the given endpoints. Devices in one IPv6 network share the first 64 bits.
func sameNetwork(a netip.Addr, local []netip.AddrPort) bool {
	if a.IsPrivate() {
		return true
	}
	prefix, err := a.Prefix(64)
	return err == nil && a.Is6() && slices.ContainsFunc(local, func(l netip.AddrPort) bool { return prefix.Contains(l.Addr()) })
}
