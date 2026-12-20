package fuzzer

import (
	"path/filepath"
	"testing"

	"toolkit/internal/aftergo"
	"toolkit/pkg/feedback"
)

func repeatedSites(t *testing.T, n, m int) instanceTree {
	root := aftergo.RootPath(t.Name())
	var edges []aftergo.EntryEdge
	for i := 1; i <= n+m; i++ {
		id := uint64(10)
		if i > n {
			id = 20
		}
		edges = append(edges, aftergo.EntryEdge{Parent: 1, Child: i + 1, Site: id, Seq: i, Path: root.Child(id, i)})
	}
	return newInstanceTree(t.Context(), edges, nil)
}

func TestGlobalGroupedInstances(t *testing.T) {
	s := newGlobalSearch(t.Context())
	s.capacity = 64
	s.observe(repeatedSites(t, 10, 5), []*feedback.GortPairInfo{{Gid1: 10, Gid2: 20, SourceType: "observed", IsObserved: true}}, true)
	b, in := s.dispatch(1, t.Name())
	if len(in.Entries) != 3 || len(s.known) != 3 || len(s.groups) != 3 {
		t.Fatalf("want three groups: %+v", in)
	}
	if other, _ := s.dispatch(1, t.Name()); other != nil {
		t.Fatal("concurrent dispatch for same site group")
	}
	prev := map[pairIDs]aftergo.EntryTarget{}
	for _, p := range in.Entries {
		if !p.Valid() || p.AncestorPair() {
			t.Fatal(p)
		}
		prev[entryPairIDs(p)] = p
	}
	if len(prev) != 3 {
		t.Fatal(prev)
	}
	run := &RunContext{outcome: executionCompleted, Out: Output{started: true}, globalBatch: b}
	s.apply(run, true, 1, t.Name(), 1)
	retry, input := s.dispatch(1, t.Name())
	if len(input.Entries) != 3 {
		t.Fatal(input)
	}
	done := &RunContext{outcome: executionCompleted, Out: Output{started: true}, globalBatch: retry}
	started := map[instancePair]bool{}
	for _, a := range retry.assignments {
		p := a.target.pair.entryTarget()
		if prev[entryPairIDs(p)] == p {
			t.Fatal("reused failed instance", p)
		}
		started[a.target.originalPair] = true
		done.entryResults = append(done.entryResults, aftergo.EntryEvent{Target: p, Status: aftergo.Covered})
	}
	s.apply(done, true, 1, t.Name(), 2)
	s.observe(repeatedSites(t, 12, 6), nil, true)
	if again, _ := s.dispatch(1, t.Name()); again != nil {
		t.Fatal("covered group reopened")
	}
	c := freezeGlobalCompletion(s, started, "test", 2)
	if pairs, _ := c.dispatch(t.Context()); len(pairs) != 0 || c.mainSent != 3 || c.mainInstances != 6 || c.mainInstanceHits != 3 {
		t.Fatalf("wrong coverage: %+v", c)
	}
}

func TestGlobalGroupedLazyResume(t *testing.T) {
	s := newGlobalSearch(t.Context())
	s.observe(repeatedSites(t, 10, 5), nil, true)
	s.observe(repeatedSites(t, 11, 5), nil, true)
	c := freezeGlobalCompletion(s, nil, "test", 0)
	first, ok := c.next(t.Context())
	if !ok {
		t.Fatal("missing first group")
	}
	c.record(RunContext{Out: Output{started: true}, completionPairs: []instancePair{first}})
	path := filepath.Join(t.TempDir(), "checkpoint")
	if err := c.save(path); err != nil {
		t.Fatal(err)
	}
	restored, err := loadGlobalCompletion(path)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := restored.dispatch(t.Context())
	if len(got) != 2 || !restored.exhausted() {
		t.Fatalf("expected two remaining groups: %+v", got)
	}
	for _, p := range got {
		if entryPairIDs(p.entryTarget()) == entryPairIDs(first.entryTarget()) || !p.valid() {
			t.Fatal(p)
		}
	}
}

func TestGlobalGroupedTimeoutAlternative(t *testing.T) {
	s := newGlobalSearch(t.Context())
	s.timeoutPolicy = "prune"
	s.observe(repeatedSites(t, 3, 0), nil, true)
	root := aftergo.RootPath(t.Name())
	a, b, h := root.Child(10, 1), root.Child(10, 2), root.Child(99, 4)
	timeouts(&s.graph, a, h, 3)
	timeouts(&s.graph, h, b, 3)
	c := freezeGlobalCompletion(s, nil, "test", 0)
	got, _ := c.dispatch(t.Context())
	if len(got) != 1 || got[0] == globalEntry(a, b) || c.timeoutPruned != 0 {
		t.Fatal("one hint pruned all instances", got)
	}
	_, input := s.dispatch(1, t.Name())
	if input == nil || len(input.Entries) != 1 || input.Entries[0] == aftergo.NewEntryTarget(a, b) {
		t.Fatal(input)
	}
}

func TestInstanceRotationCoversEachLegalPairOnce(t *testing.T) {
	for n := 1; n <= 10; n++ {
		_, entries, _ := instanceWitness(repeatedSites(t, n, 5))
		w, _ := groupEntries(entries)
		for ids, want := range map[pairIDs]int{{10, 10}: n * (n - 1) / 2, {10, 20}: 5 * n} {
			var it instanceCursor
			seen := map[instancePair]bool{}
			for {
				p, ok := it.next(w, ids)
				if !ok {
					break
				}
				if !p.valid() || seen[p] || entryPairIDs(p.entryTarget()) != ids {
					t.Fatal(n, ids, p)
				}
				seen[p] = true
			}
			if len(seen) != want {
				t.Fatal(n, ids, len(seen), want)
			}
		}
	}
}

func TestGroupedSelectionNeverMixesWitnesses(t *testing.T) {
	root := aftergo.RootPath(t.Name())
	a, b := root.Child(1, 1), root.Child(1, 2)
	c, d := a.Child(2, 1), b.Child(2, 1)
	pool := []siteWitness{{1: {{path: a}}, 2: {{path: c}}}, {1: {{path: b}}, 2: {{path: d}}}}
	var it instanceCursor
	if p, ok := it.pick(t.Context(), pool, pairIDs{1, 2}, instancePair{}, nil); ok {
		t.Fatal("ancestor or cross-witness pair", p)
	}
	pool = append(pool, siteWitness{1: {{path: a}, {path: b}}, 2: {{path: c}}})
	p, ok := it.pick(t.Context(), pool, pairIDs{1, 2}, instancePair{}, nil)
	if !ok || p != globalEntry(b, c) {
		t.Fatal("missed legal alternative", p)
	}
	if _, ok := it.pick(t.Context(), pool, pairIDs{1, 2}, p, nil); ok {
		t.Fatal("unexpected alternative")
	}
}
