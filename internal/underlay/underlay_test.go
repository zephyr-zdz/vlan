package underlay

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

var (
	server = netip.MustParseAddr("203.0.113.5")
	fake   = netip.MustParseAddr("198.18.0.7")
	inside = netip.MustParseAddr("10.1.2.3")
)

func TestFind(t *testing.T) {
	for name, test := range map[string]struct {
		routes  map[netip.Addr]string
		servers []netip.Addr
		want    Way
	}{
		"no proxy":                   {map[netip.Addr]string{probe: "en0", server: "en0"}, []netip.Addr{server}, Way{}},
		"no network":                 {nil, []netip.Addr{server}, Way{}},
		"everything":                 {map[netip.Addr]string{probe: "utun7", server: "utun7"}, []netip.Addr{server}, Way{"utun7", "en0"}},
		"everything but the server":  {map[netip.Addr]string{probe: "utun7", server: "en0"}, []netip.Addr{server}, Way{"utun7", "en0"}},
		"server not yet known":       {map[netip.Addr]string{probe: "utun7"}, nil, Way{"utun7", "en0"}},
		"made-up address":            {map[netip.Addr]string{probe: "utun7", fake: "utun7"}, []netip.Addr{fake}, Way{"utun7", "en0"}},
		"server inside the VPN":      {map[netip.Addr]string{probe: "utun7", inside: "utun7"}, []netip.Addr{inside}, Way{}},
		"server inside, split VPN":   {map[netip.Addr]string{probe: "en0", inside: "utun7"}, []netip.Addr{inside}, Way{}},
		"server in the same network": {map[netip.Addr]string{probe: "utun7", inside: "en0"}, []netip.Addr{inside}, Way{"utun7", "en0"}},
		"server on this machine":     {map[netip.Addr]string{probe: "utun7", inside: "lo0"}, []netip.Addr{inside}, Way{Proxy: "utun7"}},
	} {
		s := system{outgoing: func(ip netip.Addr) string { return test.routes[ip] }, physical: func() string { return "en0" }}
		if got := find(s, test.servers); got != test.want {
			t.Errorf("%s: got %+v, want %+v", name, got, test.want)
		}
	}
}

// machine is a computer whose proxy and network the test controls.
type machine struct {
	Keeper
	proxy, network string
	reached        bool
	bound          []string // every call
	bindError      error
	changes        int
	now            time.Time
}

func newMachine() *machine {
	m := &machine{network: "en0", reached: true, now: time.Unix(1e9, 0)}
	m.Log = slog.New(slog.DiscardHandler)
	m.Reached = func() bool { return m.reached }
	m.Changed = func() { m.changes++ }
	m.system = system{
		outgoing: func(netip.Addr) string {
			if m.proxy != "" {
				return m.proxy
			}
			return m.network
		},
		physical: func() string { return m.network },
		bind:     func(name string) error { m.bound = append(m.bound, name); return m.bindError },
	}
	return m
}

// after checks once more when some time has passed.
func (m *machine) after(d time.Duration) Way {
	m.now = m.now.Add(d)
	m.check(m.now)
	return m.Way()
}

func (m *machine) lastBound() string { return m.bound[len(m.bound)-1] }

func TestKeeperFollows(t *testing.T) {
	m := newMachine()
	if way := m.after(0); way != (Way{}) || len(m.bound) != 0 || m.changes != 0 {
		t.Errorf("without a proxy: %+v, bound %q, %d changes", way, m.bound, m.changes)
	}
	m.proxy = "utun7"
	if way := m.after(checkEvery); way != (Way{"utun7", "en0"}) || m.lastBound() != "en0" || m.changes != 1 {
		t.Errorf("with a proxy: %+v, bound %q, %d changes", way, m.bound, m.changes)
	}
	if m.after(time.Hour); m.changes != 1 {
		t.Error("told about a change without one")
	}
	m.network = "en5"
	if way := m.after(checkEvery); way.Bypass != "en5" || m.lastBound() != "en5" || m.changes != 2 {
		t.Errorf("on another network: %+v, bound %q, %d changes", way, m.bound, m.changes)
	}
	m.network = ""
	if way := m.after(checkEvery); way != (Way{Proxy: "utun7"}) || m.lastBound() != "" {
		t.Errorf("without a network: %+v, bound %q", way, m.bound)
	}
	m.network, m.proxy = "en0", ""
	m.after(checkEvery)
	calls := len(m.bound)
	if way := m.after(checkEvery); way != (Way{}) || m.lastBound() != "" || len(m.bound) != calls {
		t.Errorf("after the proxy: %+v, bound %q", way, m.bound)
	}
}

func TestKeeperGivesUp(t *testing.T) {
	m := newMachine()
	m.proxy, m.reached = "utun7", false
	m.after(0)
	if way := m.after(patience - time.Second); way.Bypass != "en0" {
		t.Error("gave up too soon")
	}
	if way := m.after(time.Second); way != (Way{Proxy: "utun7"}) || m.lastBound() != "" {
		t.Errorf("still past the proxy: %+v, bound %q", way, m.bound)
	}
	if way := m.after(holdFor - time.Second); way.Bypass != "" {
		t.Error("tried again too soon")
	}
	if way := m.after(time.Second); way.Bypass != "en0" {
		t.Error("did not try again")
	}
	if way := m.after(patience); way.Bypass != "" {
		t.Error("did not give up again")
	}
	m.network = "en5"
	if way := m.after(checkEvery); way.Bypass != "en5" {
		t.Error("did not try another network at once")
	}
	m.reached = true
	if way := m.after(time.Hour); way.Bypass != "en5" {
		t.Error("gave up a way that works")
	}
}

func TestKeeperChangesNothing(t *testing.T) {
	m := newMachine()
	m.proxy, m.Off = "utun7", true
	if way := m.after(0); way != (Way{Proxy: "utun7"}) || len(m.bound) != 0 || m.changes != 0 {
		t.Errorf("switched off: %+v, bound %q, %d changes", way, m.bound, m.changes)
	}
	m = newMachine()
	m.proxy, m.bindError = "utun7", errors.New("no")
	if way := m.after(0); way != (Way{Proxy: "utun7"}) || m.changes != 0 {
		t.Errorf("bind fails: %+v, %d changes", way, m.changes)
	}
}

// TestKeeperLetsGo does not leave the socket tied to an interface when another one fails.
func TestKeeperLetsGo(t *testing.T) {
	for _, stuck := range []bool{false, true} { // whether letting go fails at first too
		m := newMachine()
		m.proxy = "utun7"
		tied, broken := "", false
		m.system.bind = func(name string) error {
			if broken && (name != "" || stuck) {
				return errors.New("no")
			}
			tied = name
			return nil
		}
		m.after(0)
		m.network, broken = "en5", true
		if way := m.after(checkEvery); way.Bypass != "" || !stuck && tied != "" {
			t.Errorf("stuck %v: %+v, tied to %q", stuck, way, tied)
		}
		m.proxy, broken = "", false
		if way := m.after(checkEvery); way != (Way{}) || tied != "" {
			t.Errorf("stuck %v, after the proxy: %+v, tied to %q", stuck, way, tied)
		}
	}
}

func TestLookup(t *testing.T) {
	past := Way{"utun7", "en0"}
	no := errors.New("no such host")
	for name, test := range map[string]struct {
		way         Way
		host        string
		system      []netip.Addr
		systemError error
		direct      []netip.Addr
		want        netip.Addr
	}{
		"no proxy":              {Way{}, "vps.example.com", []netip.Addr{inside}, nil, []netip.Addr{server}, inside},
		"real answer":           {past, "vps.example.com", []netip.Addr{server}, nil, nil, server},
		"made-up answer":        {past, "vps.example.com", []netip.Addr{fake}, nil, []netip.Addr{server}, server},
		"made up, no other":     {past, "vps.example.com", []netip.Addr{fake}, nil, nil, netip.Addr{}},
		"no answer":             {past, "vps.example.com", nil, no, []netip.Addr{server}, server},
		"known only to the VPN": {past, "vps.corp", []netip.Addr{inside}, nil, nil, inside},
		"address":               {past, "10.1.2.3", []netip.Addr{inside}, nil, []netip.Addr{server}, inside},
		"nobody knows":          {past, "vps.example.com", nil, no, nil, netip.Addr{}},
	} {
		s := system{
			lookup: func(context.Context, string, string) ([]netip.Addr, error) { return test.system, test.systemError },
			lookupPast: func(_ context.Context, name, _, _ string) ([]netip.Addr, error) {
				if name != "en0" {
					t.Errorf("%s: asked through %q", name, name)
				}
				if test.direct == nil {
					return nil, no
				}
				return test.direct, nil
			},
		}
		got, err := test.way.lookup(t.Context(), s, "ip", test.host)
		if test.want.IsValid() && (err != nil || !slices.Equal(got, []netip.Addr{test.want})) || !test.want.IsValid() && err == nil {
			t.Errorf("%s: got %v, %v", name, got, err)
		}
	}
}

// TestServerIsLearned finds out that the server is inside the VPN only after the start.
func TestServerIsLearned(t *testing.T) {
	m := newMachine()
	m.proxy, m.learned = "utun7", make(chan struct{}, 1)
	if way := m.after(0); way.Bypass != "en0" {
		t.Errorf("before: %+v", way)
	}
	for range 2 {
		if _, err := m.LookupServer(t.Context(), "ip", inside.String()); err != nil {
			t.Fatal(err)
		}
	}
	if len(m.learned) != 1 {
		t.Error("the new address of the server does not lead to a check")
	}
	if way := m.after(0); way != (Way{}) || m.lastBound() != "" {
		t.Errorf("after: %+v, bound %q", way, m.bound)
	}
}

// TestLookupPastSilentServer has a VPN whose DNS server never answers.
func TestLookupPastSilentServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := system{
			lookup: func(ctx context.Context, _, _ string) ([]netip.Addr, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
			lookupPast: func(ctx context.Context, _, _, _ string) ([]netip.Addr, error) {
				return []netip.Addr{server}, ctx.Err()
			},
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second) // as the node has it
		defer cancel()
		got, err := Way{"utun7", "en0"}.lookup(ctx, s, "ip", "vps.example.com")
		if err != nil || !slices.Equal(got, []netip.Addr{server}) {
			t.Errorf("got %v, %v", got, err)
		}
	})
}

func TestPrimary(t *testing.T) {
	for output, want := range map[string]string{
		"   REACH : flags 0x3\n\nNetwork interfaces: utun13 en0 utun11\n": "en0",
		"Network interfaces: en5 en0\n":                                   "en5",
		"Network interfaces: utun3\n":                                     "",
		"":                                                                "",
	} {
		if got := primary(output); got != want {
			t.Errorf("%q: got %q, want %q", output, got, want)
		}
	}
}

func TestNameservers(t *testing.T) {
	const output = `DNS configuration

resolver #1
  nameserver[0] : 198.18.0.2
  if_index : 11 (en0)

DNS configuration (for scoped queries)

resolver #1
  search domain[0] : lan
  nameserver[0] : 2001:db8::1
  nameserver[1] : 192.168.50.1
  if_index : 11 (en0)
  flags    : Scoped, Request A records

resolver #2
  nameserver[0] : 198.18.0.2
  if_index : 64 (utun13)
`
	want := []netip.Addr{netip.MustParseAddr("2001:db8::1"), netip.MustParseAddr("192.168.50.1")}
	if got := nameservers(output, "en0"); !slices.Equal(got, want) {
		t.Errorf("got %v", got)
	}
	if got := nameservers(output, "en1"); len(got) != 0 {
		t.Errorf("got %v for an interface without any", got)
	}
}
