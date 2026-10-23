package fuzzer

import (
	"context"
	"fmt"
	"math/rand"
	"reflect"
	"sort"
	"sync/atomic"
	"testing"

	"toolkit/pkg/feedback"
)

func TestTopPairsMatchesFullRanking(t *testing.T) {
	for seed := int64(0); seed < 8; seed++ {
		random := rand.New(rand.NewSource(seed))
		pairs := make(map[string]float64)
		for i := 0; i < 513; i++ {
			pairs[fmt.Sprint(i)] = float64(random.Intn(5))*10 - float64(random.Intn(5))*2 - float64(random.Intn(20))*.25
		}
		want := make([]string, 0, len(pairs))
		for key := range pairs {
			want = append(want, key)
		}
		sort.Slice(want, func(i, j int) bool {
			if pairs[want[i]] == pairs[want[j]] {
				return want[i] < want[j]
			}
			return pairs[want[i]] > pairs[want[j]]
		})
		for _, count := range []int{1, 2, 17, 64, 513, 600} {
			ctx, cancel := context.WithCancel(context.Background())
			work := sessionWork{ctx: ctx}
			got, ok := topPairs(&work, pairs, count, func(key string) float64 { return pairs[key] })
			cancel()
			if !ok {
				t.Fatal("active selection canceled")
			}
			if count > len(want) {
				count = len(want)
			}
			keys := make([]string, len(got))
			for i := range got {
				keys[i] = got[i].key
			}
			if !reflect.DeepEqual(keys, want[:count]) {
				t.Fatalf("seed %d count %d: ranking changed", seed, count)
			}
		}
	}
}

func TestTopPairsHonorsSessionCancellation(t *testing.T) {
	pairs := make(map[string]int)
	for i := 0; i < 100; i++ {
		pairs[fmt.Sprint(i)] = i
	}
	ctx, cancel := context.WithCancel(context.Background())
	work := sessionWork{ctx: ctx}
	calls := 0
	_, ok := topPairs(&work, pairs, 8, func(key string) float64 {
		calls++
		if calls == 12 {
			cancel()
		}
		return float64(pairs[key])
	})
	if ok || calls > 12 {
		t.Fatalf("selection continued after cancellation: %d", calls)
	}
}

func TestPairBatchIndexPreservesLocationsAndFreshMaps(t *testing.T) {
	for _, mode := range []GranularityMode{ModeFunction, ModeGoroutine} {
		t.Run(string(mode), func(t *testing.T) {
			phase := uint32(1)
			if mode == ModeFunction {
				p := NewCorpusFunc(&phase)
				for i := 1; i <= 2; i++ {
					pair := &feedback.SuspiciousPairInfo{FuncID1: 2, FuncID2: 1, CallLoc1: feedback.CallLocationInfo{File: "a.go", Line: i}, Confidence: .2}
					key := pair.PairKey()
					p.SusConPairs[key] = pair
					p.TryPairs[key] = pair
					p.pairTimeouts[key] = 3
				}
				got := p.ApplySignals([]*feedback.CoverageSignal{{PreID: 1, NextID: 2, Kind: feedback.SignalPairCovered, Success: true}})
				if len(got) != 2 || len(p.CoveredConPairs) != 2 || len(p.SusConPairs) != 0 || len(p.TryPairs) != 0 || len(p.pairTimeouts) != 0 {
					t.Fatal("location variants did not migrate together")
				}
				// Replace entries without changing map length between batches.
				for key := range p.CoveredConPairs {
					p.CoveredConPairs[key] = &feedback.SuspiciousPairInfo{FuncID1: 3, FuncID2: 4}
				}
				p.AddPair([]*feedback.SuspiciousPairInfo{{FuncID1: 1, FuncID2: 2, Confidence: .7}})
				if len(p.SusConPairs) != 1 {
					t.Fatal("stale index hid a new pending pair")
				}
			} else {
				p := NewCorpusGort(&phase)
				for i := 1; i <= 2; i++ {
					pair := &feedback.GortPairInfo{Gid1: 2, Gid2: 1, CallLoc1: feedback.CallLocationInfo{File: "a.go", Line: i}, Confidence: .2}
					key := feedback.GortPairKey(pair)
					p.SusConPairs[key] = pair
					p.TryPairs[key] = pair
					p.pairTimeouts[key] = 3
				}
				got := p.ApplySignals([]*feedback.CoverageSignal{{PreID: 1, NextID: 2, Kind: feedback.SignalPairCovered, Success: true}})
				if len(got) != 2 || len(p.CoveredConPairs) != 2 || len(p.SusConPairs) != 0 || len(p.TryPairs) != 0 || len(p.pairTimeouts) != 0 {
					t.Fatal("location variants did not migrate together")
				}
				for key := range p.CoveredConPairs {
					p.CoveredConPairs[key] = &feedback.GortPairInfo{Gid1: 3, Gid2: 4}
				}
				p.AddPair([]*feedback.GortPairInfo{{Gid1: 1, Gid2: 2, Confidence: .7}})
				if len(p.SusConPairs) != 1 {
					t.Fatal("stale index hid a new pending pair")
				}
			}
		})
	}
}

func cartesianOpReference(first, second []*feedback.OpInfo, seen map[string]struct{}, pairs map[string]*feedback.OpPair) {
	for _, a := range first {
		for _, b := range second {
			for _, direction := range [][2]*feedback.OpInfo{{a, b}, {b, a}} {
				if direction[1].IsSelect {
					continue
				}
				pair := feedback.MatchOpPair(direction[0], direction[1])
				if pair == nil {
					continue
				}
				key := opPairKey(pair)
				if _, exists := seen[key]; !exists {
					seen[key] = struct{}{}
					pairs[key] = pair
				}
			}
		}
	}
}

func TestOpBucketsMatchAllCartesianCandidates(t *testing.T) {
	for seed := int64(0); seed < 25; seed++ {
		random := rand.New(rand.NewSource(seed))
		makeOps := func() []*feedback.OpInfo {
			ops := make([]*feedback.OpInfo, 45)
			for i := range ops {
				ops[i] = &feedback.OpInfo{OpId: uint64(random.Intn(12)), ObjAddr: uint64(random.Intn(5)), ObjKind: []feedback.OpKind{feedback.OpKindChannel, feedback.OpKindWaitGroup, "unknown"}[random.Intn(3)], OpType: []feedback.OpType{feedback.OpTypeSend, feedback.OpTypeClose, feedback.OpTypeDone, feedback.OpTypeAdd, "unknown"}[random.Intn(5)], IsSelect: random.Intn(4) == 0}
			}
			return ops
		}
		first, second := makeOps(), makeOps()
		want := make(map[string]*feedback.OpPair)
		seen := make(map[string]struct{})
		cartesianOpReference(first, second, seen, want)
		co := NewCorpusOp(new(uint32))
		co.setContext(context.Background())
		gotSeen := make(map[string]struct{})
		co.generateFromOps(first, second, gotSeen)
		if !reflect.DeepEqual(co.SusConPairs, want) || !reflect.DeepEqual(seen, gotSeen) {
			t.Fatalf("seed %d: candidate or first-occurrence choice changed", seed)
		}
		// A later generation batch must retain the existing per-batch policy,
		// including when callers already have terminal records for those keys.
		co.CoveredConPairs = co.SusConPairs
		co.SusConPairs = make(map[string]*feedback.OpPair)
		co.generateFromOps(first, second, make(map[string]struct{}))
		if !reflect.DeepEqual(co.SusConPairs, want) {
			t.Fatal("generation changed the pre-existing terminal-state policy")
		}
	}
}

func TestOpBucketConstructionCanCancel(t *testing.T) {
	co := NewCorpusOp(new(uint32))
	ctx := newOpCancelOnCheck(8)
	co.setContext(ctx)
	ops := make([]*feedback.OpInfo, 100)
	for i := range ops {
		ops[i] = &feedback.OpInfo{OpId: uint64(i)}
	}
	co.generateFromOps(ops, ops, make(map[string]struct{}))
	if ctx.Err() != context.Canceled || len(co.SusConPairs) != 0 {
		t.Fatal("bucket construction ignored cancellation")
	}
}

func pairState[P indexedPair](pairs map[string]P) map[string]string {
	result := make(map[string]string, len(pairs))
	for key, pair := range pairs {
		result[key] = fmt.Sprintf("%g/%t", pair.GetConfidence(), pair.GetObserved())
	}
	return result
}

func TestIncrementalTopologyMatchesFullExpansion(t *testing.T) {
	for _, mode := range []GranularityMode{ModeFunction, ModeGoroutine} {
		t.Run(string(mode), func(t *testing.T) {
			phase := uint32(0)
			if mode == ModeFunction {
				got, want := NewCorpusFunc(&phase), NewCorpusFunc(&phase)
				for _, p := range []*CorpusFunc{got, want} {
					p.AddPair([]*feedback.SuspiciousPairInfo{{FuncID1: 1, FuncID2: 10, Confidence: 1, IsObserved: true}})
					p.AddFuncEdges([]*feedback.FuncEdge{{Caller: 1, Callee: 2, Count: 1}, {Caller: 10, Callee: 11, Count: 1}})
				}
				atomic.StoreUint32(&phase, 1)
				for _, edge := range []*feedback.FuncEdge{{Caller: 20, Callee: 21, Count: 1}, {Caller: 2, Callee: 3, Count: 1}, {Caller: 10, Callee: 12, Count: 1}, {Caller: 3, Callee: 1, Count: 2}, {Caller: 10, Callee: 12, Count: 2}} {
					want.topologyExpanded = false // reference: original full expansion on every new edge
					if got.AddFuncEdges([]*feedback.FuncEdge{edge}) != want.AddFuncEdges([]*feedback.FuncEdge{edge}) {
						t.Fatal("new-edge count changed")
					}
					if !reflect.DeepEqual(pairState(got.SusConPairs), pairState(want.SusConPairs)) {
						t.Fatal("incremental function expansion lost or changed a candidate")
					}
				}
			} else {
				got, want := NewCorpusGort(&phase), NewCorpusGort(&phase)
				for _, p := range []*CorpusGort{got, want} {
					p.AddPair([]*feedback.GortPairInfo{{Gid1: 1, Gid2: 10, Confidence: 1, IsObserved: true}})
					p.AddGortEdges([]*feedback.GortEdge{{ParentGid: 0, ChildGid: 1, Count: 1}, {ParentGid: 1, ChildGid: 2, Count: 1}, {ParentGid: 10, ChildGid: 11, Count: 1}})
				}
				atomic.StoreUint32(&phase, 1)
				for _, edges := range [][]*feedback.GortEdge{{{ParentGid: 20, ChildGid: 21, Count: 1}}, {{ParentGid: 0, ChildGid: 3, Count: 1}, {ParentGid: 0, ChildGid: 4, Count: 1}}, {{ParentGid: 2, ChildGid: 3, Count: 1}}, {{ParentGid: 10, ChildGid: 12, Count: 1}}, {{ParentGid: 10, ChildGid: 12, Count: 2}}} {
					want.topologyExpanded = false
					if got.AddGortEdges(edges) != want.AddGortEdges(edges) {
						t.Fatal("new-edge count changed")
					}
					if !reflect.DeepEqual(pairState(got.SusConPairs), pairState(want.SusConPairs)) {
						t.Fatal("incremental goroutine expansion lost or changed a candidate")
					}
				}
			}
		})
	}
}
