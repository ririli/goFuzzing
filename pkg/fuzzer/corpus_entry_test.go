package fuzzer

import (
	"testing"

	"toolkit/internal/aftergo"
	"toolkit/pkg/feedback"
)

func TestEntryCorpusPrunesOnlyAncestorInstances(t *testing.T) {
	root := aftergo.RootPath("TestEntry_1")
	a1, a2 := root.Child(10, 1), root.Child(10, 2)
	d1, d2 := a1.Child(20, 1), a2.Child(20, 1)
	l1, l2 := d1.Child(30, 1), d2.Child(30, 1)
	edges := []aftergo.EntryEdge{
		{Parent: 1, Child: 2, Site: 30, Seq: 1, Path: l1},
		{Parent: 7, Child: 3, Site: 10, Seq: 1, Path: a1},
		{Parent: 3, Child: 1, Site: 20, Seq: 1, Path: d1},
		{Parent: 7, Child: 4, Site: 10, Seq: 2, Path: a2},
		{Parent: 4, Child: 5, Site: 20, Seq: 1, Path: d2},
		{Parent: 5, Child: 6, Site: 30, Seq: 1, Path: l2},
	}
	for _, reduce := range []bool{false, true} {
		pool := newEntryCorpus(t.Context(), reduce)
		tree := newInstanceTree(t.Context(), edges, nil)
		pool.addTrace(tree)
		pool.addGroup(unorderedPairIDs(10, 30), 0.5)
		pool.addGroup(unorderedPairIDs(10, 99), 0.5)
		if pool.addTrace(tree) {
			t.Fatal("repeated trace added a second witness")
		}
		legacy := pool.legacyPairs(map[string]*feedback.GortPairInfo{
			"observed": {Gid1: 10, Gid2: 30},
			"unknown":  {Gid1: 10, Gid2: 99},
		})
		if len(legacy) != 1 || legacy["unknown"] == nil {
			t.Fatalf("legacy inputs = %v", legacy)
		}
		seen := make(map[aftergo.EntryTarget]bool)
		for target := nextEntry(pool); target != nil; target = nextEntry(pool) {
			if seen[*target] || !pool.tried[*target].inFlight {
				t.Fatalf("duplicate or unexpected target %s", target)
			}
			seen[*target] = true
		}
		for _, target := range []aftergo.EntryTarget{
			aftergo.NewEntryTarget(a1, a2), aftergo.NewEntryTarget(a1, l2), aftergo.NewEntryTarget(a2, l1),
		} {
			if !seen[target] {
				t.Errorf("lost feasible candidate %s", target)
			}
		}
		for _, target := range []aftergo.EntryTarget{aftergo.NewEntryTarget(a1, l1), aftergo.NewEntryTarget(a2, l2)} {
			if seen[target] == reduce {
				t.Errorf("ancestor dispatched=%t with reduction=%t for %s", seen[target], reduce, target)
			}
		}
		if reduce && pool.pruned.Load() != 2 {
			t.Errorf("pruned %d candidates, want 2", pool.pruned.Load())
		}
	}
}

func TestEntryCorpusRequiresChainWithinOneExecution(t *testing.T) {
	root := aftergo.RootPath("TestEntry_1")
	a, b, c := root.Child(10, 1), root.Child(20, 2), root.Child(30, 3)
	pool := newEntryCorpus(t.Context(), true)
	pool.addGroup(unorderedPairIDs(10, 20), 0.5)
	pool.addGroup(unorderedPairIDs(20, 40), 0.5)
	pool.addTrace(newInstanceTree(t.Context(), []aftergo.EntryEdge{
		{Parent: 1, Child: 2, Site: 10, Seq: 1, Path: a},
		{Parent: 1, Child: 9, Site: 30, Seq: 3, Path: c},
	}, nil))
	pool.addTrace(newInstanceTree(t.Context(), []aftergo.EntryEdge{
		{Parent: 3, Child: 4, Site: 20, Seq: 2, Path: b},
		{Parent: 3, Child: 5, Site: 30, Seq: 3, Path: c},
		{Parent: 9, Child: 10, Site: 40, Seq: 1, Path: c.Child(40, 1)},
	}, nil))
	if target := nextEntry(pool); target != nil {
		t.Fatalf("target %s assembled from different executions or an incomplete path", target)
	}
}

func TestMuRetriesStopAtDispatchLimit(t *testing.T) {
	root := aftergo.RootPath("Test")
	a, b := root.Child(1, 1), root.Child(2, 2)
	pool := newEntryCorpus(t.Context(), true)
	pool.addTrace(newInstanceTree(t.Context(), []aftergo.EntryEdge{
		{Parent: 1, Child: 2, Site: 1, Seq: 1, Path: a}, {Parent: 1, Child: 3, Site: 2, Seq: 2, Path: b},
	}, nil))
	pool.addGroup(unorderedPairIDs(1, 2), 1)
	for i := 1; i <= maxEntryAttempts; i++ {
		target := nextEntry(pool)
		if target == nil || *target != aftergo.NewEntryTarget(a, b) || nextEntry(pool) != nil {
			t.Fatalf("dispatch %d: %v", i, target)
		}
		pool.release(*target)
		pool.release(*target)
	}
	if got := nextEntry(pool); got != nil {
		t.Fatalf("unexpected extra dispatch %v", got)
	}
}

// Exercise the same selector as the mu worker, without site candidates.
func nextEntry(pool *entryCorpus) *aftergo.EntryTarget {
	phase := uint32(1)
	corpus := NewCorpusGort(&phase)
	corpus.entry = pool
	input := corpus.GetInput()
	if input == nil {
		return nil
	}
	return &input.Entries[0]
}
