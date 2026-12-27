// Package discovery makes the services of the devices in the virtual LAN appear by
// themselves, for example file shares in Finder.
//
// Each node tells the others which well-known services run on it. A node on macOS
// registers those of the others with the system's Bonjour service, for the own machine
// only. Forwarding Bonjour's packets would not do, because macOS ignores them on the
// kind of interface that a node has.
package discovery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zephyr-zdz/vlan/internal/hosts"
	"github.com/zephyr-zdz/vlan/internal/node"
)

const (
	scanInterval = 10 * time.Second
	showInterval = 2 * time.Second
	// retryAfter is how long a registration that has ended is left alone.
	retryAfter = 30 * time.Second
)

// Service is a service that others may want to find.
type Service struct {
	Port uint16
	Name string // for people
	Type string // for Bonjour
}

// Services are the only ones that a node tells others about, and that it believes.
var Services = []Service{
	{22, "ssh", "_ssh._tcp"},
	{445, "files", "_smb._tcp"},
	{5900, "screen", "_rfb._tcp"},
}

// deviceInfo is not a real service. Finder reads it to tell a PC from a Mac, which is
// what it takes every device for otherwise.
var deviceInfo = Service{9, "", "_device-info._tcp"}

// Known returns the services with these ports.
func Known(ports []uint16) []Service {
	return slices.DeleteFunc(slices.Clone(Services), func(s Service) bool {
		return !slices.Contains(ports, s.Port)
	})
}

// Local knows the services of this machine. The zero value is ready for use.
type Local struct{ ports atomic.Pointer[[]uint16] }

// Ports returns the ports of the services as of the latest scan. It does not block.
func (l *Local) Ports() []uint16 {
	if ports := l.ports.Load(); ports != nil {
		return *ports
	}
	return nil
}

// Run looks for services that can be reached at the virtual IP again and again until
// ctx is cancelled. It does not connect to them, which would leave traces in their logs.
func (l *Local) Run(ctx context.Context, ip func() netip.Addr, log *slog.Logger) {
	l.run(ctx, ip, scan, log)
}

func (l *Local) run(ctx context.Context, ip func() netip.Addr, scan func(netip.Addr) ([]uint16, error), log *slog.Logger) {
	ticker := time.NewTicker(scanInterval)
	defer ticker.Stop()
	failed := false
	for {
		if ip := ip(); ip.IsValid() { // known once the server has answered
			ports, err := scan(ip)
			if err != nil && !failed {
				log.Warn("cannot tell which services run on this device, so others will not find them", "err", err)
			}
			failed = err != nil
			l.ports.Store(&ports)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// record is what Bonjour is told about one service of a device.
type record struct {
	name string
	ip   netip.Addr
	pc   bool // there is a deviceInfo as well
	Service
}

// host returns the host name of the device, which only this machine knows.
func (r record) host() string {
	const suffix = "-vlan"
	name := strings.ToLower(r.name)
	if len(name)+len(suffix) > 63 {
		// Include the full name in the digest. End shortened labels with the
		// digest so they cannot collide with ordinary names ending in -vlan.
		sum := sha256.Sum256([]byte(name))
		tail := suffix + "-" + hex.EncodeToString(sum[:6])
		return name[:63-len(tail)] + tail + ".local"
	}
	return name + suffix + ".local"
}

// wanted returns what should be registered. The names come from the server and the
// ports from other devices, so both are checked.
func wanted(s node.Status) map[record]bool {
	records := map[record]bool{}
	for _, p := range s.Peers {
		if p.Path == node.PathNone || !hosts.Valid(p.Name) || !s.Network.Contains(p.IP) {
			continue
		}
		for _, service := range Known(p.Services) {
			inFinder := service.Type != "_ssh._tcp"
			pc := inFinder && p.OS != "" && p.OS != "darwin"
			records[record{p.Name, p.IP, pc, service}] = true
			if pc {
				records[record{p.Name, p.IP, pc, deviceInfo}] = true
			}
		}
	}
	return records
}

// registration is a record that Bonjour knows until stop is called or done is closed.
type registration struct {
	stop    context.CancelFunc
	done    chan struct{}
	started time.Time
}

// show keeps the registrations up to date until ctx is cancelled, and then removes
// them. The function register blocks until its context is cancelled.
func show(ctx context.Context, status func() node.Status, register func(context.Context, record) error, log *slog.Logger) {
	active := map[record]registration{}
	remove := func(r record) {
		active[r].stop()
		<-active[r].done
		delete(active, r)
	}
	warned := false
	failed := make(chan error, 1)
	ticker := time.NewTicker(showInterval)
	defer ticker.Stop()
	for {
		want := wanted(status())
		for r, a := range active {
			ended := false
			select {
			case <-a.done:
				ended = time.Since(a.started) >= retryAfter
			default:
			}
			if ended || !want[r] {
				remove(r)
			}
		}
		for r := range want {
			if _, ok := active[r]; ok {
				continue
			}
			one, stop := context.WithCancel(ctx)
			a := registration{stop: stop, done: make(chan struct{}), started: time.Now()}
			active[r] = a
			go func() {
				defer close(a.done)
				if err := register(one, r); err != nil && one.Err() == nil {
					select {
					case failed <- err:
					default:
					}
				}
			}()
		}
		select {
		case <-ctx.Done():
			for r := range active {
				remove(r)
			}
			return
		case err := <-failed:
			if !warned {
				log.Warn("cannot tell Bonjour about the services of other devices", "err", err)
				warned = true
			}
		case <-ticker.C:
		}
	}
}
