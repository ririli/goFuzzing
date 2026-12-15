package fuzzer

import (
	"context"
	"slices"

	"toolkit/internal/aftergo"
	"toolkit/internal/inference"
)

// instanceTree describes one execution. Runtime IDs validate the evidence,
// while paths identify the targets that can be scheduled on the next run.
type instanceTree struct {
	sessionWork
	instances map[aftergo.Path]int
	edges     map[aftergo.Path]aftergo.EntryEdge
	children  map[aftergo.Path][]aftergo.Path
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
		children:    make(map[aftergo.Path][]aftergo.Path),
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
		tree.children[parent] = append(tree.children[parent], path)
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
	for _, paths := range tree.children {
		if !tree.sort(paths, func(i, j int) bool {
			left, right := tree.edges[paths[i]], tree.edges[paths[j]]
			return left.Seq < right.Seq || left.Seq == right.Seq && left.Path < right.Path
		}) {
			return tree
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

func (t instanceTree) neighbors(path aftergo.Path, disabled inference.Disabled, visit func(aftergo.Path, float64, inference.Rule)) {
	parent := path.Parent()
	if parent != "" && !disabled.Has(inference.GParent) {
		visit(parent, 0.5, inference.GParent)
	}
	if !disabled.Has(inference.GChild) {
		for _, child := range t.children[path] {
			if t.canceled() {
				return
			}
			visit(child, 0.3, inference.GChild)
		}
	}
	if !disabled.Has(inference.GSibling) {
		for _, sibling := range t.children[parent] {
			if t.canceled() {
				return
			}
			if sibling != path {
				visit(sibling, 0.5, inference.GSibling)
			}
		}
	}
}

func (t instanceTree) confirmed(owner aftergo.Path, site uint64, seq int) bool {
	sites := t.launches[owner]
	return site != 0 && seq > 0 && seq <= len(sites) && sites[seq-1] == site
}

func (t instanceTree) afterTarget(owner, entry aftergo.Path, site uint64, seq int) aftergo.Target {
	branch := t.edges[owner.BranchTo(entry)]
	if site == 0 || branch.Seq == 0 || branch.Seq > seq ||
		branch.Seq == seq && branch.Site != site || entry == owner.Child(site, seq) {
		return aftergo.Target{}
	}
	return aftergo.Target{Owner: owner.Site(), OwnerPath: owner, AfterSite: site, AfterSeq: seq, EntryPath: entry}
}

func (t instanceTree) inferAfter(owner, entry aftergo.Path, spawn *spawnCorpus, confidence float64, rule inference.Rule) {
	branch := t.edges[owner.BranchTo(entry)]
	sites := t.launches[owner]
	if !t.confirmed(owner, branch.Site, branch.Seq) {
		return
	}
	for index := branch.Seq - 1; index < len(sites); index++ {
		if t.canceled() {
			return
		}
		spawn.add(t.afterTarget(owner, entry, sites[index], index+1), confidence, rule)
	}
}

func (t instanceTree) mutateEntry(event aftergo.EntryEvent, disabled inference.Disabled, entry *entryCorpus, spawn *spawnCorpus) {
	left, right := event.Target.Left, event.Target.Right
	if event.Status != aftergo.Covered || event.LeftInstance <= 0 || event.RightInstance <= 0 ||
		event.LeftInstance == event.RightInstance ||
		t.instances[left] != event.LeftInstance || t.instances[right] != event.RightInstance {
		return
	}
	replace := func(fixed, moving aftergo.Path) {
		t.neighbors(moving, disabled, func(replacement aftergo.Path, confidence float64, rule inference.Rule) {
			if replacement == fixed || t.canceled() {
				return
			}
			entry.addTarget(aftergo.NewEntryTarget(fixed, replacement), confidence, rule)
			switch {
			case fixed.AncestorOf(replacement):
				t.inferAfter(fixed, replacement, spawn, confidence, rule)
			case replacement.AncestorOf(fixed):
				t.inferAfter(replacement, fixed, spawn, confidence, rule)
			}
		})
	}
	replace(left, right)
	replace(right, left)
}

func (t instanceTree) mutateAfter(event aftergo.Event, disabled inference.Disabled, spawn *spawnCorpus) {
	target := event.Target
	owner, entry := target.OwnerPath, target.EntryPath
	if event.Status != aftergo.Covered || event.Instance <= 0 || event.EntryInstance <= 0 ||
		event.Instance == event.EntryInstance || t.instances[owner] != event.Instance ||
		t.instances[entry] != event.EntryInstance ||
		t.afterTarget(owner, entry, target.AfterSite, target.AfterSeq) != target {
		return
	}
	if next := owner.BranchTo(entry); next != entry {
		t.inferAfter(next, entry, spawn, 0.3, 0)
	}
	t.neighbors(entry, disabled, func(replacement aftergo.Path, confidence float64, rule inference.Rule) {
		spawn.add(t.afterTarget(owner, replacement, target.AfterSite, target.AfterSeq), confidence, rule)
	})
}
