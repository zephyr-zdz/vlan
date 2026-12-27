package allowance

import (
	"bytes"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

var scope = Scope{Node: wire.Key{1}, Server: wire.Key{2}, Network: netip.MustParsePrefix("10.77.0.0/24"), Profile: "nas"}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func fresh(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ledger")
	must(t, Create(path, scope))
	return path
}

func TestProvisionAndExclusion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "budget")
	if _, _, err := restore(path, scope); err != ErrStorage {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("implicitly provisioned a ledger")
	}
	must(t, Create(path, scope))
	if Create(path, scope) == nil {
		t.Fatal("reinitialized an existing ledger")
	}
	for i := range 4 {
		s := scope
		switch i {
		case 0:
			s.Node[1]++
		case 1:
			s.Server[1]++
		case 2:
			s.Network = netip.MustParsePrefix("10.1.0.0/24")
		case 3:
			s.Profile += "2"
		}
		if _, _, err := restore(path, s); err != ErrStorage {
			t.Fatal(i, err)
		}
	}
	data, err := os.ReadFile(path)
	must(t, err)
	if bytes.Contains(data, scope.Node[:]) || bytes.Contains(data, scope.Server[:]) || bytes.Contains(data, []byte(scope.Profile)) {
		t.Fatal("stored profile identifiers in clear")
	}
	l, _, err := restore(path, scope)
	must(t, err)
	if _, _, err := restore(path, scope); err != ErrBusy {
		t.Fatal(err)
	}
	must(t, l.close())
}

func TestInvalidLedger(t *testing.T) {
	path := fresh(t)
	good, err := os.ReadFile(path)
	must(t, err)
	bad := bytes.Clone(good)
	bad[35] ^= 1
	for _, data := range [][]byte{nil, good[:len(good)-1], append(bytes.Clone(good), 0), bad} {
		must(t, os.WriteFile(path, data, 0600))
		if _, _, err := restore(path, scope); err != ErrStorage {
			t.Fatal(err)
		}
		got, err := os.ReadFile(path)
		must(t, err)
		if !bytes.Equal(data, got) {
			t.Fatal("overwrote invalid ledger")
		}
	}
	// An intact checksum does not excuse impossible values.
	must(t, os.WriteFile(path, good, 0600))
	l, err := lock(path, scope, false)
	must(t, err)
	must(t, l.save(record{ID: scope.id(), Hour: -1}))
	must(t, l.close())
	if _, _, err := restore(path, scope); err != ErrStorage {
		t.Fatal(err)
	}
}
