package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net"
	"net/netip"

	"github.com/zephyr-zdz/vlan/internal/hosts"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/tunnel"
)

type gatewayConfig struct {
	Name            string       `json:"name"`
	PrivateKeyFile  string       `json:"private_key_file"`
	Network         netip.Prefix `json:"network"`
	Listen          string       `json:"listen"`
	Target          string       `json:"target"`
	Server          string       `json:"server"`
	ServerPublicKey string       `json:"server_public_key"`
	Allow           []string     `json:"allow"`
}

func (c *gatewayConfig) UnmarshalJSON(data []byte) error {
	type plain gatewayConfig
	if gatewayFields(data, "name", "private_key_file", "network", "listen", "target", "server", "server_public_key", "allow") != nil ||
		json.Unmarshal(data, (*plain)(c)) != nil || !hosts.Valid(c.Name) || c.PrivateKeyFile == "" {
		return errGateway
	}
	return nil
}

func gatewayCommand(f *flag.FlagSet) runner {
	return gatewayRunner(f, func() (node.Conn, error) { return net.ListenUDP("udp4", nil) }, nil)
}

func gatewayRunner(f *flag.FlagSet, open func() (node.Conn, error), dial func(context.Context, string, string) (net.Conn, error)) runner {
	var path string
	f.Func("config", "required gateway configuration `FILE`", func(s string) error {
		if path != "" || s == "" {
			return errGateway
		}
		path = s
		return nil
	})
	return func(ctx context.Context, _ []string, _ io.Writer) error {
		var c gatewayConfig
		if path == "" || loadConfig(path, &c) != nil {
			return errGateway
		}
		server, err := netip.ParseAddrPort(c.Server)
		if err != nil || server.String() != c.Server {
			return errGateway
		}
		local, err := netip.ParseAddrPort(c.Listen)
		if err != nil || local.String() != c.Listen {
			return errGateway
		}
		key, err := gatewayKey(c.ServerPublicKey)
		if err != nil {
			return errGateway
		}
		id, err := loadIdentity(beside(path, c.PrivateKeyFile))
		if err != nil {
			return errors.New("cannot load gateway identity")
		}
		allow, err := gatewayAllow(c.Allow, id.Public())
		if err != nil {
			return errGateway
		}
		g := tunnel.ServiceGateway{Identity: id, ServerKey: key, Server: server, Network: c.Network, Listen: local, Target: c.Target, Allow: allow}
		return g.Start(ctx, open, dial)
	}
}
