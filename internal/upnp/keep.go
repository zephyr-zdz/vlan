package upnp

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/netip"
	"slices"
	"sync"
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
	// Opened is told the public endpoint when it changes. It is invalid without
	// one. The callback runs serially and must not call back into Keeper.
	Opened func(netip.AddrPort)
	Log    *slog.Logger

	mu         sync.Mutex // serializes invalidation and publication
	generation uint64
	cancel     context.CancelFunc
	public     netip.AddrPort

	owner  *leaseOwner // nil preserves the original UPnP lifecycle
	status LeaseStatus
	expiry *time.Timer

	// Only Run uses the router and its lease, never the notification thread.
	active uint64
	find   func(context.Context) *Router // replaced by tests
	router *Router
	last   uint16 // external port granted by router, zero until confirmed
	warned bool
}

// Moved withdraws the old mapping and wakes Run even if the next network
// assigned exactly the same private address. Leave the old lease to expire.
func (k *Keeper) Moved() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.generation++
	if k.cancel != nil {
		k.cancel()
	}
	if k.owner != nil {
		k.clearLease("network changed")
		return
	}
	k.status = LeaseStatus{Reason: "network changed"}
	k.publish(netip.AddrPort{}, "")
}

func (k *Keeper) begin(ctx context.Context) (context.Context, context.CancelFunc) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.active != k.generation {
		k.active = k.generation
		k.router, k.last, k.warned = nil, 0, false
	}
	ctx, k.cancel = context.WithCancel(ctx)
	return ctx, k.cancel
}

// Run keeps the port open until ctx is cancelled, and then withdraws it.
// Explicit UDP leases expire without a delete.
func (k *Keeper) Run(ctx context.Context) {
	if k.owner != nil {
		if k.owner.started.CompareAndSwap(false, true) {
			k.runLeases(ctx)
		}
		return
	}
	if k.find == nil {
		k.find = Find
	}
	for ctx.Err() == nil {
		current, cancel := k.begin(ctx)
		network := k.network()
		wait := renew
		if !k.update(current) {
			wait = retry
		}
		for end := time.Now().Add(wait); time.Now().Before(end) && current.Err() == nil; {
			select {
			case <-current.Done():
			case <-time.After(networkCheck):
			}
			if !slices.Equal(k.network(), network) {
				k.Moved()
				break
			}
		}
		cancel()
	}
	k.mu.Lock()
	if k.active != k.generation || k.last == 0 || k.router == nil {
		k.mu.Unlock()
		return
	}
	closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
	k.cancel = cancel
	k.mu.Unlock()
	defer cancel()
	if err := k.router.close(closing, k.last, k.Port); err != nil {
		k.Log.Debug("cannot close the port of the router", "err", err)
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
	if ctx.Err() != nil {
		return false
	}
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
		reason := "protocol unavailable"
		if errors.Is(err, errSecondNAT) {
			reason = "no public address"
		}
		k.record(netip.AddrPort{}, "", LeaseStatus{Reason: reason})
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
	start := time.Now()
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
	k.record(netip.AddrPortFrom(ip, port), k.router.Name, LeaseStatus{Protocol: "upnp", Expires: start.Add(lease)})
	return nil
}

func (k *Keeper) set(public netip.AddrPort, router string) {
	k.record(public, router, LeaseStatus{Reason: "no eligible gateway"})
}

func (k *Keeper) record(public netip.AddrPort, router string, status LeaseStatus) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.active == k.generation {
		k.status = status
		k.publish(public, router)
	}
}

// publish runs under mu, so a late reply cannot undo a withdrawal.
func (k *Keeper) publish(public netip.AddrPort, router string) {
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
