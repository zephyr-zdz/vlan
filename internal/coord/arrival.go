package coord

import "net/netip"

// arrivalConn is a Conn that also knows to which address of this machine a packet was
// sent, and can answer from there. Left alone, the system chooses the source of an answer
// by the way back. On a machine with several addresses that can be another one than the
// sender asked, and a NAT, firewall or proxy on the way then drops the answer.
type arrivalConn interface {
	Conn
	// arrivedAt returns the address for the packet read last. It is invalid if unknown.
	arrivedAt() netip.Addr
	writeFrom(packet []byte, to netip.AddrPort, from netip.Addr) (int, error)
}

// arrival tells how the latest registration from an address reached this machine.
type arrival struct {
	src netip.AddrPort
	at  netip.Addr
}

func (m *member) arrive(conn Conn, family int, src netip.AddrPort) {
	m.arrived[family] = arrival{src: src}
	if c, ok := conn.(arrivalConn); ok {
		m.arrived[family].at = c.arrivedAt()
	}
}

// askedAt returns the address of this machine at which the member registered from src.
// It is invalid if unknown.
func (m *member) askedAt(src netip.AddrPort) netip.Addr {
	for _, a := range m.arrived {
		if a.src == src {
			return a.at
		}
	}
	return netip.Addr{}
}
