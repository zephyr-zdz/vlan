package flow

import (
	"math/rand/v2"
	"reflect"
	"testing"
	"time"
)

const (
	mbit = 1_000_000
	ms   = time.Millisecond
	lots = 1000 * mbit
)

func node(id string, up, down int64) Node[string] {
	return Node[string]{ID: id, Up: up * mbit, Down: down * mbit}
}

func link(from, to string, capacity int64, latency time.Duration) Link[string] {
	return Link[string]{From: from, To: to, Capacity: capacity * mbit, Latency: latency}
}

func total[K comparable](paths []Path[K]) (rate int64) {
	for _, p := range paths {
		rate += p.Rate
	}
	return rate
}

func TestSplitsWhenTheDirectLinkIsTheBottleneck(t *testing.T) {
	nodes := []Node[string]{node("a", 100, 100), node("b", 100, 100), node("c", 30, 100), node("vps", 50, 50)}
	links := []Link[string]{
		link("a", "b", 10, 200*ms),
		link("a", "c", 100, 10*ms), link("c", "b", 100, 10*ms),
		link("a", "vps", 100, 30*ms), link("vps", "b", 100, 30*ms),
	}
	want := []Path[string]{
		{[]string{"a", "c", "b"}, 30 * mbit, 20 * ms},   // limited by c's uplink
		{[]string{"a", "vps", "b"}, 50 * mbit, 60 * ms}, // limited by the VPS
		{[]string{"a", "b"}, 10 * mbit, 200 * ms},       // limited by the link
	}
	if got := Plan(nodes, links, "a", "b", lots); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	// A small demand uses only the fastest path.
	if got := Plan(nodes, links, "a", "b", 5*mbit); len(got) != 1 || got[0].Rate != 5*mbit || len(got[0].Hops) != 3 {
		t.Fatalf("got %+v", got)
	}
}

// Relays cannot help beyond the sender's own uplink, a cut that every path
// crosses.
func TestSourceUplinkBoundsTheTotal(t *testing.T) {
	nodes := []Node[string]{node("a", 20, 100), node("b", 100, 100), node("c", 100, 100)}
	links := []Link[string]{link("a", "b", 100, 10*ms), link("a", "c", 100, 1*ms), link("c", "b", 100, 1*ms)}
	if got := total(Plan(nodes, links, "a", "b", lots)); got != 20*mbit {
		t.Fatalf("got %d", got)
	}
}

func TestNoPath(t *testing.T) {
	nodes := []Node[string]{node("a", 1, 1), node("b", 1, 1)}
	for _, links := range [][]Link[string]{nil, {link("b", "a", 1, ms)}, {link("a", "x", 1, ms)}} {
		if got := Plan(nodes, links, "a", "b", lots); got != nil {
			t.Fatalf("got %+v", got)
		}
	}
	if got := Plan(nodes, nil, "a", "a", lots); got != nil {
		t.Fatalf("got %+v", got)
	}
}

// On random meshes the plan must respect every limit and reach the minimum cut,
// which small meshes allow to be found by trying all cuts.
func TestRandomMeshesReachTheMinimumCut(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for range 500 {
		const n = 5
		var nodes []Node[int]
		var links []Link[int]
		for i := range n {
			nodes = append(nodes, Node[int]{i, random.Int64N(20), random.Int64N(20)})
			for j := range n {
				if i != j && random.IntN(3) > 0 {
					links = append(links, Link[int]{i, j, random.Int64N(20), time.Duration(random.IntN(50))})
				}
			}
		}
		paths := Plan(nodes, links, 0, 1, lots)

		up, down := make([]int64, n), make([]int64, n)
		carried := map[[2]int]int64{}
		for _, p := range paths {
			if p.Rate <= 0 || p.Hops[0] != 0 || p.Hops[len(p.Hops)-1] != 1 {
				t.Fatalf("bad path %+v", p)
			}
			for i := 1; i < len(p.Hops); i++ {
				from, to := p.Hops[i-1], p.Hops[i]
				up[from] += p.Rate
				down[to] += p.Rate
				carried[[2]int{from, to}] += p.Rate
			}
		}
		for i, node := range nodes {
			if up[i] > node.Up || down[i] > node.Down {
				t.Fatalf("node %d over its limit: %+v", i, paths)
			}
		}
		for _, l := range links {
			if carried[[2]int{l.From, l.To}] > l.Capacity {
				t.Fatalf("link over its capacity: %+v", l)
			}
		}
		if got, want := total(paths), minimumCut(nodes, links); got != want {
			t.Fatalf("rate %d, minimum cut %d", got, want)
		}
	}
}

// minimumCut tries every cut between node 0 and node 1. Each machine has a
// receiving and a sending side, which a cut may separate at the cost of nothing
// but the limits it crosses.
func minimumCut(nodes []Node[int], links []Link[int]) int64 {
	const inf = int64(1) << 40
	n := len(nodes)
	// Vertices: 3i entry, 3i+1 middle, 3i+2 exit.
	type edge struct {
		from, to int
		capacity int64
	}
	var edges []edge
	for i, node := range nodes {
		edges = append(edges, edge{3 * i, 3*i + 1, node.Down}, edge{3*i + 1, 3*i + 2, node.Up})
	}
	for _, l := range links {
		edges = append(edges, edge{3*l.From + 2, 3 * l.To, l.Capacity})
	}
	best := inf
	for set := range 1 << (3 * n) {
		if set>>1&1 == 0 || set>>4&1 == 1 {
			continue // the source is inside and the sink outside
		}
		var cut int64
		for _, e := range edges {
			if set>>e.from&1 == 1 && set>>e.to&1 == 0 {
				cut += e.capacity
			}
		}
		best = min(best, cut)
	}
	return best
}
