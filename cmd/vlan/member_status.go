package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"time"

	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/service"
)

const membershipProtocol = "vlan-membership-v1\n"
const maxMembershipBytes = 1 << 20

type membershipEndpoint struct {
	address string
	allow   func(*net.UnixConn) bool
	bind    func(*net.UnixAddr) (*net.UnixListener, error)
}

// Use a dedicated, read-only local socket. Never inherit node control
// permissions or tie up the packet loop waiting for a reader.
func serveMembership(e membershipEndpoint, snapshot func() coord.Membership) (func(), error) {
	if e.address == "" {
		return nil, errMembership
	}
	l, err := e.bind(&net.UnixAddr{Name: e.address, Net: "unix"})
	if err != nil {
		return nil, errMembership
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := l.AcceptUnix()
			if err != nil {
				return
			}
			if e.allow(c) && c.SetDeadline(time.Now().Add(time.Second)) == nil {
				var request [len(membershipProtocol)]byte
				if _, err := io.ReadFull(c, request[:]); err == nil && string(request[:]) == membershipProtocol {
					data, err := json.Marshal(snapshot())
					if err == nil && len(data) <= maxMembershipBytes {
						io.WriteString(c, membershipProtocol)
						c.Write(data)
					}
				}
			}
			c.Close()
		}
	}()
	return func() { l.Close(); <-done }, nil
}

var errMembership = errors.New("member status unavailable: check the running server and config selection, use sudo for the installed Linux service")

func readMembership(ctx context.Context, e membershipEndpoint) (coord.Membership, error) {
	var zero coord.Membership
	if e.address == "" {
		return zero, errMembership
	}
	c, err := new(net.Dialer).DialContext(ctx, "unix", e.address)
	if err != nil {
		return zero, errMembership
	}
	defer c.Close()
	if !e.allow(c.(*net.UnixConn)) || c.SetDeadline(time.Now().Add(2*time.Second)) != nil {
		return zero, errMembership
	}
	if _, err = io.WriteString(c, membershipProtocol); err != nil {
		return zero, errMembership
	}
	b, err := io.ReadAll(io.LimitReader(c, int64(maxMembershipBytes+len(membershipProtocol)+1)))
	body, ok := bytes.CutPrefix(b, []byte(membershipProtocol))
	var report coord.Membership
	if err != nil || !ok || len(body) > maxMembershipBytes || json.Unmarshal(body, &report) != nil || !validMembership(report) {
		return zero, errMembership
	}
	return report, nil
}

// Never forward arbitrary server text, paths or diagnostics to the terminal.
func validMembership(s coord.Membership) bool {
	if _, err := hex.DecodeString(s.Revision); err != nil || len(s.Revision) != 64 || s.Members == nil {
		return false
	}
	for i, m := range s.Members {
		if m.Slot != i+1 {
			return false
		}
		switch m.LastReport {
		case "":
			if !m.LastConfirmed.IsZero() || m.State == "applied" {
				return false
			}
		case "checked", "compact":
			if m.LastConfirmed.IsZero() || m.LastConfirmed.Location() != time.UTC {
				return false
			}
		default:
			return false
		}
		switch m.State {
		case "offline", "pending", "applied":
			if m.Reason != "" {
				return false
			}
		case "unsupported":
			if m.Reason != "no_capability" && m.Reason != "packet_limit" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func memberStatusCommand(f *flag.FlagSet) runner {
	path := f.String("config", "", "select the foreground server started with this configuration `FILE`")
	asJSON := f.Bool("json", false, "print JSON, for scripts")
	return func(ctx context.Context, _ []string, out io.Writer) error {
		config := *path
		if config == "" && !service.Installed(service.Server) {
			config = serverFile
		}
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		report, err := readMembership(ctx, memberClient(ctx, config))
		if err != nil {
			if *asJSON {
				fmt.Fprintln(out, `{"error":"unavailable"}`)
			}
			if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
				return errors.New("local member status requires a Linux or macOS server")
			}
			return err
		}
		return printMembership(out, report, *asJSON)
	}
}

func printMembership(out io.Writer, s coord.Membership, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(out).Encode(s)
	}
	fmt.Fprintln(out, "Running membership revision", s.Revision)
	fmt.Fprintln(out, "Slots follow the loaded configuration order. A saved edit may differ.")
	rows := [][]cell{{{"SLOT", dim}, {"STATE", dim}, {"LAST CONFIRMED (UTC)", dim}, {"LAST REPORT", dim}, {"REASON", dim}}}
	for _, m := range s.Members {
		at := "-"
		if !m.LastConfirmed.IsZero() {
			at = m.LastConfirmed.Format(time.RFC3339)
		}
		rows = append(rows, []cell{{fmt.Sprint(m.Slot), ""}, {m.State, ""}, {at, ""}, {m.LastReport, ""}, {m.Reason, ""}})
	}
	writeTable(out, rows, statusStyle{color: useColor(out)})
	_, err := fmt.Fprintln(out, "Times can be historical. Reports cover compact lists and removals. Offline enforcement is unknown.")
	return err
}

func memberServer(path string) membershipEndpoint {
	return serverEndpoint(path, os.Getenv("CREDENTIALS_DIRECTORY"))
}
