package node

import (
	"context"
	"net/netip"
	"time"

	"github.com/zephyr-zdz/vlan/internal/allowance"
)

// MinRelayBudget leaves enough for tunnel.maxMessage plus the VLNF header at admission.
// Otherwise small probes could keep advertising a path that drops data.
const MinRelayBudget = 2048 + 84

// Run joins this worker before returning. Only Refresh touches the ledger.
// Storage failures are sticky and visible through StatusFor.
func (n *Node) refreshAllowance(ctx context.Context) {
	p := n.cfg.Allowance
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.Requests():
			if ctx.Err() == nil {
				_ = p.Refresh()
			}
		}
	}
}

// The following decisions run with n.mu held.
func (n *Node) serving() bool {
	select {
	case <-n.runDone:
		return false
	default:
		return n.running
	}
}

func (n *Node) eligible(now time.Time) bool {
	return !n.cfg.NoRelay && n.serving() && n.self.Time != 0 && n.self.Network == n.cfg.Allowance.Network() &&
		(!n.restored || now.Sub(n.confirmed) <= keepFor)
}

func (n *Node) allowanceStatus(now time.Time) allowance.Status {
	s := n.cfg.Allowance.StatusFor(n.eligible(now), MinRelayBudget)
	if n.self.Time != 0 && n.self.Network != n.cfg.Allowance.Network() {
		s.Reason = "network_mismatch"
	}
	return s
}

func (n *Node) willingToRelay() bool {
	return !n.cfg.NoRelay && (n.cfg.Allowance == nil || n.allowanceStatus(time.Now()).Reason == "ready")
}

func (n *Node) admitTransit(size int) func(bool) {
	if n.cfg.NoRelay {
		return nil
	}
	if n.cfg.Allowance == nil {
		return func(bool) {}
	}
	finish, _ := n.cfg.Allowance.AdmitFor(n.eligible(time.Now()), size, MinRelayBudget)
	// Cancellation or cache expiry may have raced the policy lock.
	if finish != nil && !n.eligible(time.Now()) {
		finish(false)
		return nil
	}
	return finish
}

// Tunnel writes run outside n.mu. A pause may intervene after admission.
func (n *Node) writeTransit(conn Conn, addr netip.AddrPort, packet []byte, finish func(bool)) bool {
	ok := n.writeTo(conn, addr, packet)
	finish(ok)
	return ok
}
