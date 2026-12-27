package underlay

import (
	"context"
	"net"
	"slices"
	"strconv"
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
	moved chan struct{}
}

func NewMonitor() *Monitor {
	return &Monitor{moved: make(chan struct{}, 1)}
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
	m.watch(ctx, events, observeNetwork, time.Now, changed)
}

func (m *Monitor) watch(ctx context.Context, events <-chan struct{}, read func() snapshot, clock func() time.Time, changed func(NetworkChange)) {
	var previous snapshot
	previous.update(read())
	last := clock().Round(0) // the monotonic clock may stop during sleep
	var delivered time.Time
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
		case <-time.After(max(settleFor, time.Until(delivered.Add(rescanEvery)))):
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

func links() []string {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	links := []string{}
	for _, i := range interfaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 || node.IsTunnel(i.Name) {
			continue
		}
		addrs, err := i.Addrs()
		if err != nil {
			return nil // an interface can vanish between the calls
		}
		id := strconv.Itoa(i.Index) + "/" + strconv.FormatBool(i.Flags&net.FlagRunning != 0)
		links = append(links, id)
		for _, a := range addrs {
			if ip, ok := a.(*net.IPNet); ok && ip.IP.IsGlobalUnicast() {
				links = append(links, id+"/"+ip.String())
			}
		}
	}
	return links
}
