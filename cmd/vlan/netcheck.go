package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"

	"github.com/zephyr-zdz/vlan/internal/netcheck"
)

func netcheckCommand(flags *flag.FlagSet) runner {
	asJSON := flags.Bool("json", false, "print JSON, for scripts")
	return func(ctx context.Context, _ []string, out io.Writer) error {
		report := netcheck.Run(ctx)
		if *asJSON {
			encoder := json.NewEncoder(out)
			encoder.SetIndent("", "  ")
			return encoder.Encode(report)
		}
		writeReport(out, report)
		return nil
	}
}

func writeReport(out io.Writer, r netcheck.Report) {
	line := func(title, text string) { fmt.Fprintf(out, "%-9s %s\n", title+":", text) }
	if r.Bypass != "" {
		line("Proxy", fmt.Sprintf("%s takes all traffic; these checks go past it through %s", r.Proxy, r.Bypass))
	} else if r.Proxy != "" {
		line("Proxy", r.Proxy+" takes all traffic, also that of these checks")
	}
	if r.IPv4.IsValid() {
		line("IPv4", r.IPv4.String())
	} else {
		line("IPv4", "no answer over UDP; a firewall may block it")
	}
	switch r.NAT {
	case netcheck.NATNone:
		line("NAT", "none")
	case netcheck.NATEasy:
		line("NAT", "easy: one public port for all destinations, good for direct connections")
	case netcheck.NATHard:
		line("NAT", "hard (symmetric): another public port for each destination. Direct connections\n"+
			"          over IPv4 work only with devices whose NAT is open")
	default:
		line("NAT", "unknown")
	}
	if r.IPv6.IsValid() {
		line("IPv6", r.IPv6.String())
	} else {
		line("IPv6", "none")
	}
	switch router := r.Router; {
	case router == nil:
		line("UPnP", "no router offers it")
	case r.IPv4.IsValid() && router.External.IsValid() && router.External != r.IPv4:
		line("UPnP", fmt.Sprintf("offered by %s, but behind a second NAT: its address is %s", router.Name, router.External))
	default:
		line("UPnP", "offered by "+router.Name)
	}
	region := "unknown"
	if r.Country != "" {
		region = r.Country
		if r.DataCenter != "" {
			region += ", nearest Cloudflare data center " + r.DataCenter
		}
	}
	line("Region", region)
}
