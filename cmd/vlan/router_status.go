package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/zephyr-zdz/vlan/internal/control"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/upnp"
)

func (c nodeConfig) describeRouter(s *node.Status, k *upnp.Keeper) {
	s.Mapped = netip.AddrPort{}
	if k == nil {
		s.Mapping = node.RouterMapping{State: "disabled"}
		return
	}
	order := strings.Join(c.RouterProtocols, ",")
	if order == "" {
		order = "upnp"
	}
	lease, addr := k.LeaseSnapshot()
	m := node.RouterMapping{State: "no_lease", Order: order, Reason: lease.Reason}
	if addr.IsValid() && !lease.Expires.IsZero() {
		m.State, m.Protocol, m.Expires = "candidate", lease.Protocol, lease.Expires.UTC()
		// Keep the legacy field for old clients that label it UPnP.
		if lease.Protocol == "upnp" {
			s.Mapped = addr
		}
	}
	s.Mapping = m
}

// An older daemon has no lease metadata. Do not infer disabled or a
// specific protocol from its mapped address. Only emit known vocabulary.
func safeMapping(m node.RouterMapping) node.RouterMapping {
	unknown := node.RouterMapping{State: "unknown"}
	if m.State == "disabled" {
		return node.RouterMapping{State: "disabled"}
	}
	switch m.Order {
	case "upnp", "pcp", "nat-pmp", "pcp,nat-pmp", "nat-pmp,pcp":
	default:
		return unknown
	}
	switch m.Reason {
	case "", "expired", "network changed", "stopped", "no eligible gateway", "waiting for lease expiry", "renewal lost", "renewal delayed", "protocol unavailable", "no public address", "gateway restarted":
	default:
		m.Reason = ""
	}
	if m.State == "no_lease" {
		return node.RouterMapping{State: m.State, Order: m.Order, Reason: m.Reason}
	}
	if m.State != "candidate" || m.Expires.IsZero() || !slices.Contains(strings.Split(m.Order, ","), m.Protocol) {
		return unknown
	}
	if !time.Now().Before(m.Expires) {
		return node.RouterMapping{State: "no_lease", Order: m.Order, Reason: "expired"}
	}
	m.Expires = m.Expires.UTC()
	return m
}

func writeMapping(out io.Writer, m node.RouterMapping, asJSON bool) error {
	m = safeMapping(m)
	if asJSON {
		return json.NewEncoder(out).Encode(m)
	}
	text := m.State
	switch m.State {
	case "candidate":
		text = m.Protocol + " candidate until " + m.Expires.Format(time.RFC3339) + " (reachability unverified)"
	case "no_lease":
		text = m.Order + ", no lease"
	}
	if m.Reason != "" {
		text += " (" + m.Reason + ")"
	}
	_, err := fmt.Fprintln(out, "Mapping:   ", text)
	return err
}

func localMapping(ctx context.Context, path string) node.RouterMapping {
	if path == "" {
		var err error
		path, err = control.ClientSocket()
		if err != nil {
			return node.RouterMapping{State: "unknown"}
		}
	}
	s, err := control.Status(ctx, path)
	if err != nil {
		return node.RouterMapping{State: "unknown"}
	}
	return safeMapping(s.Mapping)
}
