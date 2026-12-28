// Package userspace is the end of the tunnel for a node that may not create a network
// interface. It contains a TCP/IP stack of its own, so that it needs no rights, but the
// other programs of the machine have to go through the node. See docs/design.md, section 5.
package userspace

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"sync"
	"syscall"
	"time"

	"golang.zx2c4.com/wireguard/tun"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/icmp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/waiter"

	"github.com/zephyr-zdz/vlan/internal/pipe"
)

const (
	nic         = 1
	queueLen    = 1024            // packets on their way out
	maxOpening  = 64              // connections that others are opening at the same time
	dialTimeout = 5 * time.Second // to a service on this machine
	// A device can disappear without a word. Its idle connections end after about 2 minutes.
	keepaliveIdle     = time.Minute
	keepaliveInterval = 15 * time.Second
	keepaliveCount    = 4
)

// Stack is a TUN device that ends in this process. Connections that others open to one of
// its ports go to the same port at 127.0.0.1. All other ports refuse them.
type Stack struct {
	mtu    int
	link   *channel.Endpoint
	stack  *stack.Stack
	events chan tun.Event
	ctx    context.Context // until Close
	cancel context.CancelFunc
	close  sync.Once
	ports  []uint16
	report Report
}

// Report is called for each connection to one of the ports. The error says why it could not
// be passed on.
type Report func(from netip.AddrPort, port uint16, err error)

// New returns a stack without an address, which answers nobody until Configure is called.
func New(mtu int, ports []uint16, report Report) (*Stack, error) {
	return newStack(mtu, ports, report, false)
}

func newStack(mtu int, ports []uint16, report Report, restricted bool) (*Stack, error) {
	s := &Stack{
		mtu:  mtu,
		link: channel.New(queueLen, uint32(mtu), ""),
		stack: stack.New(stack.Options{
			NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol},
			TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, icmp.NewProtocol4},
			HandleLocal:        !restricted,
		}),
		events: make(chan tun.Event),
		ports:  ports,
		report: report,
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	sack, moderate := tcpip.TCPSACKEnabled(true), tcpip.TCPModerateReceiveBufferOption(true)
	for _, option := range []tcpip.SettableTransportProtocolOption{&sack, &moderate} {
		if err := s.stack.SetTransportProtocolOption(tcp.ProtocolNumber, option); err != nil {
			s.Close()
			return nil, fmt.Errorf("set up the network stack: %v", err)
		}
	}
	if !restricted {
		s.stack.SetTransportProtocolHandler(tcp.ProtocolNumber, tcp.NewForwarder(s.stack, 0, maxOpening, s.accept).HandlePacket)
	}
	if err := s.stack.CreateNIC(nic, s.link); err != nil {
		s.Close()
		return nil, fmt.Errorf("set up the network stack: %v", err)
	}
	return s, nil
}

// Configure sets the address. Only the virtual network can be reached.
func (s *Stack) Configure(ip netip.Addr, network netip.Prefix) error {
	address := tcpip.AddressWithPrefix{Address: tcpip.AddrFrom4(ip.As4()), PrefixLen: network.Bits()}
	if err := s.stack.AddProtocolAddress(nic, tcpip.ProtocolAddress{
		Protocol: ipv4.ProtocolNumber, AddressWithPrefix: address,
	}, stack.AddressProperties{}); err != nil {
		return fmt.Errorf("set the address: %v", err)
	}
	s.stack.SetRouteTable([]tcpip.Route{{Destination: address.Subnet(), NIC: nic}})
	return nil
}

// Dial opens a TCP connection to another device.
func (s *Stack) Dial(ctx context.Context, to netip.AddrPort) (pipe.Conn, error) {
	fail := func(err error) (pipe.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Addr: net.TCPAddrFromAddrPort(to), Err: err}
	}
	if !to.Addr().Is4() {
		return fail(syscall.EAFNOSUPPORT)
	}
	var queue waiter.Queue
	endpoint, problem := s.stack.NewEndpoint(tcp.ProtocolNumber, ipv4.ProtocolNumber, &queue)
	if problem != nil {
		return fail(errors.New(problem.String()))
	}
	entry, ready := waiter.NewChannelEntry(waiter.WritableEvents | waiter.EventErr | waiter.EventHUp)
	queue.EventRegister(&entry)
	defer queue.EventUnregister(&entry)
	problem = endpoint.Connect(tcpip.FullAddress{NIC: nic, Addr: tcpip.AddrFrom4(to.Addr().As4()), Port: to.Port()})
	if _, started := problem.(*tcpip.ErrConnectStarted); started {
		select {
		case <-ctx.Done():
			endpoint.Close()
			return fail(ctx.Err())
		case <-s.ctx.Done():
			endpoint.Close()
			return fail(net.ErrClosed)
		case <-ready:
		}
		problem = endpoint.LastError()
	}
	if problem != nil {
		endpoint.Close()
		return fail(systemError(problem))
	}
	keepAlive(endpoint)
	return gonet.NewTCPConn(&queue, endpoint), nil
}

// systemError returns the error that the operating system would give, where that matters.
func systemError(problem tcpip.Error) error {
	switch problem.(type) {
	case *tcpip.ErrConnectionRefused:
		return syscall.ECONNREFUSED
	case *tcpip.ErrTimeout:
		return os.ErrDeadlineExceeded
	}
	return errors.New(problem.String())
}

// accept handles a connection that another device opens. It answers only after the service
// did, so that a service that does not run looks the same as without this stack.
func (s *Stack) accept(request *tcp.ForwarderRequest) {
	id := request.ID()
	if !slices.Contains(s.ports, id.LocalPort) {
		request.Complete(true)
		return
	}
	from := netip.AddrPortFrom(netip.AddrFrom4(id.RemoteAddress.As4()), id.RemotePort)
	dialer := net.Dialer{Timeout: dialTimeout}
	service, err := dialer.DialContext(s.ctx, "tcp4", netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), id.LocalPort).String())
	if err != nil {
		request.Complete(true)
		s.report(from, id.LocalPort, err)
		return
	}
	var queue waiter.Queue
	endpoint, problem := request.CreateEndpoint(&queue)
	if problem != nil {
		request.Complete(true)
		service.Close()
		s.report(from, id.LocalPort, errors.New(problem.String()))
		return
	}
	request.Complete(false)
	keepAlive(endpoint)
	s.report(from, id.LocalPort, nil)
	_ = pipe.Join(s.ctx, gonet.NewTCPConn(&queue, endpoint), service.(*net.TCPConn)) // either side may go away
}

func keepAlive(endpoint tcpip.Endpoint) {
	idle, interval := tcpip.KeepaliveIdleOption(keepaliveIdle), tcpip.KeepaliveIntervalOption(keepaliveInterval)
	// These cannot fail for TCP, and a connection works without them.
	_ = endpoint.SetSockOpt(&idle)
	_ = endpoint.SetSockOpt(&interval)
	_ = endpoint.SetSockOptInt(tcpip.KeepaliveCountOption, keepaliveCount)
	endpoint.SocketOptions().SetKeepAlive(true)
}

// Read returns packets for other devices. It waits for the first one only.
func (s *Stack) Read(bufs [][]byte, sizes []int, offset int) (int, error) {
	packet := s.link.ReadContext(s.ctx)
	if packet == nil {
		return 0, os.ErrClosed
	}
	n := 0
	for packet != nil {
		view := packet.ToView()
		packet.DecRef()
		sizes[n] = copy(bufs[n][offset:], view.AsSlice())
		view.Release()
		if n++; n == len(bufs) {
			break
		}
		packet = s.link.Read()
	}
	return n, nil
}

// Write accepts packets from other devices.
func (s *Stack) Write(bufs [][]byte, offset int) (int, error) {
	for _, buf := range bufs {
		packet := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithData(buf[offset:])})
		s.link.InjectInbound(ipv4.ProtocolNumber, packet)
		packet.DecRef()
	}
	return len(bufs), nil
}

// Close ends all connections.
func (s *Stack) Close() error {
	s.close.Do(func() {
		s.cancel()
		s.stack.Close()
		s.link.Close()
		close(s.events)
	})
	return nil
}

func (s *Stack) File() *os.File           { return nil }
func (s *Stack) MTU() (int, error)        { return s.mtu, nil }
func (s *Stack) Name() (string, error)    { return "", nil } // there is no interface
func (s *Stack) Events() <-chan tun.Event { return s.events }
func (s *Stack) BatchSize() int           { return 1 }
