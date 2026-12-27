package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strconv"
	"time"

	"github.com/zephyr-zdz/vlan/internal/control"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/pipe"
	"github.com/zephyr-zdz/vlan/internal/userspace"
)

// connectTimeout is as long as the first attempts of SSH take on a bad connection.
const connectTimeout = 30 * time.Second

// ncInput is what nc sends. Tests replace it.
var ncInput io.Reader = os.Stdin

func ncCommand(flags *flag.FlagSet) runner {
	socket := flags.String("socket", "", "control socket `FILE` of the node, if it is not the usual one")
	return func(ctx context.Context, args []string, out io.Writer) error {
		if len(args) < 2 {
			return errors.New("add the device and the port: vlan nc DEVICE PORT\nSee the names with: vlan status")
		}
		port, err := parsePort(args[1])
		if err != nil {
			return err
		}
		path := *socket
		if path == "" {
			if path, err = control.ClientSocket(); err != nil {
				return err
			}
		}
		status, err := control.Status(ctx, path)
		if err != nil {
			return explain(err, *socket)
		}
		if e := examineMembership(status); e.State == examFailed {
			return fmt.Errorf("%s\n%s", e.Message, e.next)
		}
		peer, e := findPeer(status, args[0])
		if e.State == examFailed {
			return fmt.Errorf("%s\n%s", e.Message, e.next)
		}
		dialing, cancel := context.WithTimeout(ctx, connectTimeout)
		defer cancel()
		conn, err := dialPeer(dialing, status, path, netip.AddrPortFrom(peer.IP, port))
		if err != nil {
			return fmt.Errorf("%w\nSee why with: vlan doctor %s -tcp %d", err, args[0], port)
		}
		return exchange(ctx, conn, ncInput, out)
	}
}

func parsePort(text string) (uint16, error) {
	n, err := strconv.ParseUint(text, 10, 16)
	if err != nil || n == 0 {
		return 0, fmt.Errorf("%q is not a port from 1 to 65535", text)
	}
	return uint16(n), nil
}

// dialPeer connects through the interface of the node, or through the node if it has none.
func dialPeer(ctx context.Context, status node.Status, socket string, to netip.AddrPort) (pipe.Conn, error) {
	switch {
	case status.Userspace:
		return control.Connect(ctx, socket, to)
	case status.Interface == "":
		return nil, errors.New("this node only relays for others; remove no_interface from node.json")
	}
	conn, err := new(net.Dialer).DialContext(ctx, "tcp", to.String())
	if err != nil {
		return nil, err
	}
	return conn.(*net.TCPConn), nil
}

// exchange ends as soon as the other side has nothing more to say, because the input may
// be a terminal that never ends.
func exchange(ctx context.Context, conn pipe.Conn, in io.Reader, out io.Writer) error {
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	// Publish a send failure before closing the connection to unblock the read.
	// Do not wait for input after the peer has finished.
	failed := make(chan error, 1)
	go func() {
		_, err := io.Copy(conn, in)
		if err == nil {
			err = conn.CloseWrite()
		}
		if err != nil {
			failed <- err
			conn.Close()
		}
	}()
	_, err := io.Copy(out, conn)
	if ctx.Err() != nil {
		return nil
	}
	select {
	case sendErr := <-failed:
		return fmt.Errorf("cannot send input: %w", sendErr)
	default:
	}
	if err != nil {
		return fmt.Errorf("the connection broke: %w", err)
	}
	return nil
}

// connectTo opens a connection for a program on this machine, but only to a member. The
// control socket is for this user alone, and still no way into other networks.
func connectTo(ctx context.Context, n *node.Node, stack *userspace.Stack, to netip.AddrPort) (pipe.Conn, error) {
	_, _, peers := n.Members()
	for _, ip := range peers {
		if ip == to.Addr() {
			ctx, cancel := context.WithTimeout(ctx, connectTimeout)
			defer cancel()
			return stack.Dial(ctx, to)
		}
	}
	return nil, fmt.Errorf("%v is no other device of the virtual LAN", to.Addr())
}

// reportConnection logs who uses a service, since the service itself only sees 127.0.0.1.
func reportConnection(names map[string]netip.Addr, from netip.AddrPort, port uint16, err error, log *slog.Logger) {
	device := ""
	for name, ip := range names {
		if ip == from.Addr() {
			device = name
		}
	}
	if err != nil {
		log.Warn("cannot pass on a connection", "device", device, "from", from, "port", port, "err", err)
		return
	}
	log.Info("passing on a connection", "device", device, "from", from, "port", port)
}
