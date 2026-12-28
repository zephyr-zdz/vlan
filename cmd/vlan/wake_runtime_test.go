//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/simnet"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

var testWired = wakePort{7, wakeMAC{2, 0, 0, 0, 0, 1}}

type fakeWired struct {
	fault          string
	opened, closed int
	frames         [][116]byte
}

func (d *fakeWired) platform(h wakeHome) wakePlatform {
	return wakePlatform{wakeHome: h, owner: func(ctx context.Context, dir string, n *node.Node) error { return serveWakeOwner(ctx, dir, n) },
		driver: wakeDriver{
			inspect: func(name string) (wakePort, bool) {
				p := testWired
				switch d.fault {
				case "mac":
					p.local[5]++
				case "index":
					p.index++
				}
				return p, name == "wired7" && d.fault != "missing"
			},
			socket: func() (int, error) {
				if d.fault == "permission" {
					return -1, os.ErrPermission
				}
				d.opened++
				return 42, nil
			},
			bind: func(fd, i int) error {
				if d.fault == "bind" || i != 7 || fd != 42 {
					return os.ErrInvalid
				}
				return nil
			},
			bound: func(fd int, p wakePort) bool { return fd == 42 && p == testWired && d.fault != "unbound" },
			write: func(fd int, b [116]byte) (int, error) {
				if fd != 42 || d.opened != d.closed+1 {
					panic("wrong descriptor")
				}
				d.frames = append(d.frames, b)
				if d.fault == "short" {
					return 115, nil
				}
				if d.fault == "failed" {
					return 0, os.ErrPermission
				}
				return len(b), nil
			},
			close: func(fd int) error {
				if fd != 42 {
					panic("wrong close")
				}
				d.closed++
				return nil
			},
		}}
}

func TestWakeDevice(t *testing.T) {
	r := wakeRule{port: testWired, destination: wakeMAC{2, 0, 0, 0, 0, 2}}
	var d fakeWired
	link := wakeLink{driver: d.platform(wakeHome{}).driver, name: "wired7", port: testWired, rules: []wakeRule{r}, fd: -1}
	if !link.open() {
		t.Fatal("open")
	}
	yes := func() bool { return true }
	for _, d.fault = range []string{"missing", "index", "mac", "unbound"} {
		if link.send(r.frame(), yes) {
			t.Fatal("lost device")
		}
	}
	d.fault = ""
	other := r
	other.destination[5]++
	bad := r.frame()
	bad.payload[0] = 0
	if link.send(other.frame(), yes) || link.send(bad, yes) || link.send(r.frame(), func() bool { return false }) || len(d.frames) != 0 {
		t.Fatal("unsafe write")
	}
	d.fault = "short"
	if link.send(r.frame(), yes) || len(d.frames) != 1 {
		t.Fatal("short write or retry")
	}
	link.close()
	if link.send(r.frame(), yes) || len(d.frames) != 1 {
		t.Fatal("closed")
	}
}

func TestWakeWiredEvidence(t *testing.T) {
	dir := ownerFixture(t)
	path := filepath.Join(dir, "port")
	if os.Symlink("fixture", path) != nil {
		t.Fatal("fixture")
	}
	base := "/sys/class/net/wired7/"
	fields := map[string]string{"device/vendor": "0x8086", "device/device": "0x15b7", "device/class": "0x020000", "device/subsystem": "../../pci", "device/driver": "../../e1000e", "type": "1", "addr_assign_type": "0", "carrier": "1", "operstate": "up", "ifindex": "7", "iflink": "7", "address": "02:00:00:00:00:01"}
	var unsafe string
	probe := wiredProbe(func(key string) ([]byte, error) { return []byte(fields[strings.TrimPrefix(key, base)] + "\n"), nil },
		func(key string) (string, error) { return fields[strings.TrimPrefix(key, base)], nil },
		func(key string) (os.FileInfo, error) {
			if key == strings.TrimSuffix(base, "/") {
				return os.Lstat(path)
			}
			if key == base+unsafe {
				return nil, os.ErrPermission
			}
			return nil, os.ErrNotExist
		})
	if p, ok := probe("wired7"); !ok || p != testWired {
		t.Fatal("wired")
	}
	for key, v := range fields {
		fields[key] = "unknown"
		if _, ok := probe("wired7"); ok {
			t.Fatal(key)
		}
		fields[key] = v
	}
	for _, unsafe = range []string{"master", "wireless", "phy80211", "device/physfn"} {
		if _, ok := probe("wired7"); ok {
			t.Fatal(unsafe)
		}
	}
	unsafe = ""
	if os.Rename(path, path+".old") != nil || os.Symlink("fixture", path) != nil {
		t.Fatal("replacement")
	}
	if _, ok := probe("wired7"); ok {
		t.Fatal("replacement accepted")
	}
}

func TestWakeOptionalRuntime(t *testing.T) {
	h, c, _ := wakeInstallation(t)
	key, err := loadIdentity(filepath.Join(h.config, "node.key"))
	if err != nil {
		t.Fatal(err)
	}
	var d fakeWired
	p := d.platform(h)
	ctx := t.Context()
	if !p.trusted(filepath.Join(h.config, nodeFile), "node") || p.trusted("node.json", "node") {
		t.Fatal("paths")
	}
	if (wakePlatform{}).attach(ctx, c, key).config != nil || p.attach(ctx, c, key).config != nil || d.opened != 0 {
		t.Fatal("disabled or missing state")
	}
	if h.provision(ctx) != nil {
		t.Fatal("provision")
	}
	for _, d.fault = range []string{"missing", "mac", "permission", "bind", "unbound", "index"} {
		if p.attach(ctx, c, key).config != nil || d.opened != d.closed {
			t.Fatal(d.fault)
		}
	}
	d.fault = ""
	w := p.attach(ctx, c, key)
	if w.close == nil || w.control != nil || p.attach(ctx, c, key).config != nil {
		t.Fatal("helper exclusivity")
	}
	w.close()
	if d.opened != d.closed || len(d.frames) != 0 {
		t.Fatal("leak or unsolicited write")
	}
	if os.Chmod(filepath.Join(h.config, nodeFile), 0644) != nil || p.trusted(filepath.Join(h.config, nodeFile), "node") {
		t.Fatal("permissions")
	}
	if os.WriteFile(filepath.Join(h.directory(), "wake.state"), nil, 0600) != nil || p.attach(ctx, c, key).config != nil {
		t.Fatal("bad state")
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		w := wakeRuntime{control: func(context.Context, *node.Node) error { return errWakeOwner }}
		go func() { done <- w.run(ctx, nil, slog.New(slog.DiscardHandler)) }()
		synctest.Wait()
		if len(done) != 0 {
			t.Fatal("control failure stopped node")
		}
		cancel()
		if <-done != nil {
			t.Fatal("shutdown")
		}
	})
}

func TestWakeActivated(t *testing.T) {
	for _, test := range []string{"return", "asleep", "failed", "denied", "wrong target", "no helper", "unplug"} {
		t.Run(test, func(t *testing.T) {
			h, c, _ := wakeInstallation(t)
			helper, err := loadIdentity(filepath.Join(h.config, "node.key"))
			if err != nil {
				t.Fatal(err)
			}
			server, client, target := wakeIdentity(t), wakeIdentity(t), wakeIdentity(t)
			c.Server.PublicKey = server.Public()
			c.WakeHelper.Targets[0].Requester = client.Public()
			c.WakeHelper.Targets[0].Target = target.Public()
			if test == "wrong target" {
				c.WakeHelper.Targets[0].Target = wakeIdentity(t).Public()
			}
			if os.WriteFile(filepath.Join(h.config, nodeFile), mustWakeJSON(t, c), 0600) != nil || h.provision(t.Context()) != nil {
				t.Fatal("init")
			}
			requestHome := wakeHome{state: ownerFixture(t)}
			synctest.Test(t, func(t *testing.T) {
				var sim simnet.Network
				var d fakeWired
				log := slog.New(slog.DiscardHandler)
				ctx, cancel := context.WithCancel(t.Context())
				hw := d.platform(h).attach(ctx, c, helper)
				if hw.config == nil {
					t.Fatal("helper")
				}
				if test == "unplug" {
					d.fault = "unbound"
				} else {
					d.fault = test
				}
				defer hw.close()
				var wg sync.WaitGroup
				defer wg.Wait()
				defer cancel()
				c.WakeHelper = nil
				c.WakeRequester = []wakeRequesterRule{{"desktop", helper.Public(), target.Public()}}
				rw := d.platform(requestHome).attach(ctx, c, client)
				if rw.control == nil || rw.config.Deliver != nil {
					t.Fatal("requester")
				}
				s := serverConfig{PrivateKeyFile: "server.key", Network: netip.MustParsePrefix("10.77.0.0/24"),
					WakeRules: []wakeServerRule{{client.Public(), helper.Public(), target.Public()}},
					Nodes: []coord.NodeConfig{
						{Name: "client", PublicKey: client.Public(), IP: netip.MustParseAddr("10.77.0.1")},
						{Name: "helper", PublicKey: helper.Public(), IP: netip.MustParseAddr("10.77.0.2")},
						{Name: "target", PublicKey: target.Public(), IP: netip.MustParseAddr("10.77.0.3")},
					}}
				if test == "denied" {
					s.WakeRules[0].Target, s.WakeRules[0].Helper = helper.Public(), target.Public()
				}
				if s.wakeCoordinator(false).WakeRules != nil {
					t.Fatal("automatic server activation")
				}
				srv, err := coord.New(server, s.wakeCoordinator(true), log)
				if err != nil {
					t.Fatal(err)
				}
				addr := netip.MustParseAddrPort("203.0.113.1:1000")
				host := sim.Host(addr.Addr().String(), simnet.Open)
				wg.Go(func() {
					if err := srv.Serve(ctx, host); err != nil {
						t.Error(err)
					}
				})
				start := func(id *wire.Identity, ip string, w *node.WakeConfig) *node.Node {
					n, err := node.New(node.Config{Identity: id, ServerKey: server.Public(), Log: log, Wake: w,
						Resolve:        func(context.Context) ([]netip.AddrPort, error) { return []netip.AddrPort{addr}, nil },
						LocalEndpoints: func(netip.Prefix) []netip.AddrPort { return nil }})
					if err != nil {
						t.Fatal(err)
					}
					conn := wakeSocket{Host: sim.Host(ip, simnet.Open)}
					wg.Go(func() {
						if err := n.Run(ctx, conn); err != nil {
							t.Error(err)
						}
					})
					return n
				}
				n := start(client, "198.51.100.1", rw.config)
				wg.Go(func() {
					if rw.run(ctx, n, log) != nil {
						t.Error("control")
					}
				})
				if test != "no helper" {
					start(helper, "198.51.100.2", hw.config)
				}
				time.Sleep(4 * time.Second)
				synctest.Wait()
				dir := filepath.Join(requestHome.state, "wake-requester")
				if test == "return" {
					wg.Go(func() { time.Sleep(3 * time.Second); start(target, "198.51.100.3", nil) })
				}
				var out bytes.Buffer
				begin := time.Now()
				err = runWakeOwner(ctx, dir, "desktop", &out, true)
				synctest.Wait()
				want, count := "unconfirmed", 0
				switch test {
				case "return":
					want, count = "observed", 1
				case "asleep":
					want, count = "written", 1
				case "failed":
					want, count = "accepted", 1
				}
				if len(d.frames) != count || !strings.Contains(out.String(), `"status":"final","stage":"`+want+`"`) ||
					(err == nil) != (want == "written" || want == "observed") {
					t.Fatalf("wrong result %s writes %d", out.String(), len(d.frames))
				}
				if count == 1 {
					dst := []byte{2, 0, 0, 0, 0, 2}
					expected := append(append([]byte{}, dst...), 2, 0, 0, 0, 0, 1, 8, 0x42, 255, 255, 255, 255, 255, 255)
					expected = append(expected, bytes.Repeat(dst, 16)...)
					if !bytes.Equal(d.frames[0][:], expected) {
						t.Fatal("incorrect fixed frame")
					}
					// The sleeping case can outlast the one-minute cooldown.
					if test != "asleep" {
						err := runWakeOwner(ctx, dir, "desktop", io.Discard, true)
						synctest.Wait()
						if err == nil || len(d.frames) != 1 {
							t.Fatal("duplicate")
						}
					} else if time.Since(begin) < 50*time.Second {
						t.Fatal("observation cut short")
					}
				}
			})
		})
	}
}
