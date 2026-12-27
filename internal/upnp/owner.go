package upnp

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"sync/atomic"
	"time"
)

// LAN is one trusted snapshot of the selected physical interface.
// Routes uses Linux /proc/net/route format. Supply zero on ambiguity.
type LAN struct {
	Device string
	Local  netip.Prefix
	Routes string
}

// LeaseStatus is a read-only snapshot for the explicit UDP lease owner.
// Zero Expires means no usable candidate. Reason never contains router data.
type LeaseStatus struct {
	Protocol string
	Expires  time.Time
	Reason   string
}

// NewLeaseKeeper selects explicit UDP mapping instead of the default
// UPnP Keeper. Construct once per bound socket. Pass the effective opt-out
// (including no_upnp), never start a second mapper on failure. Snapshot
// must be fast and local. Call Moved even for identical LAN addresses.
func NewLeaseKeeper(port uint16, disabled bool, protocols []string, snapshot func() LAN, opened func(netip.AddrPort), log *slog.Logger) (*Keeper, error) {
	if disabled {
		return nil, errors.New("automatic mapping disabled")
	}
	if port == 0 || snapshot == nil || opened == nil || log == nil {
		return nil, errors.New("incomplete gateway mapping inputs")
	}
	if len(protocols) == 0 {
		return nil, errors.New("explicit mapping requires at least one protocol")
	}
	for i, p := range protocols {
		if (p != "pcp" && p != "nat-pmp") || slices.Contains(protocols[:i], p) {
			return nil, errors.New("expected unique protocols from pcp and nat-pmp")
		}
	}
	o := &leaseOwner{snapshot: snapshot, order: slices.Clone(protocols)}
	o.pcp.port, o.pcp.allowed = port, slices.Contains(protocols, "pcp")
	o.pmp.port = port
	o.pmp.valid = o.matches
	return &Keeper{Port: port, Opened: opened, Log: log, owner: o}, nil
}

type leaseOwner struct {
	started         atomic.Bool
	snapshot        func() LAN
	order           []string
	pcp             pcpLease
	pmp             pmpLease
	path            pmpPath
	generation      uint64
	index, failures int
	current         pmpGrant
	reason          string
}

func (o *leaseOwner) network(gen uint64) pmpNetwork {
	s := o.snapshot()
	return pmpNetwork{gen, s.Device, s.Local, s.Routes}
}

// Forget renewal authority on withdrawal, never the exclusion deadlines.
func (o *leaseOwner) forget() {
	o.pcp.withdraw()
	o.pmp.grant = pmpGrant{}
	o.pmp.suggest = netip.AddrPort{}
	o.current = pmpGrant{}
}

// An oversized grant excludes the reporting path for the full lifetime,
// but cannot strand a different network beyond the requested hour.
func recordLong(grants map[pmpPath]time.Time, path pmpPath, now time.Time, lifetime time.Duration) map[pmpPath]time.Time {
	if grants == nil {
		grants = make(map[pmpPath]time.Time)
	}
	for old, until := range grants {
		if !now.Before(until) {
			delete(grants, old)
		}
	}
	if end := now.Add(lifetime); end.After(grants[path]) {
		grants[path] = end
	}
	return grants
}

func (o *leaseOwner) blocked() time.Time {
	until := o.pcp.blockedUntil(o.path)
	if end := o.pmp.blockedUntil(o.path); end.After(until) {
		return end
	}
	return until
}

// LeaseStatus reports the owner's last decision without probing.
func (k *Keeper) LeaseStatus() LeaseStatus {
	s, _ := k.LeaseSnapshot()
	return s
}

// LeaseSnapshot samples the candidate and its lifetime under the same lock.
func (k *Keeper) LeaseSnapshot() (LeaseStatus, netip.AddrPort) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.status.Expires.IsZero() && !time.Now().Before(k.status.Expires) {
		return LeaseStatus{Reason: "expired"}, netip.AddrPort{}
	}
	return k.status, k.public
}

// Called under mu. A stopped timer may already be waiting for the lock.
func (k *Keeper) clearLease(reason string) {
	if k.expiry != nil {
		k.expiry.Stop()
		k.expiry = nil
	}
	k.status = LeaseStatus{Reason: reason}
	k.publish(netip.AddrPort{}, "")
}

func (k *Keeper) report(ctx context.Context, g pmpGrant, reason string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.active != k.generation || ctx.Err() != nil {
		return
	}
	if !g.endpoint.IsValid() || !time.Now().Before(g.expires) {
		k.clearLease(reason)
		return
	}
	if k.expiry != nil {
		k.expiry.Stop()
	}
	protocol := k.owner.order[k.owner.index]
	k.status = LeaseStatus{protocol, g.expires, reason}
	// Expiry must withdraw even while a renewal is blocked in the socket.
	var timer *time.Timer
	timer = time.AfterFunc(time.Until(g.expires), func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.expiry == timer {
			k.clearLease("expired")
		}
	})
	k.expiry = timer
	k.publish(g.endpoint, protocol)
}

func (k *Keeper) runLeases(ctx context.Context) {
	defer func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		k.clearLease("stopped")
	}()
	o := k.owner
	for ctx.Err() == nil {
		current, cancel := k.begin(ctx)
		n := o.network(k.active)
		path, ok := n.path()
		if path != o.path || o.generation != k.active {
			k.report(current, pmpGrant{}, "network changed")
			o.forget()
			o.index, o.failures, o.reason = 0, 0, ""
			o.path, o.generation = path, k.active
		}
		next := time.Now().Add(networkCheck)
		if !ok {
			k.report(current, pmpGrant{}, "no eligible gateway")
		} else {
			next = k.step(current, n)
		}
		for current.Err() == nil && time.Now().Before(next) {
			select {
			case <-current.Done():
			case <-time.After(min(networkCheck, time.Until(next))):
				if ok && !o.matches(n) {
					k.Moved()
				}
			}
		}
		cancel()
	}
}

func (o *leaseOwner) matches(n pmpNetwork) bool {
	path, ok := o.network(n.generation).path()
	return ok && path == o.path
}

// Each cycle has one writer. The transport bounds retransmissions.
// Only a confirmed, unexpired binding may renew through a hold.
func (k *Keeper) step(ctx context.Context, n pmpNetwork) time.Time {
	o := k.owner
	now := time.Now()
	if !now.Before(o.current.expires) {
		if o.current.endpoint.IsValid() {
			k.report(ctx, pmpGrant{}, "expired")
		}
		// lost schedules expiry itself when there is no retry window left.
		if o.current.endpoint.IsValid() && o.current.renewAt.Equal(o.current.expires) {
			o.index = (o.index + 1) % len(o.order)
			o.reason = "renewal lost"
		}
		o.forget()
		if until := o.blocked(); now.Before(until) {
			k.report(ctx, pmpGrant{}, "waiting for lease expiry")
			return until
		}
	}
	var g pmpGrant
	var err error
	if o.order[o.index] == "pcp" {
		g, err = o.pcp.refresh(ctx, n)
	} else {
		g, err = o.pmp.refresh(ctx, n)
	}
	if ctx.Err() != nil {
		return time.Time{}
	}
	if !o.matches(n) {
		k.Moved()
		return time.Time{}
	}
	if g.endpoint.IsValid() && time.Now().Before(g.expires) {
		o.current = g
		o.failures = 0
		if o.index == 0 && err == nil {
			o.reason = ""
		}
		reason := o.reason
		if err != nil {
			reason = "renewal delayed"
		}
		k.report(ctx, g, reason)
		return g.renewAt
	}
	o.forget()
	o.reason = "protocol unavailable"
	if errors.Is(err, errSecondNAT) {
		o.reason = "no public address"
	}
	if errors.Is(err, errPCPEpoch) {
		o.reason = "gateway restarted"
	}
	o.index = (o.index + 1) % len(o.order)
	o.failures++
	next := o.blocked()
	if o.failures == len(o.order) {
		o.failures = 0
		if backoff := time.Now().Add(retry); backoff.After(next) {
			next = backoff
		}
	}
	k.report(ctx, pmpGrant{}, o.reason)
	return next
}
