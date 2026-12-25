// Package flow plans how to split traffic between two nodes over several paths
// through the mesh. It solves a minimum-cost maximum-flow problem: the total rate
// is as high as the network allows, and among all such plans the traffic-weighted
// latency is lowest. See docs/design.md, section 9.
//
// Splitting serves to add up bandwidth. Low latency and loss need only a good
// single route, which package node selects, so the node does not use this yet.
package flow

import (
	"cmp"
	"math"
	"slices"
	"time"
)

// Node limits the traffic through one machine. Home connections are usually
// limited here, by their uplink, and not on individual links.
type Node[K comparable] struct {
	ID       K
	Up, Down int64 // bits per second
}

// Link is a usable direct path in one direction.
type Link[K comparable] struct {
	From, To K
	Capacity int64 // bits per second
	Latency  time.Duration
}

// Path is one share of the plan.
type Path[K comparable] struct {
	Hops    []K // from source to destination, inclusive
	Rate    int64
	Latency time.Duration
}

type edge struct {
	to       int
	capacity int64 // remaining
	cost     int64
	reverse  int // index in the edge list of to
	forward  bool
}

type graph [][]edge

func (g graph) add(from, to int, capacity, cost int64) {
	g[from] = append(g[from], edge{to: to, capacity: capacity, cost: cost, reverse: len(g[to]), forward: true})
	g[to] = append(g[to], edge{to: from, cost: -cost, reverse: len(g[from]) - 1})
}

// Plan returns the paths from src to dst that together carry as much of demand
// as possible, fastest first. Links that name unknown nodes are ignored.
func Plan[K comparable](nodes []Node[K], links []Link[K], src, dst K, demand int64) []Path[K] {
	// A flow network only limits edges, so machine i becomes a chain of vertices
	// whose edges carry its limits: 4i -Down-> 4i+1 -> 4i+2 -Up-> 4i+3. Links run
	// from the last vertex of one machine to the first of another.
	index := make(map[K]int, len(nodes))
	g := make(graph, 4*len(nodes))
	for i, n := range nodes {
		index[n.ID] = i
		g.add(4*i, 4*i+1, max(n.Down, 0), 0)
		g.add(4*i+1, 4*i+2, math.MaxInt64, 0)
		g.add(4*i+2, 4*i+3, max(n.Up, 0), 0)
	}
	s, okS := index[src]
	d, okD := index[dst]
	if !okS || !okD || s == d {
		return nil
	}
	for _, l := range links {
		from, okFrom := index[l.From]
		to, okTo := index[l.To]
		if okFrom && okTo && from != to && l.Capacity > 0 {
			g.add(4*from+3, 4*to, l.Capacity, int64(max(l.Latency, 0)))
		}
	}

	// The source starts behind its Down limit and the destination ends before
	// its Up limit.
	source, sink := 4*s+2, 4*d+1
	original := make([][]int64, len(g))
	for v := range g {
		for _, e := range g[v] {
			original[v] = append(original[v], e.capacity)
		}
	}
	for demand > 0 {
		pushed := g.augment(source, sink, demand)
		if pushed == 0 {
			break
		}
		demand -= pushed
	}

	// What an edge has lost is its flow. Peel off one path after another.
	used := make(graph, len(g))
	for v := range g {
		for i, e := range g[v] {
			if flow := original[v][i] - e.capacity; e.forward && flow > 0 {
				used[v] = append(used[v], edge{to: e.to, capacity: flow, cost: e.cost})
			}
		}
	}
	var paths []Path[K]
	for {
		rate, latency, vertices := used.peel(source, sink)
		if rate == 0 {
			break
		}
		path := Path[K]{Rate: rate, Latency: time.Duration(latency)}
		for i, v := range vertices {
			if i == 0 || v/4 != vertices[i-1]/4 {
				path.Hops = append(path.Hops, nodes[v/4].ID)
			}
		}
		paths = append(paths, path)
	}
	slices.SortStableFunc(paths, func(a, b Path[K]) int { return cmp.Compare(a.Latency, b.Latency) })
	return paths
}

// augment pushes flow along the cheapest residual path (Bellman-Ford, because
// residual edges have negative costs) and returns the amount.
func (g graph) augment(source, sink int, limit int64) int64 {
	type step struct{ vertex, edge int }
	const unreached = math.MaxInt64
	distance := make([]int64, len(g))
	previous := make([]step, len(g))
	for v := range distance {
		distance[v] = unreached
	}
	distance[source] = 0
	for changed := true; changed; {
		changed = false
		for v := range g {
			if distance[v] == unreached {
				continue
			}
			for i, e := range g[v] {
				if e.capacity > 0 && distance[v]+e.cost < distance[e.to] {
					distance[e.to] = distance[v] + e.cost
					previous[e.to] = step{v, i}
					changed = true
				}
			}
		}
	}
	if distance[sink] == unreached {
		return 0
	}
	for v := sink; v != source; v = previous[v].vertex {
		limit = min(limit, g[previous[v].vertex][previous[v].edge].capacity)
	}
	for v := sink; v != source; v = previous[v].vertex {
		e := &g[previous[v].vertex][previous[v].edge]
		e.capacity -= limit
		if back := &g[v][e.reverse]; back.capacity <= math.MaxInt64-limit {
			back.capacity += limit
		}
	}
	return limit
}

// peel removes one path from a flow. A minimum-cost flow has no cycles of
// positive cost; visited guards against cycles of zero cost.
func (g graph) peel(source, sink int) (rate, latency int64, vertices []int) {
	previous := map[int]*edge{}
	origin := map[int]int{source: source}
	queue := []int{source}
	for len(queue) > 0 && previous[sink] == nil {
		v := queue[0]
		queue = queue[1:]
		for i := range g[v] {
			e := &g[v][i]
			if _, visited := origin[e.to]; !visited && e.capacity > 0 {
				origin[e.to], previous[e.to] = v, e
				queue = append(queue, e.to)
			}
		}
	}
	if previous[sink] == nil {
		return 0, 0, nil
	}
	rate = math.MaxInt64
	for v := sink; v != source; v = origin[v] {
		rate = min(rate, previous[v].capacity)
		latency += previous[v].cost
		vertices = append(vertices, v)
	}
	for v := sink; v != source; v = origin[v] {
		previous[v].capacity -= rate
	}
	vertices = append(vertices, source)
	slices.Reverse(vertices)
	return rate, latency, vertices
}
