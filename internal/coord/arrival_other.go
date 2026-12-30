//go:build !linux

package coord

import "net"

// withArrival leaves the choice to the system. Servers run on Linux.
func withArrival(conn *net.UDPConn) Conn { return conn }
