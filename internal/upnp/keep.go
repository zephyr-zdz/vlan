package upnp

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/netip"
	"slices"
	"time"
)

const (
	// lease limits how long a port stays open after a crash, or after this machine left
	// the network. Routers that only open ports for good are not used.
	lease = time.Hour
	renew = 10 * time.Minute // soon enough to notice that the router restarted
	retry = 15 * time.Minute // without a router, or after a refusal

	networkCheck = 10 * time.Second // whether this machine is in another network
	closeTimeout = 2 * time.Second
)

// Keeper keeps a port open.
type Keeper struct {
	// Port is the UDP port of this machine to open.
	Port uint16
	// Local returns the addresses of this machine, to notice a change of the network.
	Local func() []netip.AddrPort
	// Opened is told the public endpoint when it changes. It is invalid without one.
	Opened func(netip.AddrPort)
	Log    *slog.Logger

	find   func(context.Context) *Router // replaced by tests
	router *Router
	public netip.AddrPort
	last   uint16 // external port granted by router, zero until confirmed
	warned bool
}

// Run keeps the port open until ctx is cancelled, and then closes it.
func (k *Keeper) Run(ctx context.Context) {
	if k.find == nil {
		k.find = Find
	}
	for ctx.Err() == nil {
		network := k.network()
		wait := renew
		if !k.update(ctx) {
			wait = retry
		}
		for end := time.Now().Add(wait); time.Now().Before(end) && ctx.Err() == nil; {
			select {
			case <-ctx.Done():
			case <-time.After(networkCheck):
			}
			if !slices.Equal(k.network(), network) {
				k.router, k.last = nil, 0 // leave the old lease to expire
				break
			}
		}
	}
	if k.last != 0 && k.router != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
		defer cancel()
		if err := k.router.close(ctx, k.last, k.Port); err != nil {
			k.Log.Debug("cannot close the port of the router", "err", err)
		}
	}
}

// network returns the IPv4 addresses of this machine. Those for IPv6 change by themselves.
func (k *Keeper) network() []netip.Addr {
	var addrs []netip.Addr
	for _, e := range k.Local() {
		if e.Addr().Is4() {
			addrs = append(addrs, e.Addr())
		}
	}
	slices.SortFunc(addrs, netip.Addr.Compare)
	return addrs
}

// update opens the port or extends the time, and reports whether it is open.
func (k *Keeper) update(ctx context.Context) bool {
	if !slices.ContainsFunc(k.network(), netip.Addr.IsPrivate) {
		k.set(netip.AddrPort{}, "")
		return false // not behind the NAT of a router
	}
	if k.router != nil && k.attempt(ctx) == nil {
		return true
	}
	if ctx.Err() != nil {
		return false // keeps the router, which still has to close the port
	}
	// The router may have restarted and be at another port now.
	discovered := k.find(ctx)
	if discovered == nil || k.router == nil || discovered.control != k.router.control {
		k.last = 0
	}
	k.router = discovered
	if k.router == nil {
		k.set(netip.AddrPort{}, "")
		return false
	}
	err := k.attempt(ctx)
	if err != nil && ctx.Err() == nil {
		k.set(netip.AddrPort{}, "")
		if !k.warned {
			k.Log.Info("the router does not open a port", "router", k.router.Name, "reason", err)
		}
		k.warned = true
	}
	return err == nil
}

var errSecondNAT = errors.New("it is behind another NAT itself")

func (k *Keeper) attempt(ctx context.Context) error {
	ip, err := k.router.External(ctx)
	if err != nil {
		return err
	}
	if !isPublic(ip) {
		return errSecondNAT
	}
	port := k.Port
	if k.last != 0 {
		port = k.last
	}
	for range 4 {
		if err = k.router.open(ctx, port, k.Port, lease); !errors.Is(err, errTaken) {
			break
		}
		port = uint16(20000 + rand.IntN(40000))
	}
	if err != nil {
		return err
	}
	k.warned, k.last = false, port
	k.set(netip.AddrPortFrom(ip, port), k.router.Name)
	return nil
}

func (k *Keeper) set(public netip.AddrPort, router string) {
	if public == k.public {
		return
	}
	if public.IsValid() {
		k.Log.Info("the router opened a port", "router", router, "public", public)
	} else {
		k.Log.Info("the port of the router is no longer open")
	}
	k.public = public
	k.Opened(public)
}

var carrierNAT = netip.MustParsePrefix("100.64.0.0/10")

func isPublic(ip netip.Addr) bool {
	return ip.Is4() && ip.IsGlobalUnicast() && !ip.IsPrivate() && !carrierNAT.Contains(ip)
}
