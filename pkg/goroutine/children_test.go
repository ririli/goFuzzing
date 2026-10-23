package goroutine

import (
	"math/rand"
	"reflect"
	"testing"
)

func TestSiblingIndexMatchesDynamicEnumeration(t *testing.T) {
	for seed := int64(0); seed < 60; seed++ {
		random := rand.New(rand.NewSource(seed))
		children := make([]uint64, random.Intn(80))
		for i := range children {
			children[i] = uint64(random.Intn(7))
		}
		tracker := NewGoroutineTracker()
		tracker.childMap[0] = children
		var want []*GoroutinePairInfo
		seen := make(map[string]bool)
		for i, first := range children {
			for _, second := range children[i+1:] {
				key := pairKeyAdj(first, second)
				if !seen[key] {
					seen[key] = true
					want = append(want, &GoroutinePairInfo{Gid1: first, Gid2: second, Confidence: .5, SourceType: "inferred_sibling"})
				}
			}
		}
		if got := tracker.InferAllSiblingPairs(); !reflect.DeepEqual(got, want) {
			t.Fatalf("seed %d: candidate order, orientation or repeated-child output changed", seed)
		}
		if !reflect.DeepEqual(tracker.childMap[0], children) {
			t.Fatal("inference changed dynamic edge records")
		}
	}
}

func TestChildIndexKeepsLifecycleAndEdgeCounts(t *testing.T) {
	tracker := NewGoroutineTracker()
	for i := 0; i < 20; i++ {
		tracker.EnterGoroutineWithParent(2, 1)
	}
	tracker.InferAllSiblingPairs()
	if len(tracker.gortMap[2]) != 20 || len(tracker.childMap[1]) != 20 {
		t.Fatal("deduplication discarded dynamic instances")
	}
	edges := tracker.snapshotEdges()
	if len(edges) != 1 || edges[0].Count != 20 {
		t.Fatalf("dynamic edge count changed: %v", edges)
	}
}
