package tunnel

import (
	"bytes"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// Account for complete HTTP messages above TLS and actual writes below.
// Each direction of each pipe has one writer. Read totals only after join.
type sessionMeter struct {
	mu            sync.Mutex
	http, partial int
	bodies        frameBytes
}

type countedWriter struct {
	io.Writer
	n int
}

func (w *countedWriter) Write(b []byte) (int, error) {
	n, err := w.Writer.Write(b)
	w.n += n
	return n, err
}

func (m *sessionMeter) write(dst io.Writer, body []byte, write func(io.Writer) error) error {
	if m == nil {
		return write(dst)
	}
	w := &countedWriter{Writer: dst}
	err := write(w)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		m.partial += w.n
	} else {
		m.http += w.n - len(body)
		m.bodies.add(body)
	}
	return err
}

type frameBytes struct{ data, otherTunnel, control int }

func (b frameBytes) total() int { return b.data + b.otherTunnel + b.control }

// As in TestCiphertextDuplicate, a 100-byte payload gives 160 bytes
// of DATA inside an 84-byte VLAN relay envelope. No keys or decryption.
func (b *frameBytes) add(p []byte) {
	if _, ok := wire.TunnelSender(p); !ok {
		b.control += len(p)
	} else if len(p) == 244 && p[84] == 4 {
		b.data += len(p)
	} else {
		b.otherTunnel += len(p)
	}
}

func TestPrivateHTTPSDrain(t *testing.T) {
	privateExperiment(t)
	slowInbox(t, true)
}

const (
	sessionSamples = 40
	retryOnce      = 1
	noRetry        = 2
)

// Same first-attempt erasures in both topologies. Each direction
// retries two erasures and leaves one censored.
func sessionPlan(seed uint64, impaired bool) [sessionSamples]int {
	var plan [sessionSamples]int
	if impaired {
		rng := rand.New(rand.NewPCG(seed, 39))
		for dir := range 2 {
			for i, v := range rng.Perm(sessionSamples / 2)[:3] {
				plan[2*v+dir] = retryOnce
				if i == 2 {
					plan[2*v+dir] = noRetry
				}
			}
		}
	}
	return plan
}

func TestPrivateHTTPSSessions(t *testing.T) {
	privateExperiment(t)
	for _, seed := range []uint64{7, 19} {
		for _, impaired := range []bool{false, true} {
			plan := sessionPlan(seed, impaired)
			for _, n := range []int{1, 2} {
				t.Run(fmt.Sprintf("seed%d/loss%t/https%d", seed, impaired, n), func(t *testing.T) {
					measureSession(t, n, plan, impaired)
				})
			}
		}
	}
}

func measureSession(t *testing.T, n int, plan [sessionSamples]int, impaired bool) {
	l := newRecoveryLab(t)
	l.blocked.Store(int32(n))
	var udpBytes frameBytes
	l.sim.SetTap(udpBytes.add)
	trust := newLabTrust(t)
	s := newLab(t.Context())
	s.meter = &sessionMeter{}
	l.selectTransport(s, n)
	// Only one outstanding message. Pair every send with an observation
	// after VLAN authentication, before passing the frame to WireGuard.
	type attempt struct {
		receiver     int
		drop, direct bool
	}
	pending := make(chan attempt, 1)
	erased := make(chan struct{}, 1)
	configure := func(i int, c *node.Config) {
		l.keys[i] = c.Identity.Public()
		c.NoRelay = true
		if i < n && s.start(trust, i, l.keys[i], trust.client(i)) != nil {
			t.Error("enrollment failed")
		}
		deliver := c.OnTunnel
		c.OnTunnel = func(b []byte, from node.Source) {
			if len(b) == 160 && b[0] == 4 {
				select {
				case a := <-pending:
					if a.receiver != i || a.direct != from.Addr.IsValid() || !a.direct && from.Origin != l.keys[1-i] {
						t.Error("wrong DATA source")
						return
					}
					if a.drop {
						erased <- struct{}{}
						return
					}
				default:
					t.Error("unplanned DATA")
					return
				}
			}
			deliver(b, from)
		}
	}
	start := time.Now()
	m := startWithCoordinator(t, coord.Config{Relay: true}, configure, l.sockets[2], serverAddr, l.sockets[0], l.sockets[1])
	if !awaitRecovery(10*time.Second, func() bool {
		for _, p := range m {
			st := p.node.Status()
			if !st.Connected || st.IP != p.ip || len(st.Observed) != 1 {
				return false
			}
		}
		return true
	}) {
		t.Fatal("registration timeout")
	}
	registered := time.Since(start)
	if !awaitRecovery(10*time.Second, func() bool { return l.ready(m, n) }) {
		t.Fatal("relay timeout")
	}
	transport := []string{"", "https/server/udp", "https/server/https"}[n]
	t.Logf("transport=%s reason=udp-unavailable registered=%v ready=%v", transport, registered, time.Since(start))
	send := func(seq int, drop, direct bool) {
		t.Helper()
		i := seq % 2
		p := udp(m[i].ip, m[1-i].ip, string(bytes.Repeat([]byte{byte(seq)}, 100)))
		select {
		case pending <- attempt{1 - i, drop, direct}:
		default:
			t.Fatal("previous attempt missing")
		}
		m[i].fromOS <- p
		if drop {
			select {
			case <-erased:
			case <-time.After(time.Second):
				t.Fatal("erasure point not reached")
			}
			select {
			case <-m[1-i].toOS:
				t.Fatal("erased DATA delivered")
			case <-time.After(150 * time.Millisecond):
			}
		} else {
			select {
			case got := <-m[1-i].toOS:
				if !bytes.Equal(got, p) || len(pending) != 0 {
					t.Fatal("stale or unobserved delivery")
				}
			case <-time.After(10 * time.Second):
				t.Fatal("unexpected delivery timeout")
			}
		}
	}
	send(0, false, false)
	first := time.Since(start)
	send(1, false, false)
	var delays []time.Duration
	var lost, retries int
	for j, kind := range plan {
		at := time.Now()
		send(j+2, kind != 0, false)
		if kind == noRetry {
			lost++
			continue
		}
		if kind == retryOnce {
			retries++
			send(j+2, false, false)
		}
		delays = append(delays, time.Since(at))
	}
	if !l.ready(m, n) || s.ctx.Err() != nil {
		t.Fatal("lost relay")
	}
	if impaired && (lost != 2 || retries != 4) || !impaired && (lost != 0 || retries != 0) {
		t.Fatal("unexpected impairment counts")
	}
	slices.Sort(delays)
	pct := func(p int) time.Duration { return delays[(p*len(delays)+99)/100-1] }
	t.Logf("first=%v unique=%d delivered=%d lost=%d erasedAttempts=%d syntheticTimeouts=%d retries=%d p50=%v p95=%v", first, sessionSamples, len(delays), lost, lost+retries, lost+retries, retries, pct(50), pct(95))

	// This stage measures a scheduled probe. Automatic backoff and failed
	// probes are independently exercised in TestPrivateHTTPSBackoff.
	restore := time.Now()
	l.blocked.Store(0)
	const delay = 250 * time.Millisecond
	t.Logf("transport=%s reason=scheduled-probe backoff=%v", transport, delay)
	<-time.After(delay)
	l.sim.SetTap(nil)
	l.selectTransport(nil, 0)
	s.shutdown()
	movedPair(m)
	if !awaitRecovery(10*time.Second, func() bool { return l.ready(m, 0) }) {
		t.Fatal("direct timeout")
	}
	ready := time.Since(restore)
	send(sessionSamples+2, false, true)
	send(sessionSamples+3, false, true)
	t.Logf("transport=direct-udp reason=registered ready=%v recoveredPair=%v", ready, time.Since(restore))
	budget := &s.budget
	meter := s.meter
	written := budget.written[0] + budget.written[1]
	tls := written - meter.http - meter.bodies.total() - meter.partial
	if budget.written[0] <= 0 || budget.written[1] <= 0 || written > budget.used || budget.used > labTotal || tls <= 0 || meter.http <= 0 || meter.bodies.control == 0 {
		t.Fatal("byte accounting")
	}
	attempts := 2 + sessionSamples + retries
	if meter.bodies.data != 244*attempts*n || udpBytes.data != 244*attempts*(2-n) {
		t.Fatal("unexpected relay DATA volume")
	}
	t.Logf("pipe=%v reserved=%d httpsBodies=%+v http=%d partial=%d tlsResidual=%d simnet=%+v retryFramesBytes=%d", budget.written, budget.used, meter.bodies, meter.http, meter.partial, tls, udpBytes, retries*2*244)
}
