package underlay

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zephyr-zdz/vlan/internal/node"
)

// NetworkChange identifies a reason to recheck reachability. Neither the
// observations nor the names of the interfaces leave this package.
type NetworkChange string

const (
	RouteChanged NetworkChange = "route"
	LinkChanged  NetworkChange = "link"
	Woke         NetworkChange = "wake"

	rescanEvery = 2 * time.Second
	settleFor   = 250 * time.Millisecond
	wakeGap     = 4 * rescanEvery
)

// A nil slice means that the read failed. An empty slice means that the
// read succeeded and the machine has no links or no default routes.
type snapshot struct {
	links, routes []string
}

func (old *snapshot) update(next snapshot) NetworkChange {
	var reason NetworkChange
	compare := func(before *[]string, after []string, why NetworkChange) {
		if after == nil {
			return
		}
		slices.Sort(after)
		after = slices.Compact(after)
		if *before != nil && !slices.Equal(*before, after) {
			reason = why
		}
		*before = after
	}
	compare(&old.links, next.links, LinkChanged)
	compare(&old.routes, next.routes, RouteChanged)
	return reason
}

// Monitor handles explicit socket binding changes, network notifications
// and a periodic fallback for missed or unsupported notifications.
type Monitor struct {
	own   string
	moved chan struct{}
}

// NewMonitor excludes the node's own tunnel interface, if any.
func NewMonitor(own string) *Monitor {
	return &Monitor{own: own, moved: make(chan struct{}, 1)}
}

// Moved is the Changed callback of a Keeper. A change of socket binding
// matters even when the machine's default route is still the same.
func (m *Monitor) Moved() {
	select {
	case m.moved <- struct{}{}:
	default:
	}
}

func (m *Monitor) Run(ctx context.Context, changed func(NetworkChange)) {
	events := make(chan struct{}, 1)
	stop := listen(events)
	defer stop()
	m.watch(ctx, events, func() snapshot { return observeNetwork(m.own) }, time.Now, changed)
}

func (m *Monitor) watch(ctx context.Context, events <-chan struct{}, read func() snapshot, clock func() time.Time, changed func(NetworkChange)) {
	var previous snapshot
	previous.update(read())
	last := clock().Round(0) // the monotonic clock may stop during sleep
	var delivered, scanned time.Time
	for ctx.Err() == nil {
		force := false
		select {
		case <-ctx.Done():
			return
		case <-m.moved:
			force = true
		case <-events:
		case <-time.After(rescanEvery):
		}
		// A fixed window coalesces a burst without postponing recovery
		// forever. Limit repeated callbacks during continuous churn.
		select {
		case <-ctx.Done():
			return
		case <-time.After(max(settleFor, time.Until(scanned.Add(time.Second)), time.Until(delivered.Add(rescanEvery)))):
		}
		select {
		case <-m.moved:
			force = true
		default:
		}
		select {
		case <-events:
		default:
		}
		scanned = time.Now()
		reason := previous.update(read())
		now := clock().Round(0)
		if force {
			reason = RouteChanged
		}
		if now.Sub(last) >= wakeGap {
			reason = Woke
		}
		last = now
		if reason != "" && ctx.Err() == nil {
			delivered = time.Now()
			changed(reason)
		}
	}
}

// Watch usable addresses rather than carrier changes on idle adapters.
// Virtual links created for containers, VMs and local discovery are
// especially short lived. Their default routes are still monitored.
func watchLink(name, own string) bool {
	if strings.EqualFold(name, own) || node.IsTunnel(name) {
		return false
	}
	lower := strings.ToLower(name)
	for _, prefix := range []string{"awdl", "llw", "docker", "br-", "veth", "vmnet", "vboxnet"} {
		if strings.HasPrefix(lower, prefix) {
			return false
		}
	}
	return true
}

func addLink(links []string, id string, ip net.IP, bits int) []string {
	if !ip.IsGlobalUnicast() {
		return links
	}
	addr, _ := netip.AddrFromSlice(ip)
	addr = addr.Unmap()
	// Privacy addresses rotate within the same IPv6 subnet. Compare
	// prefixes, deduplicated in update, and let registration refresh them.
	if addr.Is6() {
		bits = min(64, bits)
		addr = netip.PrefixFrom(addr, bits).Masked().Addr()
	}
	return append(links, id+"/"+addr.String()+"/"+strconv.Itoa(bits))
}

func links(own string) []string {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	links := []string{}
	for _, i := range interfaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 || !watchLink(i.Name, own) {
			continue
		}
		addrs, err := i.Addrs()
		if err != nil {
			return nil // an interface can vanish between the calls
		}
		id := strconv.Itoa(i.Index) + "/" + strconv.FormatBool(i.Flags&net.FlagRunning != 0)
		for _, a := range addrs {
			if ip, ok := a.(*net.IPNet); ok {
				bits, _ := ip.Mask.Size()
				links = addLink(links, id, ip.IP, bits)
			}
		}
	}
	return links
}
