package fuzzer

import (
	"path/filepath"
	"testing"

	"toolkit/internal/aftergo"
	"toolkit/pkg/analysis"
)

func timeouts(g *timeoutGraph, x, y aftergo.Path, n int) {
	for i := 0; i < n; i++ {
		e := aftergo.EntryEvent{Status: aftergo.Timeout, Target: aftergo.EntryTarget{Left: x, Right: y}, LeftInstance: 1}
		if i%2 != 0 {
			e.Target.Left, e.Target.Right = y, x
			e.LeftInstance, e.RightInstance = 0, 1
		}
		g.observe(entryFeedback(e))
	}
}

func TestTimeoutEvidence(t *testing.T) {
	p, _ := globalExample(t)
	d, h, i, k := p["D"], p["H"], p["I"], p["K"]
	target := globalEntry(d, i)
	var g timeoutGraph
	check := func(via aftergo.Path) {
		t.Helper()
		if got := g.hint(target); got.via != via {
			t.Fatalf("via %q, want %q", got.via, via)
		}
	}
	timeouts(&g, d, h, 2)
	timeouts(&g, h, i, 3)
	check("")
	timeouts(&g, d, h, 1)
	check(h)
	if g.hint(globalAfter(p["Test"], p["A"], i)).side != 0 {
		t.Fatal("AfterGo was inferred")
	}
	timeouts(&g, i, k, 3)
	if g.hint(globalEntry(d, k)).side != 0 {
		t.Fatal("three-hop inference")
	}
	timeouts(&g, k, d, 3)
	check("")
	g.observe(aftergo.NewEntryTarget(i, k), globalFeedback{status: aftergo.Covered})
	check(h)
	timeouts(&g, i, d, 1)
	check("")
	g = timeoutGraph{}
	timeouts(&g, d, h, 1)
	timeouts(&g, h, d, 1)
	timeouts(&g, d, h, 3)
	timeouts(&g, h, i, 3)
	check("")
	g = timeoutGraph{}
	timeouts(&g, d, h, 3)
	timeouts(&g, h.Parent().Child(h.Site(), 99), i, 3)
	check("")
	timeouts(&g, h, i, 3)
	check(h)
	timeouts(&g, d, k, 3)
	timeouts(&g, k, i, 3)
	g.observe(aftergo.NewEntryTarget(d, h), globalFeedback{status: aftergo.Covered})
	check(k)
	timeouts(&g, i, k, 1)
	check("")
	for _, status := range []string{aftergo.Interrupted, aftergo.Unmatched, aftergo.Timeout} {
		e := aftergo.EntryEvent{Target: target.entryTarget(), Status: status, LeftInstance: 1, RightInstance: 1}
		g.observe(entryFeedback(e))
	}
	if _, ok := g.Evidence[target.entryTarget()]; ok {
		t.Fatal("ambiguous evidence")
	}
}

func TestEntryPolicyRanking(t *testing.T) {
	p, _ := globalExample(t)
	d, h, i := p["D"], p["H"], p["I"]
	target := globalEntry(d, i)
	setup := func() *globalSearch {
		s := newGlobalSearch(t.Context())
		timeouts(&s.graph, d, h, 3)
		timeouts(&s.graph, h, i, 3)
		s.products[structuralEntries] = []instanceProduct{{left: []instancePoint{target.first}, right: []instancePoint{target.second, {path: p["C"]}}}}
		return s
	}
	s := setup()
	r := s.rank(&globalCandidate{pair: target})
	if r.score != 0.85 || r.original != 1 {
		t.Fatalf("default rank %+v", r)
	}
	b, _ := s.dispatch(1, t.Name())
	if b.assignments[0].target.pair == target {
		t.Fatal("no demotion")
	}
	b, _ = s.dispatch(1, t.Name())
	if b == nil || b.assignments[0].target.pair != target {
		t.Fatal("demoted pair not selectable")
	}
	run := RunContext{globalBatch: b, entryResults: []aftergo.EntryEvent{{Target: target.entryTarget(), Status: aftergo.Covered}}}
	s.apply(&run, true, 1, t.Name(), 1)
	if s.timeoutStats.reducedCovered != 1 || s.graph.via(d, i) != h {
		t.Fatal("counterexample invalidated source edges")
	}
	s = setup()
	s.slots = 3
	b, _ = s.dispatch(1, t.Name())
	if a := b.assignments[0]; a.target.pair != target || a.score != 1 || !a.firstTry {
		t.Fatal("exploration score changed")
	}
	s = setup()
	s.timeoutPolicy = "prune"
	s.slots = 3
	b, _ = s.dispatch(1, t.Name())
	if b.assignments[0].target.pair == target {
		t.Fatal("exploration bypassed prune")
	}
	if b, _ = s.dispatch(1, t.Name()); b != nil {
		t.Fatal("pruned target dispatched")
	}
	for c := range s.pending {
		if c.attempts != 0 || c.timeouts != 0 || len(s.retired) != 0 {
			t.Fatal("inference changed state")
		}
	}
	timeouts(&s.graph, h, d, 1)
	b, _ = s.dispatch(1, t.Name())
	if b == nil || b.assignments[0].target.pair != target {
		t.Fatal("prune did not reverse")
	}
	s = setup()
	s.setRandom(7)
	if s.rank(&globalCandidate{pair: target}).score != 1 {
		t.Fatal("random control changed")
	}
	s = setup()
	s.timeoutPolicy = "off"
	if s.rank(&globalCandidate{pair: target}).score != 1 {
		t.Fatal("policy off changed ranking")
	}
}

func TestAppliedTimeoutChain(t *testing.T) {
	p, _ := globalExample(t)
	d, h, i := p["D"], p["H"], p["I"]
	s := newGlobalSearch(t.Context())
	// Feed six batches through apply, reversing the serialized selector.
	for _, edge := range [][2]aftergo.Path{{d, h}, {h, i}} {
		pair := globalEntry(edge[0], edge[1])
		c := &globalCandidate{pair: pair, lane: structuralEntries}
		s.pending[c] = true
		s.untried[c.lane]++
		for n := range 3 {
			b, _ := s.dispatch(1, t.Name())
			event := aftergo.EntryEvent{Target: aftergo.EntryTarget{Left: edge[1], Right: edge[0]}, Status: aftergo.Timeout, RightInstance: 4}
			run := &RunContext{outcome: executionCompleted, globalBatch: b, entryResults: []aftergo.EntryEvent{event, event}}
			s.apply(run, false, 1, t.Name(), b.id)
			s.apply(run, false, 1, t.Name(), b.id)
			if s.graph.Out[edge[0]][edge[1]] != (n == 2) {
				t.Fatal("evidence lost or counted twice")
			}
		}
		delete(s.pending, c)
	}
	c := &globalCandidate{pair: globalEntry(d, i)}
	if got := s.rank(c); got.score != 0.85 || got.hint.via != h {
		t.Fatalf("missing inference: %+v", got)
	}
	// One retired neighbor that waits on D and misses B, parent of I.
	old := globalEntry(d, p["B"])
	neighbor := &globalCandidate{pair: old, waiter: firstSide}
	if old.second.path == d {
		neighbor.waiter = secondSide
	}
	s.retired = []*globalCandidate{neighbor}
	if got := s.rank(c); got.original != 0.90 || got.score != 0.85 {
		t.Fatalf("weak neighbor: %+v", got)
	}
	neighbor.stableDirection = true
	if got := s.rank(c); got.score != 0.75 {
		t.Fatalf("strong neighbor: %+v", got)
	}
}

func TestDefaultSSAFilter(t *testing.T) {
	p, _ := globalExample(t)
	pair := globalEntry(p["D"], p["I"])
	idx := &analysis.Index{Sites: map[uint64]*analysis.Summary{
		p["D"].Site(): {},
		p["I"].Site(): {},
	}}
	cfg := DefaultConfig()
	if cfg.SSAMode != "prune" {
		t.Fatalf("default SSA mode = %q", cfg.SSAMode)
	}
	check := func(want bool) {
		t.Helper()
		s := newGlobalSearch(t.Context())
		s.configure(cfg)
		if s.filter.skip(pair) != want || s.timeoutPolicy != "downweight" {
			t.Fatalf("mode=%s index=%t: want prune=%t and timeout downweight", cfg.SSAMode, cfg.SSAIndex != nil, want)
		}
	}
	check(false) // A legacy binary has no verified index.
	cfg.SSAIndex = idx
	check(true)
	cfg.SSAMode = "off"
	check(false)
	cfg.SSAMode = "record"
	check(false)
}

func TestSSACountsSiteGroupsOnce(t *testing.T) {
	root := aftergo.RootPath("TestGroups")
	var paths []aftergo.Path
	for i := 1; i <= 15; i++ {
		site := uint64(1)
		if i > 10 {
			site = 2
		}
		paths = append(paths, root.Child(site, i))
	}
	f := entryFilter{Mode: "record", index: &analysis.Index{Sites: map[uint64]*analysis.Summary{
		1: {Writes: analysis.Set{"x": true}}, 2: {Writes: analysis.Set{"y": true}},
	}}}
	for i, x := range paths {
		for _, y := range paths[i+1:] {
			if f.skip(globalEntry(y, x)) {
				t.Fatal("record rejected an instance")
			}
		}
	}
	if len(f.SitePairs) != 3 || f.Counts["direct"] != 2 || f.SameCounts["direct"] != 2 || f.Counts["independent"] != 1 || f.SameCounts["independent"] != 0 {
		t.Fatalf("wrong site grouping: %+v", f)
	}
}

func TestEntryFiltersResume(t *testing.T) {
	p, _ := globalExample(t)
	d, h, i, c := p["D"], p["H"], p["I"], p["C"]
	idx := &analysis.Index{Digest: "manifest", Sites: map[uint64]*analysis.Summary{d.Site(): {Writes: analysis.Set{"x": true}}, i.Site(): {Reads: analysis.Set{"x": true}}, c.Site(): {}}}
	cfg := &Config{SSAMode: "prune", SSAIndex: idx, TimeoutPolicy: "prune"}
	s := newGlobalSearch(t.Context())
	s.configure(cfg)
	timeouts(&s.graph, d, h, 3)
	timeouts(&s.graph, h, i, 3)
	product := instanceProduct{left: []instancePoint{{path: d}}, right: []instancePoint{{path: c}, {path: i}, {path: h}}}
	s.products[overlapEntries] = []instanceProduct{{left: product.left, right: product.right[:1]}}
	s.products[structuralEntries] = []instanceProduct{product}
	s.refill(overlapEntries)
	if len(s.known) != 0 || s.filter.Counts["independent"] != 1 {
		t.Fatal("overlap bypassed filter")
	}
	completion := freezeGlobalCompletion(s, nil, "test", 0)
	path := filepath.Join(t.TempDir(), "coverage")
	if err := completion.save(path); err != nil {
		t.Fatal(err)
	}
	restored, err := loadGlobalCompletion(path)
	if err != nil {
		t.Fatal(err)
	}
	if restored.attach(newGlobalSearch(t.Context())) == nil {
		t.Fatal("wrong policy accepted")
	}
	if err := restored.attach(s); err != nil {
		t.Fatal(err)
	}
	if len(restored.filter.SitePairs) != 1 {
		t.Fatal("lost site group on resume")
	}
	got, _ := restored.dispatch(t.Context())
	if len(got) != 1 || got[0] != globalEntry(d, h) || restored.timeoutPruned != 1 || restored.filter.Counts["independent"] != 1 || restored.filter.Counts["missing"] != 1 {
		t.Fatalf("wrong resumed candidates: %v %+v", got, restored)
	}
	s = newGlobalSearch(t.Context())
	cfg.SSAMode = "record"
	s.configure(cfg)
	s.products[structuralEntries] = []instanceProduct{product}
	s.refill(structuralEntries)
	if len(s.known) != 3 || s.filter.Counts["independent"] != 1 {
		t.Fatal("record mode pruned")
	}
	if s.filter.skip(globalAfter(p["Test"], p["A"], c)) {
		t.Fatal("AfterGo filtered")
	}
}
