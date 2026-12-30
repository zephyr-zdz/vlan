package coord

import (
	"net"
	"net/netip"

	"golang.org/x/sys/unix"
)

// udpConn is used by a single goroutine, like the Server.
type udpConn struct {
	*net.UDPConn
	at  netip.Addr
	oob [128]byte // for the control messages of both families
}

// withArrival returns conn itself if the system does not tell where packets arrive.
func withArrival(conn *net.UDPConn) Conn {
	raw, err := conn.SyscallConn()
	if err != nil {
		return conn
	}
	var err4, err6 error
	// A socket for both families needs both options, and one for IPv4 refuses the second.
	if err := raw.Control(func(fd uintptr) {
		err4 = unix.SetsockoptInt(int(fd), unix.SOL_IP, unix.IP_PKTINFO, 1)
		err6 = unix.SetsockoptInt(int(fd), unix.SOL_IPV6, unix.IPV6_RECVPKTINFO, 1)
	}); err != nil || err4 != nil && err6 != nil {
		return conn
	}
	return &udpConn{UDPConn: conn}
}

func (c *udpConn) ReadFromUDPAddrPort(b []byte) (int, netip.AddrPort, error) {
	n, size, _, src, err := c.ReadMsgUDPAddrPort(b, c.oob[:])
	c.at = destination(c.oob[:size])
	return n, src, err
}

func (c *udpConn) arrivedAt() netip.Addr { return c.at }

func (c *udpConn) writeFrom(packet []byte, to netip.AddrPort, from netip.Addr) (int, error) {
	var control []byte
	if from.Is4() {
		control = unix.PktInfo4(&unix.Inet4Pktinfo{Spec_dst: from.As4()})
	} else {
		control = unix.PktInfo6(&unix.Inet6Pktinfo{Addr: from.As16()})
	}
	n, _, err := c.WriteMsgUDPAddrPort(packet, control, to)
	if err != nil {
		// This machine may have lost the address since then.
		return c.WriteToUDPAddrPort(packet, to)
	}
	return n, nil
}

// destination finds the local address in the control messages of a packet. It is invalid
// if there is none that can be used as a source without naming the interface.
func destination(control []byte) netip.Addr {
	var at netip.Addr
	for len(control) > 0 {
		header, data, rest, err := unix.ParseOneSocketControlMessage(control)
		if err != nil {
			return netip.Addr{}
		}
		control = rest
		switch {
		case header.Level == unix.SOL_IP && header.Type == unix.IP_PKTINFO && len(data) >= unix.SizeofInet4Pktinfo:
			at = netip.AddrFrom4([4]byte(data[4:8])) // Spec_dst, the address to answer from
			if at.IsUnspecified() {
				// The packet came before withArrival, for example while the server
				// started. Addr is where it was sent, which could be a broadcast.
				at = netip.AddrFrom4([4]byte(data[8:12]))
			}
		case header.Level == unix.SOL_IPV6 && header.Type == unix.IPV6_PKTINFO && len(data) >= unix.SizeofInet6Pktinfo:
			if ip := netip.AddrFrom16([16]byte(data[:16])); !ip.Is4In6() { // IPv4 has its own message
				at = ip
			}
		}
	}
	if !at.IsValid() || at.IsUnspecified() || at.IsMulticast() || at.IsLinkLocalUnicast() {
		return netip.Addr{}
	}
	return at
}
