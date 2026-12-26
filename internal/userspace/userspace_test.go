package userspace

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/netip"
	"syscall"
	"testing"
	"time"
)

var network = netip.MustParsePrefix("10.77.0.0/24")

type report struct {
	from netip.AddrPort
	port uint16
	err  error
}

// pair returns two stacks that are connected with each other. The second one passes on
// connections to the given ports.
func pair(t *testing.T, ports ...uint16) (a, b *Stack, reports chan report) {
	t.Helper()
	reports = make(chan report, 10)
	var stacks [2]*Stack
	for i := range stacks {
		s, err := New(1280, ports[:i*len(ports)], func(from netip.AddrPort, port uint16, err error) { reports <- report{from, port, err} })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		stacks[i] = s
	}
	carry := func(from, to *Stack) {
		const offset = 16 // WireGuard needs some space too
		bufs, sizes := make([][]byte, 8), make([]int, 8)
		for i := range bufs {
			bufs[i] = make([]byte, 2000)
		}
		for {
			n, err := from.Read(bufs, sizes, offset)
			if err != nil {
				return
			}
			for i := range n {
				if _, err := to.Write([][]byte{bufs[i][:offset+sizes[i]]}, offset); err != nil {
					return
				}
			}
		}
	}
	go carry(stacks[0], stacks[1])
	go carry(stacks[1], stacks[0])
	for i, s := range stacks {
		if err := s.Configure(netip.AddrFrom4([4]byte{10, 77, 0, byte(i + 2)}), network); err != nil {
			t.Fatal(err)
		}
	}
	return stacks[0], stacks[1], reports
}

// echo is a service that answers only after the client has said everything.
func echo(t *testing.T) (port uint16, stop func()) {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				if data, err := io.ReadAll(conn); err == nil {
					_, _ = conn.Write(data)
				}
			}()
		}
	}()
	return listener.Addr().(*net.TCPAddr).AddrPort().Port(), func() { listener.Close() }
}

func TestConnections(t *testing.T) {
	port, stop := echo(t)
	hidden, _ := echo(t)
	a, _, reports := pair(t, port)
	at := func(port uint16) netip.AddrPort { return netip.AddrPortFrom(netip.MustParseAddr("10.77.0.3"), port) }
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	conn, err := a.Dial(ctx, at(port))
	if err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 256<<10) // gVisor is very slow with the race detector
	_, _ = rand.Read(data)
	go func() {
		_, _ = conn.Write(data)
		_ = conn.CloseWrite()
	}()
	if got, err := io.ReadAll(conn); err != nil || !bytes.Equal(got, data) {
		t.Errorf("got %d bytes back, %v", len(got), err)
	}
	conn.Close()
	if r := <-reports; r.err != nil || r.port != port || r.from.Addr() != netip.MustParseAddr("10.77.0.2") {
		t.Errorf("reported %+v", r)
	}

	// Something listens there, but only for this machine.
	if _, err := a.Dial(ctx, at(hidden)); !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("a port that is not in the list: %v", err)
	}
	if len(reports) > 0 {
		t.Errorf("reported %+v", <-reports)
	}
	// Whoever connects should see that the service does not run.
	stop()
	if _, err := a.Dial(ctx, at(port)); !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("a service that was stopped: %v", err)
	}
	if r := <-reports; r.err == nil {
		t.Errorf("reported %+v", r)
	}
	if _, err := a.Dial(ctx, netip.MustParseAddrPort("192.0.2.1:80")); err == nil {
		t.Error("left the virtual network")
	}
}

func TestNobodyThere(t *testing.T) {
	a, _, _ := pair(t)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := a.Dial(ctx, netip.MustParseAddrPort("10.77.0.9:80")); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v", err)
	}
}

func TestClose(t *testing.T) {
	port, _ := echo(t)
	a, b, _ := pair(t, port)
	conn, err := a.Dial(t.Context(), netip.AddrPortFrom(netip.MustParseAddr("10.77.0.3"), port))
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		_, err := conn.Read(make([]byte, 1))
		ended <- err
	}()
	for _, s := range []*Stack{a, b, a} { // twice is harmless
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}
	select {
	case err := <-ended:
		if err == nil {
			t.Error("read something")
		}
	case <-time.After(5 * time.Second):
		t.Error("the connection goes on")
	}
	if _, err := a.Read([][]byte{make([]byte, 2000)}, make([]int, 1), 0); err == nil {
		t.Error("read a packet from a closed stack")
	}
	if _, open := <-a.Events(); open {
		t.Error("the events go on")
	}
}
