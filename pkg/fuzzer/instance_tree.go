package fuzzer

import (
	"context"
	"slices"

	"toolkit/internal/aftergo"
)

// instanceTree describes one execution. Runtime IDs validate the evidence,
// while paths identify the targets that can be scheduled on the next run.
type instanceTree struct {
	sessionWork
	instances map[aftergo.Path]int
	edges     map[aftergo.Path]aftergo.EntryEdge
	launches  map[aftergo.Path][]uint64
}

func readInstanceTree(ctx context.Context, output string) instanceTree {
	var edges []aftergo.EntryEdge
	aftergo.ReadLines(ctx, output, aftergo.EntryEdgeLine, func(edge aftergo.EntryEdge) {
		edges = append(edges, edge)
	})
	var launches []aftergo.Trace
	aftergo.ReadLines(ctx, output, aftergo.TraceLine, func(trace aftergo.Trace) {
		launches = append(launches, trace)
	})
	return newInstanceTree(ctx, edges, launches)
}

func newInstanceTree(ctx context.Context, edges []aftergo.EntryEdge, traces []aftergo.Trace) instanceTree {
	if len(edges) == 0 {
		return instanceTree{}
	}
	tree := instanceTree{
		sessionWork: sessionWork{ctx: ctx},
		instances:   make(map[aftergo.Path]int),
		edges:       make(map[aftergo.Path]aftergo.EntryEdge),
		launches:    make(map[aftergo.Path][]uint64),
	}
	byID := make(map[int]aftergo.Path)
	byPath := make(map[aftergo.Path]int)
	claim := func(path aftergo.Path, id int) {
		if current, ok := byID[id]; ok && current != path {
			byID[id] = ""
		} else {
			byID[id] = path
		}
		if current, ok := byPath[path]; ok && current != id {
			byPath[path] = 0
		} else {
			byPath[path] = id
		}
	}
	candidates := make(map[aftergo.Path]aftergo.EntryEdge, len(edges))
	for _, edge := range edges {
		if tree.canceled() {
			return tree
		}
		parent := edge.Path.Parent()
		if edge.Parent <= 0 || edge.Child <= 0 || edge.Parent == edge.Child ||
			!edge.Path.Valid() || parent.Child(edge.Site, edge.Seq) != edge.Path {
			continue
		}
		claim(parent, edge.Parent)
		claim(edge.Path, edge.Child)
		candidates[edge.Path] = edge
	}
	var complete func(aftergo.Path, int) bool
	complete = func(path aftergo.Path, id int) bool {
		if tree.canceled() || byPath[path] != id || byID[id] != path {
			return false
		}
		if verified, ok := tree.instances[path]; ok {
			return verified == id
		}
		parent := path.Parent()
		if parent == "" {
			tree.instances[path] = id
			return true
		}
		edge, ok := candidates[path]
		if !ok || !complete(parent, edge.Parent) {
			return false
		}
		tree.instances[path] = id
		tree.edges[path] = edge
		return true
	}
	for path, edge := range candidates {
		if tree.canceled() {
			return tree
		}
		complete(path, edge.Child)
	}
	// A test root may report a launch before any of its children enter.
	// Its own trace can identify it if no entry edge already claimed its identity.
	for _, trace := range traces {
		if tree.canceled() {
			return tree
		}
		if trace.Instance <= 0 || trace.Owner != 0 || trace.Path.Parent() != "" || !trace.Path.Valid() {
			continue
		}
		_, pathClaimed := byPath[trace.Path]
		_, idClaimed := byID[trace.Instance]
		if !pathClaimed && !idClaimed {
			claim(trace.Path, trace.Instance)
			tree.instances[trace.Path] = trace.Instance
		}
	}
	for _, trace := range traces {
		if tree.canceled() {
			return tree
		}
		if trace.Instance <= 0 || tree.instances[trace.Path] != trace.Instance || trace.Path.Site() != trace.Owner {
			continue
		}
		if sites, seen := tree.launches[trace.Path]; !seen {
			tree.launches[trace.Path] = trace.Sites
		} else if !slices.Equal(sites, trace.Sites) {
			tree.launches[trace.Path] = nil
		}
	}
	return tree
}
