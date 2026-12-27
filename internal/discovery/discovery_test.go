package discovery

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/node"
)

func addrs(list ...string) []netip.AddrPort {
	var all []netip.AddrPort
	for _, a := range list {
		all = append(all, netip.MustParseAddrPort(a))
	}
	return all
}

func TestParse(t *testing.T) {
	proc := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 3600007F:0035 00000000:0000 0A 00000000:00000000 00:00000000 00000000   988        0 6986 1
   1: 00000000:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 24850 1
   2: 03004D0A:0016 02004D0A:C350 01 00000000:00000000 00:00000000 00000000     0        0 24851 1
   3: 00000000000000000000000000000000:01BD 00000000000000000000000000000000:0000 0A 00000000:00000000
   4: 00000000000000000000000001000000:0277 00000000000000000000000000000000:0000 0A 00000000:00000000
`
	if got, want := parseProc(proc), addrs("127.0.0.54:53", "0.0.0.0:22", "[::]:445", "[::1]:631"); !slices.Equal(got, want) {
		t.Errorf("proc: %v", got)
	}
	// Port 445 in network order, then a row that the count leaves out.
	table := []uint32{2, 2, 0, 0xbd01, 0, 0, 2, 0x05004d0a, 0x1600, 0, 0, 2, 0, 0x1600, 0, 0}
	if got, want := parseTable(table), addrs("0.0.0.0:445", "10.77.0.5:22"); !slices.Equal(got, want) {
		t.Errorf("table: %v", got)
	}
}

func TestOffered(t *testing.T) {
	open := addrs("127.0.0.1:22", "0.0.0.0:445", "192.168.1.2:5900", "0.0.0.0:80")
	if got := offered(open, netip.MustParseAddr("10.77.0.5")); !slices.Equal(got, []uint16{445}) {
		t.Errorf("got %v", got)
	}
	if got := offered(addrs("10.77.0.5:22", "[::]:5900"), netip.MustParseAddr("10.77.0.5")); !slices.Equal(got, []uint16{22, 5900}) {
		t.Errorf("got %v", got)
	}
}

func TestLocal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var local Local
		if local.Ports() != nil {
			t.Error("services before the first scan")
		}
		var broken atomic.Bool
		var ip atomic.Pointer[netip.Addr]
		ip.Store(&netip.Addr{})
		var log strings.Builder
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			scan := func(ip netip.Addr) ([]uint16, error) {
				if !ip.IsValid() {
					t.Error("scan without an address")
				}
				if broken.Load() {
					return nil, errors.New("no list")
				}
				return []uint16{22}, nil
			}
			local.run(ctx, func() netip.Addr { return *ip.Load() }, scan, slog.New(slog.NewTextHandler(&log, nil)))
		}()
		synctest.Wait()
		if local.Ports() != nil {
			t.Error("services without an address")
		}
		known := netip.MustParseAddr("10.77.0.5")
		ip.Store(&known)
		time.Sleep(scanInterval)
		synctest.Wait()
		if !slices.Equal(local.Ports(), []uint16{22}) {
			t.Errorf("got %v", local.Ports())
		}
		broken.Store(true)
		time.Sleep(3 * scanInterval)
		synctest.Wait()
		if len(local.Ports()) != 0 || strings.Count(log.String(), "no list") != 1 {
			t.Errorf("after an error: %v, %s", local.Ports(), log.String())
		}
		cancel()
		<-done
	})
}

func TestShow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		active, starts := map[string]int{}, 0
		var fail error
		register := func(ctx context.Context, r record) error {
			key := r.name + r.Type + r.ip.String() + r.host()
			mu.Lock()
			active[key]++
			starts++
			err := fail
			mu.Unlock()
			if err == nil {
				<-ctx.Done()
			}
			mu.Lock()
			defer mu.Unlock()
			if active[key]--; active[key] == 0 {
				delete(active, key)
			}
			return err
		}
		peer := func(name, ip string, path node.PathKind, ports ...uint16) node.PeerStatus {
			return node.PeerStatus{Name: name, IP: netip.MustParseAddr(ip), Path: path, Services: ports}
		}
		status := node.Status{Network: netip.MustParsePrefix("10.77.0.0/24")}
		set := func(peers ...node.PeerStatus) {
			mu.Lock()
			status.Peers = peers
			mu.Unlock()
			time.Sleep(showInterval + time.Millisecond)
			synctest.Wait()
		}
		check := func(what string, want ...string) {
			t.Helper()
			mu.Lock()
			defer mu.Unlock()
			slices.Sort(want)
			if got := slices.Sorted(maps.Keys(active)); !slices.Equal(got, want) {
				t.Errorf("%s: %v, want %v", what, got, want)
			}
		}
		var log strings.Builder
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			show(ctx, func() node.Status {
				mu.Lock()
				defer mu.Unlock()
				return status
			}, register, slog.New(slog.NewTextHandler(&log, nil)))
		}()

		const files, ssh = "PC_smb._tcp10.77.0.5pc-vlan.local", "PC_ssh._tcp10.77.0.5pc-vlan.local"
		pc := peer("PC", "10.77.0.5", node.PathDirect, 22, 445, 80)
		set(pc)
		check("two known services", files, ssh)
		set(pc)
		if starts != 2 {
			t.Errorf("%d registrations", starts)
		}
		set(peer("PC", "10.77.0.5", node.PathRelay, 445))
		check("one service has ended", files)
		set(peer("PC", "10.77.0.6", node.PathDirect, 445))
		check("another address", "PC_smb._tcp10.77.0.6pc-vlan.local")
		set(peer("PC", "10.77.0.6", node.PathNone, 445))
		check("offline")
		set(peer("-lo", "10.77.0.7", node.PathDirect, 445), peer("a.b", "10.77.0.8", node.PathDirect, 445),
			peer("outside", "192.168.1.1", node.PathDirect, 445))
		check("invalid devices")

		mu.Lock()
		fail, starts = errors.New("no Bonjour"), 0
		mu.Unlock()
		set(pc)
		time.Sleep(2*retryAfter + 2*showInterval)
		synctest.Wait()
		if starts < 4 || starts > 6 || strings.Count(log.String(), "no Bonjour") != 1 {
			t.Errorf("%d attempts, log %s", starts, log.String())
		}
		mu.Lock()
		fail = nil
		mu.Unlock()
		time.Sleep(retryAfter + showInterval)
		synctest.Wait()
		check("it works again", files, ssh)
		cancel()
		<-done
		check("the node has stopped")
	})
}

func TestDeviceInfo(t *testing.T) {
	for _, c := range []struct {
		os    string
		ports []uint16
		want  int // records
		info  bool
	}{
		{"windows", []uint16{22, 445, 5900}, 4, true},
		{"linux", []uint16{445}, 2, true},
		{"linux", []uint16{22}, 1, false},
		{"darwin", []uint16{445}, 1, false},
		{"", []uint16{445}, 1, false}, // version 0.5.0
	} {
		got := wanted(node.Status{Network: netip.MustParsePrefix("10.77.0.0/24"), Peers: []node.PeerStatus{
			{Name: "PC", IP: netip.MustParseAddr("10.77.0.5"), Path: node.PathDirect, Services: c.ports, OS: c.os},
		}})
		if len(got) != c.want || got[record{"PC", netip.MustParseAddr("10.77.0.5"), true, deviceInfo}] != c.info {
			t.Errorf("%s %v: %v", c.os, c.ports, got)
		}
	}
}

func TestHost(t *testing.T) {
	if got := (record{name: strings.Repeat("a", 63)}).host(); len(got) != 63+len(".local") {
		t.Errorf("%s has %d characters", got, len(got))
	}
}

func TestLongHosts(t *testing.T) {
	prefix := strings.Repeat("a", 58)
	a := record{name: prefix + "1", Service: Services[0]}
	b := record{name: prefix + "2", Service: Services[0]}
	if a.host() == b.host() {
		t.Fatalf("shared target %s", a.host())
	}
	other := record{name: strings.ToUpper(a.name), Service: Services[1]}
	if a.host() != other.host() {
		t.Errorf("same device has targets %s and %s", a.host(), other.host())
	}
	if got := (record{name: prefix}).host(); got != prefix+"-vlan.local" {
		t.Errorf("changed an unshortened name: %s", got)
	}
}
