// Package allowance gates only outgoing peer transit. It has no network or
// node dependencies and starts no goroutines.
package allowance

import (
	"errors"
	"net/netip"
	"sync"
	"time"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

const (
	minFrame = 84 + 32 // VLNF header and empty WireGuard transport, see wire.IsTunnel
	chunk    = 64 << 10
)

var (
	ErrClock  = errors.New("allowance clock unavailable")
	ErrClosed = errors.New("allowance closed")
)

// Policy has one owner for its lifetime. The slow mutex serializes storage
// operations. Admission and completion take only mu, never across I/O.
type Policy struct {
	network  netip.Prefix
	slow, mu sync.Mutex
	now      func() time.Time
	save     func(record) error
	release  func() error
	wake     chan struct{}

	r                                record
	limit, charged, pending          uint64
	last                             time.Time
	pausing, failed, closing, closed bool
}

// Open restores an explicitly provisioned profile. A nil hourly limit allows
// unlimited forwarding with durable pauses. An error must disable transit.
func Open(path string, scope Scope, hourly *uint64) (*Policy, error) {
	var limit uint64
	if hourly != nil {
		limit = *hourly
		if limit < 1024 || limit > maxLimit {
			return nil, ErrInvalid
		}
	}
	l, r, err := restore(path, scope)
	if err != nil {
		return nil, err
	}
	return &Policy{network: scope.Network, now: time.Now, save: l.save, release: l.close, wake: make(chan struct{}, 1),
		r: r, limit: limit, charged: r.Reserved}, nil
}

// Unavailable keeps an opted-in node from reverting to unlimited transit
// when its ledger cannot be opened. Recovery requires a new Open.
func Unavailable(scope Scope, limit uint64) *Policy {
	return &Policy{network: scope.Network, now: time.Now, limit: limit, failed: true, release: func() error { return nil }}
}

// Network is the approved prefix bound to this ledger.
func (p *Policy) Network() netip.Prefix { return p.network }

// OpenAtForTest starts the ledger clock at the given instant for cross-package
// tests that must run network timers in real time.
func OpenAtForTest(path string, scope Scope, hourly *uint64, at time.Time) (*Policy, error) {
	p, err := Open(path, scope, hourly)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	p.now = func() time.Time { return at.Add(time.Since(start)) }
	return p, nil
}

// Requests coalesces refill requests for a caller-owned worker. Call Refresh
// on each notification outside the node lock. StatusFor can prime a cold grant.
func (p *Policy) Requests() <-chan struct{} { return p.wake }

func (p *Policy) request() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// clock runs under mu. A backward step cannot reopen an older hour.
func (p *Policy) clock() (time.Time, int64, bool) {
	now := p.now().Round(0) // compare wall time even for samples from time.Now
	hour := now.Unix() / 3600
	if now.Unix() < 0 || hour > maxHour || now.Before(p.last) || hour < p.r.Hour {
		return now, hour, false
	}
	p.last = now
	return now, hour, true
}

// Status describes the stored UTC hour. Charged includes crash uncertainty,
// Pending is admitted but unfinished, Reserved includes both and unused credit.
type Status struct {
	Period    string    `json:"period,omitempty"`
	Remaining *uint64   `json:"remaining,omitempty"`
	Reason    string    `json:"reason"`
	Hour      int64     `json:"hour"`
	Limit     uint64    `json:"limit"`
	Charged   uint64    `json:"charged"`
	Pending   uint64    `json:"pending"`
	Reserved  uint64    `json:"reserved"`
	Until     time.Time `json:"until,omitzero"`
}

func (p *Policy) Status(eligible bool) Status {
	return p.StatusFor(eligible, minFrame)
}

// StatusFor checks whether the requested minimum payload still fits.
func (p *Policy) StatusFor(eligible bool, minimum int) Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := Status{Reason: p.reason(eligible, uint64(max(minimum, minFrame))), Hour: p.r.Hour, Limit: p.limit,
		Charged: p.charged, Pending: p.pending, Reserved: p.r.Reserved}
	now := p.last
	if !eligible || p.failed || p.closing || p.pausing {
		now = p.now().Round(0) // reason returned before sampling the clock
	}
	if p.limit != 0 {
		s.Period = "utc_hour"
		if !p.failed && !p.closing && p.r.Hour != 0 && now.Unix()/3600 == p.r.Hour && !now.Before(p.last) && s.Reason != "clock" {
			s.Remaining = new(p.limit - min(p.limit, p.charged+p.pending))
		}
	}
	if p.r.Until != 0 && p.r.Until > now.UnixNano() {
		s.Until = time.Unix(0, p.r.Until).UTC()
	}
	return s
}

func (p *Policy) reason(eligible bool, size uint64) string {
	switch {
	case !eligible:
		return "ineligible"
	case p.closing:
		return "closed"
	case p.failed:
		return "storage"
	case p.pausing:
		return "pausing"
	}
	now, hour, ok := p.clock()
	switch {
	case !ok:
		return "clock"
	case now.UnixNano() < p.r.Until:
		return "paused"
	case size > wire.MaxPacket:
		return "size"
	case p.limit == 0:
		return "ready"
	case size > p.limit:
		return "limit"
	case hour != p.r.Hour:
		p.request()
		return "reserving"
	case p.charged+p.pending+size > p.limit:
		return "limit"
	case p.charged+p.pending+size > p.r.Reserved:
		p.request()
		return "reserving"
	default:
		return "ready"
	}
}

func unlimited(bool) {}

// Admit reserves one complete outgoing UDP payload, including relay framing.
// Pass the current membership and local willingness decision as eligible.
// A nil completion denies transit. Otherwise call it once, true only for a
// full successful write. No disk I/O occurs here or in the completion.
func (p *Policy) Admit(eligible bool, size int) (finish func(bool), reason string) {
	return p.AdmitFor(eligible, size, minFrame)
}

// AdmitFor checks the same floor as StatusFor atomically with admission,
// but reserves and charges only the outgoing payload size.
func (p *Policy) AdmitFor(eligible bool, size, minimum int) (finish func(bool), reason string) {
	if size < minFrame || size > wire.MaxPacket {
		return nil, "size"
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	n := uint64(size)
	if reason := p.reason(eligible, uint64(max(size, minimum))); reason != "ready" {
		return nil, reason
	}
	if p.limit == 0 {
		return unlimited, "ready"
	}
	p.pending += n
	return func(success bool) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.pending -= n
		if success {
			p.charged += n
		}
		n = 0 // duplicate completion is harmless
		if p.pending == 0 && p.last.Unix()/3600 > p.r.Hour ||
			p.r.Reserved < p.limit && p.r.Reserved-p.charged <= chunk {
			p.request()
		}
	}, "ready"
}

// commit is entered and left with both locks held. The previous grant
// remains the only spendable one until Sync succeeds.
func (p *Policy) commit(next record) error {
	p.mu.Unlock()
	err := p.save(next)
	p.mu.Lock()
	if err != nil {
		p.failed = true
		return ErrStorage
	}
	if next.Hour != p.r.Hour {
		p.charged = 0
	}
	p.r = next
	return nil
}

// Refresh persists the next grant when needed. ErrBusy means a previous
// hour is draining. Its last completion requests another refresh.
func (p *Policy) Refresh() error {
	p.slow.Lock()
	defer p.slow.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closing {
		return ErrClosed
	}
	if p.failed {
		return ErrStorage
	}
	now, hour, ok := p.clock()
	if !ok {
		return ErrClock
	}
	if p.limit == 0 || p.pausing || now.UnixNano() < p.r.Until {
		return nil
	}
	next := p.r
	base := p.charged
	if hour != next.Hour {
		if p.pending != 0 {
			return ErrBusy
		}
		next.Hour, next.Reserved, base = hour, 0, 0
	}
	if next.Reserved >= p.limit || next.Reserved-base > chunk {
		return nil
	}
	next.Reserved = min(p.limit, base+2*chunk)
	return p.commit(next)
}

// Pause stops new admissions before waiting for any outstanding storage work.
// An accepted write already in flight may finish.
func (p *Policy) Pause(d time.Duration) error {
	if d < time.Second || d > 24*time.Hour {
		return ErrInvalid
	}
	return p.setPause(d)
}

// Resume clears only the local pause. It neither refreshes credit nor
// makes any decision about membership or willingness.
func (p *Policy) Resume() error { return p.setPause(0) }

func (p *Policy) setPause(d time.Duration) error {
	p.mu.Lock()
	if p.closing {
		p.mu.Unlock()
		return ErrClosed
	}
	if p.pausing {
		p.mu.Unlock()
		return ErrBusy
	}
	now, _, ok := p.clock()
	if !ok {
		p.mu.Unlock()
		return ErrClock
	}
	p.pausing = true
	p.mu.Unlock()
	p.slow.Lock()
	defer p.slow.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	defer func() { p.pausing = false }()
	if p.failed {
		return ErrStorage
	}
	next := p.r
	// A refill may have delayed this change. Reject a clock step back.
	if _, _, ok := p.clock(); !ok {
		return ErrClock
	}
	next.Until = 0
	if d != 0 {
		next.Until = now.Add(d).UnixNano()
	}
	return p.commit(next)
}

// Close stops admissions and returns unused credit. Retry ErrBusy after
// outstanding completions or a concurrent pause have finished.
func (p *Policy) Close() error {
	p.mu.Lock()
	p.closing = true // stop admissions even if an earlier sync is slow
	p.mu.Unlock()
	p.slow.Lock()
	defer p.slow.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		if p.failed {
			return ErrStorage
		}
		return nil
	}
	if p.pausing || p.pending != 0 {
		return ErrBusy
	}
	p.closed = true
	if !p.failed && p.r.Reserved != p.charged {
		next := p.r
		next.Reserved = p.charged
		_ = p.commit(next)
	}
	p.mu.Unlock()
	err := p.release()
	p.mu.Lock()
	if p.failed || err != nil {
		p.failed = true
		return ErrStorage
	}
	return nil
}
