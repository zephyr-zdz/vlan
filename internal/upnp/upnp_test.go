package upnp

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

const rootXML = `<?xml version="1.0"?><root xmlns="urn:schemas-upnp-org:device-1-0"><device>
<friendlyName>My ` + "\u202e" + `Router</friendlyName><deviceList><device><deviceList><device><serviceList><service>
<serviceType>urn:schemas-upnp-org:service:WANIPConnection:1</serviceType><controlURL>%s</controlURL>
</service></serviceList></device></deviceList></device></deviceList></device></root>`

// router is a small imitation of one.
type router struct {
	*httptest.Server
	mu       sync.Mutex
	control  string
	external string
	refuse   int               // AddPortMapping fails with this code
	ports    map[string]string // external port to address and port of the device
	lease    string
}

func newRouter(t *testing.T) *router {
	r := &router{control: "/control", external: "203.0.113.7", ports: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /root.xml", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintf(w, rootXML, r.control) })
	mux.HandleFunc("POST /control", r.serve)
	r.Server = httptest.NewServer(mux)
	t.Cleanup(r.Close)
	return r
}

func (r *router) serve(w http.ResponseWriter, request *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	data, _ := io.ReadAll(request.Body)
	field := func(name string) string {
		if m := regexp.MustCompile("<" + name + ">([^<]*)</" + name + ">").FindSubmatch(data); m != nil {
			return string(m[1])
		}
		return ""
	}
	fail := func(code int) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprintf(w, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><s:Fault><detail>`+
			`<UPnPError xmlns="urn:schemas-upnp-org:control-1-0"><errorCode>%d</errorCode><errorDescription>No</errorDescription></UPnPError>`+
			`</detail></s:Fault></s:Body></s:Envelope>`, code)
	}
	_, action, _ := strings.Cut(strings.Trim(request.Header.Get("SOAPAction"), `"`), "#")
	port, answer := field("NewExternalPort"), ""
	switch action {
	case "GetExternalIPAddress":
		answer = "<NewExternalIPAddress>" + r.external + "</NewExternalIPAddress>"
	case "GetSpecificPortMappingEntry":
		client, internal, ok := strings.Cut(r.ports[port], ":")
		if !ok {
			fail(noSuchEntry)
			return
		}
		answer = "<NewInternalPort>" + internal + "</NewInternalPort><NewInternalClient>" + client + "</NewInternalClient>"
	case "AddPortMapping":
		if r.refuse != 0 {
			fail(r.refuse)
			return
		}
		r.ports[port], r.lease = field("NewInternalClient")+":"+field("NewInternalPort"), field("NewLeaseDuration")
	case "DeletePortMapping":
		delete(r.ports, port)
	default:
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	fmt.Fprintf(w, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:%sResponse xmlns:u="x">%s</u:%[1]sResponse></s:Body></s:Envelope>`, action, answer)
}

// find finds the router as if it were in the local network.
func (r *router) find(t *testing.T) *Router {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	go func() {
		buf := make([]byte, 2000)
		for {
			_, src, err := conn.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			for _, location := range []string{"http://192.0.2.1", r.URL} { // the first one is another host
				conn.WriteToUDPAddrPort([]byte("HTTP/1.1 200 OK\r\nLOCATION: "+location+"/root.xml\r\n\r\n"), src)
			}
		}
	}()
	return find(t.Context(), conn.LocalAddr().(*net.UDPAddr).AddrPort())
}

func TestFind(t *testing.T) {
	r := newRouter(t)
	found := r.find(t)
	if found == nil || found.Name != "My Router" {
		t.Fatalf("got %+v", found)
	}
	if ip, err := found.External(t.Context()); err != nil || ip.String() != "203.0.113.7" {
		t.Errorf("got %v, %v", ip, err)
	}
	r.control = "http://192.0.2.1/control" // another host must not be asked
	if found := r.find(t); found != nil {
		t.Errorf("got %+v", found)
	}
}

func TestOpen(t *testing.T) {
	r := newRouter(t)
	found := r.find(t)
	for range 2 { // the second time extends the lease
		if err := found.open(t.Context(), 5000, 6000, time.Hour); err != nil || r.ports["5000"] != "127.0.0.1:6000" || r.lease != "3600" {
			t.Fatalf("got %v, %v, lease %s", err, r.ports, r.lease)
		}
	}
	if err := found.open(t.Context(), 5000, 6001, time.Hour); !errors.Is(err, errTaken) || r.ports["5000"] != "127.0.0.1:6000" {
		t.Errorf("took a port from another program: %v, %v", err, r.ports)
	}
	r.refuse = conflict
	if err := found.open(t.Context(), 5001, 6000, time.Hour); !errors.Is(err, errTaken) {
		t.Errorf("got %v", err)
	}
	r.refuse = 725
	var refusal *Error
	if err := found.open(t.Context(), 5001, 6000, time.Hour); !errors.As(err, &refusal) || refusal.Code != 725 {
		t.Errorf("got %v", err)
	}
	for range 2 { // closing a closed port is no failure
		if err := found.close(t.Context(), 5000, 6000); err != nil || len(r.ports) != 0 {
			t.Errorf("got %v, %v", err, r.ports)
		}
	}
}

func TestKeeper(t *testing.T) {
	r := newRouter(t)
	r.ports["6000"] = "192.168.1.9:6000" // of another device
	found := r.find(t)
	var opened []netip.AddrPort
	local := []netip.AddrPort{netip.MustParseAddrPort("192.168.1.2:6000")}
	k := &Keeper{
		Port: 6000, Local: func() []netip.AddrPort { return local }, Log: slog.New(slog.DiscardHandler),
		Opened: func(a netip.AddrPort) { opened = append(opened, a) },
		find:   func(context.Context) *Router { return found },
	}
	check := func(want bool, changes int) {
		t.Helper()
		if got := k.update(t.Context()); got != want || len(opened) != changes {
			t.Fatalf("got %v and changes %v", got, opened)
		}
	}
	check(true, 1)
	check(true, 1)
	public := opened[0]
	if public.Addr().String() != r.external || public.Port() == 6000 || r.ports[number(int(public.Port()))] != "127.0.0.1:6000" || len(r.ports) != 2 {
		t.Errorf("got %v, %v", public, r.ports)
	}
	r.external = "100.64.0.9" // a second NAT, of the provider
	check(false, 2)
	r.external = "203.0.113.8"
	check(true, 3)
	local[0] = netip.MustParseAddrPort("203.0.113.9:6000") // no router in between
	check(false, 4)
	if opened[1].IsValid() || !opened[2].IsValid() || opened[3].IsValid() {
		t.Errorf("got %v", opened)
	}
	local[0] = netip.MustParseAddrPort("192.168.1.2:6000")

	// Run closes the port at the end.
	ctx, cancel := context.WithCancel(t.Context())
	k.Opened = func(a netip.AddrPort) {
		if a.IsValid() {
			cancel()
		}
	}
	k.Run(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.ports) != 1 || r.ports["6000"] != "192.168.1.9:6000" {
		t.Errorf("got %v", r.ports)
	}
}

func TestKeeperMovesWithSameAddress(t *testing.T) {
	first, second := newRouter(t), newRouter(t)
	second.external = "203.0.113.8"
	oldRouter, newRouter := first.find(t), second.find(t)
	parent, cancel := context.WithCancel(t.Context())
	opened := make(chan netip.AddrPort, 8)
	started, release := make(chan struct{}), make(chan struct{})
	k := Keeper{
		Port: 6000, Log: slog.New(slog.DiscardHandler),
		Local:  func() []netip.AddrPort { return []netip.AddrPort{netip.MustParseAddrPort("192.168.1.2:6000")} },
		Opened: func(a netip.AddrPort) { opened <- a },
	}
	calls := 0
	k.find = func(ctx context.Context) *Router {
		calls++
		switch calls {
		case 1:
			return oldRouter
		case 2:
			close(started)
			select {
			case <-release:
			case <-parent.Done():
				return nil
			}
			if ctx.Err() == nil {
				t.Error("old discovery was not cancelled")
			}
			// An operation can finish just as it is being cancelled.
			k.set(netip.MustParseAddrPort("203.0.113.9:6000"), "stale")
			return oldRouter
		default:
			return newRouter
		}
	}
	done := make(chan struct{})
	go func() { defer close(done); k.Run(parent) }()
	defer func() { cancel(); <-done }()
	want := func(endpoint string) {
		t.Helper()
		var expected netip.AddrPort
		if endpoint != "" {
			expected = netip.MustParseAddrPort(endpoint)
		}
		select {
		case got := <-opened:
			if got != expected {
				t.Fatalf("published %v, want %v", got, expected)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no update for %v", expected)
		}
	}
	want("203.0.113.7:6000")
	k.Moved()
	want("") // withdraw before the next discovery returns
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("did not start another discovery")
	}
	for range 100 {
		k.Moved()
	}
	close(release)
	want("203.0.113.8:6000")
	cancel()
	<-done
	if calls != 3 || len(opened) != 0 {
		t.Fatalf("%d discoveries, %d unexpected announcements", calls, len(opened))
	}
	first.mu.Lock()
	defer first.mu.Unlock()
	second.mu.Lock()
	defer second.mu.Unlock()
	if len(first.ports) != 1 || len(second.ports) != 0 {
		t.Error("shutdown must close only the current router's port")
	}
}

func TestGateways(t *testing.T) {
	if binary.NativeEndian.Uint16([]byte{1, 0}) != 1 {
		t.Skip("the table is from a little-endian machine")
	}
	const table = "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\n" +
		"wlan0\t00000000\t0132A8C0\t0003\t0\t0\t600\t00000000\n" +
		"eth0\t00000000\t0132A8C0\t0003\t0\t0\t100\t00000000\n" +
		"ppp0\t00000000\t00000000\t0001\t0\t0\t50\t00000000\n" +
		"wlan0\t0032A8C0\t00000000\t0001\t0\t0\t600\t00FFFFFF\n"
	if got := fmt.Sprint(gateways(table)); got != "[192.168.50.1]" {
		t.Errorf("got %s", got)
	}
}

func TestKeeperFailedRediscovery(t *testing.T) {
	first, second := newRouter(t), newRouter(t)
	found := first.find(t)
	k := Keeper{
		Port: 6000, Log: slog.New(slog.DiscardHandler),
		Local:  func() []netip.AddrPort { return []netip.AddrPort{netip.MustParseAddrPort("192.168.1.2:6000")} },
		find:   func(context.Context) *Router { return found },
		Opened: func(netip.AddrPort) {},
	}
	if !k.update(t.Context()) {
		t.Fatal("initial mapping failed")
	}
	first.external = "100.64.0.9" // renewal fails, so discover another router
	found = second.find(t)
	second.external = "100.64.0.10"
	second.ports["6000"] = "192.168.1.22:6000"
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	k.Opened = func(p netip.AddrPort) {
		if !p.IsValid() {
			cancel()
		}
	}
	k.Run(ctx)
	if k.router != found || k.last != 0 {
		t.Fatal("lease survived failed rediscovery")
	}
	second.mu.Lock()
	defer second.mu.Unlock()
	if second.ports["6000"] != "192.168.1.22:6000" {
		t.Fatal("deleted an unrelated mapping")
	}
}

func TestCloseReassignedPort(t *testing.T) {
	r := newRouter(t)
	found := r.find(t)
	if err := found.open(t.Context(), 5000, 6000, time.Hour); err != nil {
		t.Fatal(err)
	}
	r.ports["5000"] = "127.0.0.1:6001"
	if err := found.close(t.Context(), 5000, 6000); !errors.Is(err, errTaken) || r.ports["5000"] != "127.0.0.1:6001" {
		t.Fatalf("got %v, %v", err, r.ports)
	}
}

func TestLegacyLeaseSnapshot(t *testing.T) {
	r := newRouter(t)
	found := r.find(t)
	k := Keeper{Port: 6000, Log: slog.New(slog.DiscardHandler), Opened: func(netip.AddrPort) {},
		Local: func() []netip.AddrPort { return []netip.AddrPort{netip.MustParseAddrPort("192.168.1.2:6000")} },
		find:  func(context.Context) *Router { return found }}
	before := time.Now()
	if !k.update(t.Context()) {
		t.Fatal("no lease")
	}
	s, a := k.LeaseSnapshot()
	if s.Protocol != "upnp" || !a.IsValid() || s.Expires.Before(before.Add(lease)) || s.Expires.After(time.Now().Add(lease)) {
		t.Fatal(s)
	}
	r.mu.Lock()
	r.external = "100.64.0.1"
	r.mu.Unlock()
	if k.update(t.Context()) {
		t.Fatal("second NAT")
	}
	s, a = k.LeaseSnapshot()
	if a.IsValid() || !s.Expires.IsZero() || s.Reason != "no public address" {
		t.Fatal(s)
	}
}
