package node_test

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zephyr-zdz/vlan/internal/mailbox"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/simnet"
)

const mailboxURL = "https://mailbox.example/0123456789abcdefghijklmn"

var stunAddr = netip.MustParseAddrPort("203.0.113.3:1000")

// office does what the Worker does.
type office struct {
	mu       sync.Mutex
	closed   bool
	requests int
	posts    int
	senders  map[string]sender
}

type sender struct {
	messages map[string][]byte
	expires  time.Time
}

func (o *office) exchange(_ context.Context, url string, r mailbox.Request) (mailbox.Reply, error) {
	time.Sleep(50 * time.Millisecond)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.requests++
	if o.closed || url != mailboxURL {
		return mailbox.Reply{}, errors.New("closed")
	}
	if o.senders == nil {
		o.senders = map[string]sender{}
	}
	now := time.Now()
	if r.Messages != nil {
		o.posts++
		o.senders[string(r.Token)] = sender{r.Messages, now.Add(10 * time.Minute)}
	}
	var reply mailbox.Reply
	for token, s := range o.senders {
		if now.After(s.expires) {
			continue
		}
		reply.Stored = reply.Stored || token == string(r.Token)
		if m := s.messages[r.For]; m != nil {
			reply.Messages = append(reply.Messages, m)
		}
	}
	return reply, nil
}

func (o *office) set(change func(*office)) {
	o.mu.Lock()
	defer o.mu.Unlock()
	change(o)
}

// serveSTUN runs a STUN server for IPv4.
func (c *club) serveSTUN() {
	host := c.network.Host(stunAddr.Addr().String(), simnet.Open)
	c.t.Cleanup(func() { host.Close() })
	c.running.Go(func() {
		buf := make([]byte, 1500)
		for {
			size, src, err := host.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			answer := append([]byte{1, 1, 0, 12}, buf[4:size]...)
			answer = append(answer, 0, 0x20, 0, 8, 0, 1)
			answer = binary.BigEndian.AppendUint16(answer, src.Port()^0x2112)
			ip := src.Addr().As4()
			answer = binary.BigEndian.AppendUint32(answer, binary.BigEndian.Uint32(ip[:])^0x2112A442)
			host.WriteToUDPAddrPort(answer, src)
		}
	})
}

// Two devices behind NATs, one of which comes back with another address, cannot find
// each other without help.
func TestMailbox(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newClub(t, simnet.PortRestricted, simnet.PortRestricted)
		c.mailbox = mailboxURL
		c.serveSTUN()
		c.serve(0, 1)
		time.Sleep(10 * time.Minute)
		if c.office.requests != 0 {
			t.Errorf("%d requests while the server is there", c.office.requests)
		}
		c.serverDown()
		time.Sleep(time.Hour)
		c.want(0, paths{"n1": node.PathDirect})
		c.office.set(func(o *office) {
			if o.requests > 2*80 { // about one per minute and device
				t.Errorf("%d requests while everything is connected", o.requests)
			}
			o.requests = 0
		})

		c.ips[0] = "198.51.100.11"
		c.start(0, simnet.PortRestricted)
		// The other one looks into the mailbox seldom until it notices that this one is
		// gone.
		time.Sleep(30 * time.Second)
		c.want(0, paths{"n1": node.PathDirect})
		c.want(1, paths{"n0": node.PathDirect})

		// Both come back at the same time.
		c.ips[0], c.ips[1] = "198.51.100.21", "198.51.100.22"
		c.halt[1]()
		c.start(0, simnet.PortRestricted)
		c.start(1, simnet.PortRestricted)
		time.Sleep(20 * time.Second)
		c.want(0, paths{"n1": node.PathDirect})
		c.want(1, paths{"n0": node.PathDirect})

		c.serve(0, 1)
		time.Sleep(time.Minute)
		c.office.set(func(o *office) { o.requests = 0 })
		time.Sleep(10 * time.Minute)
		c.office.set(func(o *office) {
			if o.requests != 0 {
				t.Errorf("%d requests although the server is back", o.requests)
			}
		})
	})
}

func TestMailboxCosts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newClub(t, simnet.PortRestricted, simnet.PortRestricted, simnet.PortRestricted)
		c.mailbox = mailboxURL
		c.serveSTUN()
		c.serve(0, 1, 2)
		time.Sleep(20 * time.Second)
		c.serverDown()
		c.halt[2]() // so the others go on looking for it
		time.Sleep(10 * time.Minute)
		c.office.set(func(o *office) { o.requests, o.posts = 0, 0 })
		time.Sleep(time.Hour)
		c.office.set(func(o *office) {
			t.Logf("%d requests, %d with messages", o.requests, o.posts)
			if o.requests < 600 || o.requests > 730 || o.posts > 2*16 {
				t.Errorf("got %d requests, %d with messages, in an hour of two devices", o.requests, o.posts)
			}
			o.closed = true
		})
		c.ips[2] = "198.51.100.13"
		c.start(2, simnet.PortRestricted)
		time.Sleep(5 * time.Minute)
		c.want(2, paths{"n0": node.PathNone, "n1": node.PathNone})
		// The mailbox comes back, without what it had.
		c.office.set(func(o *office) { o.closed, o.senders = false, nil })
		time.Sleep(time.Minute)
		c.want(2, paths{"n0": node.PathDirect, "n1": node.PathDirect})
		c.want(0, paths{"n1": node.PathDirect, "n2": node.PathDirect})
	})
}

// Neither the operator of the mailbox nor a peer can do harm with bad messages.
func TestBadMail(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newClub(t, simnet.PortRestricted, simnet.PortRestricted)
		c.mailbox = mailboxURL
		c.serveSTUN()
		c.serve(0, 1)
		time.Sleep(20 * time.Second)
		stranger, err := identity(t).Channel(c.ids[0].Public())
		if err != nil {
			t.Fatal(err)
		}
		to := mailbox.ID(mailboxURL, c.ids[0].Public())
		for i, m := range [][]byte{nil, {}, []byte("VLN1"), make([]byte, 5000), stranger.Seal(11, []byte("{}"))} {
			c.office.exchange(context.Background(), mailboxURL, mailbox.Request{Token: []byte{byte(i)}, Messages: map[string][]byte{to: m}})
		}
		c.serverDown()
		c.halt[1]()
		time.Sleep(2 * time.Minute)
		c.want(0, paths{"n1": node.PathNone})
	})
}

// Devices tell each other their version and country.
func TestVersionAndCountry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newClub(t, simnet.PortRestricted, simnet.PortRestricted)
		var calls atomic.Int32
		c.locate = func(url string) (string, error) {
			if url != mailboxURL {
				t.Errorf("asked %q", url)
			}
			if calls.Add(1) <= 2 {
				return "", errors.New("on purpose") // once for each node
			}
			return "JP", nil
		}
		c.serve(0, 1)
		time.Sleep(time.Hour)
		if calls.Load() != 0 {
			t.Error("looked for the country without a mailbox")
		}
		c.mailbox = mailboxURL
		c.serve(0, 1)
		time.Sleep(5 * time.Minute)
		s := c.nodes[0].Status()
		if s.Version != "v1.0.0" || !s.BehindNAT || s.Country != "" || calls.Load() != 2 {
			t.Errorf("got %+v after %d calls", s, calls.Load())
		}
		if p := s.Peers[0]; p.Version != "v1.0.1" || p.Country != "" || p.Local || fmt.Sprint(p.Public) != "[198.51.100.2]" {
			t.Errorf("got %+v", p)
		}
		time.Sleep(time.Hour) // the second attempt succeeds, and there is no third
		if s := c.nodes[0].Status(); s.Country != "JP" || s.Peers[0].Country != "JP" || calls.Load() != 4 {
			t.Errorf("got %+v after %d calls", s, calls.Load())
		}
	})
}

// The others hear at once that the router opened a port.
func TestMappedPort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newClub(t, simnet.PortRestricted, simnet.PortRestricted)
		public := netip.MustParseAddrPort("198.51.100.77:4000")
		c.serve(0, 1)
		// While the first registration is on its way. Without a pause both could be sent at
		// the same instant of the simulated clock, and nodes ignore news that is not newer.
		time.Sleep(time.Millisecond)
		c.nodes[0].SetMapped(public)
		time.Sleep(20 * time.Second)
		check := func(want bool) {
			t.Helper()
			s, p := c.nodes[0].Status(), c.nodes[1].Status().Peers[0]
			if (s.Mapped == public) != want || slices.Contains(p.Public, public.Addr()) != want {
				t.Errorf("got %v and %v, want the port: %v", s.Mapped, p.Public, want)
			}
		}
		check(true)
		c.nodes[0].SetMapped(netip.AddrPort{})
		time.Sleep(time.Second)
		check(false)
		c.nodes[0].SetMapped(public)
		time.Sleep(time.Second)
		check(true)
		c.want(1, paths{"n0": node.PathDirect})
	})
}
