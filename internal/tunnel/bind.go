package tunnel

import (
	"net"
	"net/netip"
	"runtime"
	"sync"

	"golang.zx2c4.com/wireguard/conn"

	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

// maxMessage covers the largest configurable MTU plus a broadcast wrapper,
// padding and WireGuard framing.
const maxMessage = 2048

// bind carries WireGuard messages over the paths that the node maintains. It
// implements conn.Bind.
type bind struct {
	inbox chan *received
	pool  sync.Pool

	mu     sync.Mutex
	node   *node.Node
	closed chan struct{} // nil while the bind is not open
}

type received struct {
	data [maxMessage]byte
	size int
	from node.Source
}

func newBind() *bind {
	return &bind{
		inbox: make(chan *received, 1024),
		pool:  sync.Pool{New: func() any { return new(received) }},
	}
}

// deliver queues a message for WireGuard. Like a full socket buffer, a full queue
// loses messages.
func (b *bind) deliver(message []byte, from node.Source) {
	if len(message) > maxMessage {
		return
	}
	r := b.pool.Get().(*received)
	r.size, r.from = copy(r.data[:], message), from
	select {
	case b.inbox <- r:
	default:
		b.pool.Put(r)
	}
}

func (b *bind) Open(uint16) ([]conn.ReceiveFunc, uint16, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed != nil {
		return nil, 0, conn.ErrBindAlreadyOpen
	}
	closed := make(chan struct{})
	b.closed = closed
	receive := func(packets [][]byte, sizes []int, eps []conn.Endpoint) (int, error) {
		take := func(i int, r *received) {
			sizes[i] = copy(packets[i], r.data[:r.size])
			eps[i] = endpoint(r.from)
			b.pool.Put(r)
		}
		select {
		case <-closed:
			return 0, net.ErrClosed
		case r := <-b.inbox:
			take(0, r)
		}
		for n := 1; n < len(packets); n++ {
			select {
			case r := <-b.inbox:
				take(n, r)
			default:
				return n, nil
			}
		}
		return len(packets), nil
	}
	return []conn.ReceiveFunc{receive}, 0, nil
}

func (b *bind) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed != nil {
		close(b.closed)
		b.closed = nil
	}
	return nil
}

func (b *bind) Send(messages [][]byte, to conn.Endpoint) error {
	e, ok := to.(endpoint)
	if !ok {
		return conn.ErrWrongEndpointType
	}
	b.node.AnswerTunnel(node.Source(e), messages)
	return nil
}

// ParseEndpoint accepts the public key of a peer.
func (b *bind) ParseEndpoint(s string) (conn.Endpoint, error) {
	var key wire.Key
	if err := key.UnmarshalText([]byte(s)); err != nil {
		return nil, err
	}
	return endpoint{Origin: key}, nil
}

func (b *bind) SetMark(uint32) error { return nil }

func (b *bind) BatchSize() int {
	if runtime.GOOS == "linux" { // the only platform whose TUN device batches
		return conn.IdealBatchSize
	}
	return 1
}

// endpoint is either a peer, which the node reaches over the best path, or the
// address of a message that is not attributed to a peer yet.
type endpoint node.Source

func (e endpoint) ClearSrc()           {}
func (e endpoint) SrcToString() string { return "" }
func (e endpoint) SrcIP() netip.Addr   { return netip.Addr{} }
func (e endpoint) DstIP() netip.Addr   { return e.Addr.Addr() }

func (e endpoint) DstToString() string {
	if e.Addr.IsValid() {
		return e.Addr.String()
	}
	return e.Origin.String()
}

func (e endpoint) DstToBytes() []byte {
	if e.Addr.IsValid() {
		b, _ := e.Addr.MarshalBinary() // never fails
		return b
	}
	return e.Origin[:]
}
