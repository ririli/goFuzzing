package fuzzer

import (
	"fmt"
	"testing"

	"toolkit/internal/aftergo"
	"toolkit/internal/inference"
	"toolkit/pkg/feedback"
)

func TestPairCoverageMatchesDispatchAndPreservesAllOrigins(t *testing.T) {
	coverage := newPairCoverage()
	pair := func(a, b uint64, observed bool) feedback.ConcurrencyPair {
		return &feedback.GortPairInfo{Gid1: a, Gid2: b, IsObserved: observed, SourceType: "observed"}
	}
	observed, matched, noSignal, notStarted := pair(10, 20, true), pair(30, 40, false), pair(50, 60, false), pair(70, 80, false)
	trace := fmt.Sprintf("%s40,30,%d\n%s50,60,%d\n%s70,80,%d\n",
		inference.GortRulesLine, inference.GParent|inference.GSiblingAll,
		inference.GortRulesLine, inference.GChild,
		inference.GortRulesLine, inference.GParent)
	coverage.collect(t.Context(), []feedback.ConcurrencyPair{observed, matched, noSignal, notStarted}, ModeGoroutine, trace, true)
	coverage.generateSite(unorderedPairIDs(30, 40), pairOrigin{inference.GParent, anchorRendezvous})
	coverage.generateSite(unorderedPairIDs(20, 10), pairOrigin{inference.GParent, anchorRendezvous})
	run := RunContext{In: Input{pairInput: &PairInput{Pairs: []feedback.ConcurrencyPair{matched, noSignal}}}, Out: Output{started: true}}
	signals, _ := feedback.ParseSignals("{COVERED} {40, 30}\n{COVERED} {10, 20}\n{COVERED_OP} {50, 60}\n")
	coverage.recordRun(&run, signals)
	coverage.recordRun(&run, signals)
	startError := RunContext{In: Input{pairInput: &PairInput{Pairs: []feedback.ConcurrencyPair{notStarted}}}}
	coverage.recordRun(&startError, nil)
	coverage.generateSite(unorderedPairIDs(30, 40), pairOrigin{inference.GChild, anchorRendezvous})

	summary := coverage.summarize(pairCoverageSession{Mode: ModeGoroutine}, nil)
	if summary.PreExecOverlaps != 1 {
		t.Fatalf("pre-execution overlaps = %d", summary.PreExecOverlaps)
	}
	checkPairCounts(t, summary, "all", "all", pairCoverageCounts{Generated: 3, Dispatched: 2, Hit: 1, Unknown: 1})
	checkPairCounts(t, summary, "g-parent", "all", pairCoverageCounts{Generated: 2, Dispatched: 1, Hit: 1})
	checkPairCounts(t, summary, "g-parent", "rendezvous", pairCoverageCounts{Generated: 1, Dispatched: 1, Hit: 1})
	checkPairCounts(t, summary, "g-sibling-all", "structure", pairCoverageCounts{Generated: 1, Dispatched: 1, Hit: 1})
	checkPairCounts(t, summary, "g-child", "all", pairCoverageCounts{Generated: 1, Dispatched: 1, Unknown: 1})
}

func TestPairCoverageCountsUnscheduledInstanceSelectorsAndPruning(t *testing.T) {
	coverage := newPairCoverage()
	entry := newEntryCorpus(t.Context(), true)
	entry.coverage = coverage
	root := aftergo.RootPath("Test")
	a := root.Child(10, 1)
	y := a.Child(20, 1)
	z := root.Child(20, 2)
	ids := unorderedPairIDs(10, 20)
	coverage.generateSite(ids, pairOrigin{inference.GChild, anchorPreExec})
	entry.addGroup(ids, 0.5)
	tree := newInstanceTree(t.Context(), []aftergo.EntryEdge{
		{Parent: 1, Child: 2, Site: 10, Seq: 1, Path: a},
		{Parent: 2, Child: 3, Site: 20, Seq: 1, Path: y},
		{Parent: 1, Child: 4, Site: 20, Seq: 2, Path: z},
	}, nil)
	entry.addTrace(tree)
	target := aftergo.NewEntryTarget(a, z)
	entry.addTarget(target, 0.5, inference.GSibling)
	noWitness := aftergo.NewEntryTarget(a, root.Child(20, 3))
	entry.addTarget(noWitness, 0.5, inference.GSibling)
	run := RunContext{
		In: Input{entryInput: &target}, Out: Output{started: true},
		entryResult: aftergo.EntryEvent{Target: target, Status: aftergo.Covered, LeftInstance: 2, RightInstance: 4},
	}
	coverage.recordRun(&run, nil)
	entry.addTarget(target, 0.5, inference.GParent)
	summary := coverage.summarize(pairCoverageSession{Mode: ModeGoroutine}, entry)
	checkPairCounts(t, summary, "all", "all", pairCoverageCounts{Generated: 2, Dispatched: 1, Hit: 1})
	checkPairCounts(t, summary, "g-child", "all", pairCoverageCounts{Generated: 1, Dispatched: 1, Hit: 1})
	checkPairCounts(t, summary, "g-sibling", "rendezvous", pairCoverageCounts{Generated: 2, Dispatched: 1, Hit: 1})
	checkPairCounts(t, summary, "g-parent", "all", pairCoverageCounts{})
}

func TestPairCoverageTracksFunctionCallerAndCallee(t *testing.T) {
	coverage := newPairCoverage()
	observed := &feedback.SuspiciousPairInfo{FuncID1: 4, FuncID2: 9, IsObserved: true, SourceType: "observed"}
	caller := &feedback.SuspiciousPairInfo{FuncID1: 3, FuncID2: 9, SourceType: "inferred_adjacent"}
	coverage.collect(t.Context(), []feedback.ConcurrencyPair{observed, caller}, ModeFunction, "", true)
	phase := uint32(1)
	corpus := NewCorpusFunc(&phase)
	corpus.coverage = coverage
	corpus.AddFuncEdges([]*feedback.FuncEdge{{Caller: 4, Callee: 5, Count: 1}})
	corpus.AddPair([]*feedback.SuspiciousPairInfo{observed})
	summary := coverage.summarize(pairCoverageSession{Mode: ModeFunction}, nil)
	checkPairCounts(t, summary, "f-caller", "preexec_overlap", pairCoverageCounts{Generated: 1})
	checkPairCounts(t, summary, "f-callee", "preexec_overlap", pairCoverageCounts{Generated: 1})
	checkPairCounts(t, summary, "all", "all", pairCoverageCounts{Generated: 2})
}

func TestPairCoverageCountsUnionOfWitnesses(t *testing.T) {
	root := aftergo.RootPath("Test")
	a, b, c := root.Child(10, 1), root.Child(10, 2), root.Child(10, 3)
	y, z, w := a.Child(20, 1), root.Child(20, 4), c.Child(20, 1)
	group := &entryGroup{
		ids: unorderedPairIDs(10, 20),
		witnesses: []entryWitness{
			{left: []aftergo.Path{a, b}, right: []aftergo.Path{y, z}},
			{left: []aftergo.Path{b, c}, right: []aftergo.Path{z, w}},
		},
	}
	left, right, count := witnessedSelectors(group, true)
	if count != 5 || firstCommonWitness(left[b], right[z]) != 0 || firstCommonWitness(left[a], right[w]) != -1 {
		t.Fatalf("witness union: count=%d left=%v right=%v", count, left, right)
	}
	group.ids = unorderedPairIDs(10, 10)
	group.witnesses = []entryWitness{
		{left: []aftergo.Path{a, b, a.Child(10, 1)}},
		{left: []aftergo.Path{a, b, c}},
	}
	if _, _, count := witnessedSelectors(group, true); count != 4 {
		t.Fatalf("unordered same-site union with pruning = %d, want 4", count)
	}

	const instances = 40_000
	paths := make([]aftergo.Path, instances)
	for i := range paths {
		paths[i] = root.Child(10, i+1)
	}
	group.witnesses = []entryWitness{{left: paths}}
	if _, _, count := witnessedSelectors(group, true); count != instances*(instances-1)/2 {
		t.Fatalf("large lazy group size = %d", count)
	}
}

func checkPairCounts(t *testing.T, summary pairCoverageSummary, rule, anchor string, want pairCoverageCounts) {
	t.Helper()
	for _, row := range summary.Rows {
		if row.Rule != rule || row.Anchor != anchor {
			continue
		}
		if row.pairCoverageCounts != want || row.NotDispatched != want.Generated-want.Dispatched {
			t.Fatalf("%s/%s got %+v, want %+v", rule, anchor, row, want)
		}
		checkRate := func(got *float64, denominator uint64) {
			if denominator == 0 && got != nil || denominator > 0 && (got == nil || *got != float64(want.Hit)/float64(denominator)) {
				t.Fatalf("%s/%s has wrong rate with denominator %d", rule, anchor, denominator)
			}
		}
		checkRate(row.HitGenerated, want.Generated)
		checkRate(row.HitDispatched, want.Dispatched)
		return
	}
	t.Fatalf("summary missing %s/%s", rule, anchor)
}
