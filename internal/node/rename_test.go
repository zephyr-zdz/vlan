package node_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/hosts"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/simnet"
)

func TestConnectedMemberRename(t *testing.T) {
	f := hosts.File{Path: filepath.Join(t.TempDir(), "hosts")}
	if err := os.WriteFile(f.Path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		c := newClub(t, simnet.Open, simnet.Open)
		c.serve(0, 1)
		time.Sleep(20 * time.Second)
		c.want(0, paths{"n1": node.PathDirect})
		before := c.nodes[0].Status().Peers[0]
		checkHosts := func(want, absent string) {
			t.Helper()
			if _, err := f.Update(c.nodes[0].Names()); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(f.Path)
			if err != nil || !strings.Contains(string(data), want+".vlan") || strings.Contains(string(data), absent+".vlan") {
				t.Fatalf("hosts %q, %v", data, err)
			}
		}
		checkHosts("n1", "studio")
		since := time.Now()
		c.serveNamed(map[int]string{1: "studio"}, 0, 1)
		time.Sleep(10 * time.Second)
		c.want(0, paths{"studio": node.PathDirect})
		c.want(1, paths{"n0": node.PathDirect})
		checkHosts("studio", "n1")
		peer := c.nodes[0].Status().Peers[0]
		if peer.IP != before.IP || peer.Key != before.Key || c.nodes[1].Status().Name != "studio" {
			t.Fatal("identity or address changed, or local name did not update")
		}
		for i, name := range []string{"studio", "n0"} {
			if changes := after(history(t, c.nodes[i], name), since); len(changes) > 0 {
				t.Errorf("path to %s changed: %v", name, changes)
			}
		}
	})
}
