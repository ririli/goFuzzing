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

	summary := coverage.summarize(pairCoverageSession{Mode: ModeGoroutine})
	if summary.PreExecOverlaps != 1 {
		t.Fatalf("pre-execution overlaps = %d", summary.PreExecOverlaps)
	}
	checkPairCounts(t, summary, "all", "all", pairCoverageCounts{Generated: 3, Dispatched: 2, Hit: 1, Unknown: 1})
	checkPairCounts(t, summary, "g-parent", "all", pairCoverageCounts{Generated: 2, Dispatched: 1, Hit: 1})
	checkPairCounts(t, summary, "g-parent", "rendezvous", pairCoverageCounts{Generated: 1, Dispatched: 1, Hit: 1})
	checkPairCounts(t, summary, "g-sibling-all", "structure", pairCoverageCounts{Generated: 1, Dispatched: 1, Hit: 1})
	checkPairCounts(t, summary, "g-child", "all", pairCoverageCounts{Generated: 1, Dispatched: 1, Unknown: 1})
}

func TestPairCoverageDeduplicatesStaticAndInstanceTargets(t *testing.T) {
	coverage := newPairCoverage()
	entry := newEntryCorpus(t.Context(), true)
	entry.coverage = coverage
	root := aftergo.RootPath("Test")
	a := root.Child(10, 1)
	y := root.Child(20, 1)
	z := root.Child(20, 2)
	ids := unorderedPairIDs(10, 20)
	coverage.generateSite(ids, pairOrigin{inference.GChild, anchorPreExec})
	entry.addGroup(ids, 0.5)
	tree := newInstanceTree(t.Context(), []aftergo.EntryEdge{
		{Parent: 1, Child: 2, Site: 10, Seq: 1, Path: a},
		{Parent: 1, Child: 3, Site: 20, Seq: 1, Path: y},
		{Parent: 1, Child: 4, Site: 20, Seq: 2, Path: z},
	}, nil)
	entry.addTrace(tree)
	target := aftergo.NewEntryTarget(a, z)
	entry.addTarget(target, 0.5, inference.GSibling)
	otherTarget := aftergo.NewEntryTarget(a, y)
	entry.addTarget(otherTarget, 0.5, inference.GSibling)
	entry.addTarget(aftergo.NewEntryTarget(a, root.Child(20, 3)), 0.5, inference.GSibling)
	pair := &feedback.GortPairInfo{Gid1: 20, Gid2: 10}
	staticRun := RunContext{In: Input{pairInput: &PairInput{Pairs: []feedback.ConcurrencyPair{pair}}}, Out: Output{started: true}}
	coverage.recordRun(&staticRun, nil)
	otherRun := RunContext{
		In:           Input{pairInput: &PairInput{Batch: aftergo.Batch{Entries: []aftergo.EntryTarget{otherTarget}}}},
		Out:          Output{started: true},
		entryResults: []aftergo.EntryEvent{{Target: otherTarget, Status: aftergo.Unmatched}},
	}
	coverage.recordRun(&otherRun, nil)
	run := RunContext{
		In:           Input{pairInput: &PairInput{Batch: aftergo.Batch{Entries: []aftergo.EntryTarget{target}}}},
		Out:          Output{started: true},
		entryResults: []aftergo.EntryEvent{{Target: target, Status: aftergo.Covered, LeftInstance: 2, RightInstance: 4}},
	}
	coverage.recordRun(&run, nil)
	coverage.recordRun(&run, nil)
	entry.addTarget(target, 0.5, inference.GParent)
	summary := coverage.summarize(pairCoverageSession{Mode: ModeGoroutine})
	// (10,20) counts once across scheduling paths. (20,20) is a structural
	// candidate from the two 20 instances and has never been dispatched.
	checkPairCounts(t, summary, "all", "all", pairCoverageCounts{Generated: 2, Dispatched: 1, Hit: 1})
	checkPairCounts(t, summary, "g-child", "all", pairCoverageCounts{Generated: 1, Dispatched: 1, Hit: 1})
	checkPairCounts(t, summary, "g-sibling", "rendezvous", pairCoverageCounts{Generated: 1, Dispatched: 1, Hit: 1})
	checkPairCounts(t, summary, "g-parent", "all", pairCoverageCounts{})
}

func TestPairCoverageExcludesPreExecObservedTargetEvenIfDispatched(t *testing.T) {
	coverage := newPairCoverage()
	entry := newEntryCorpus(t.Context(), true)
	entry.coverage = coverage
	root := aftergo.RootPath("Test")
	target := aftergo.NewEntryTarget(root.Child(10, 1), root.Child(20, 2))
	entry.addTarget(target, 0.5, inference.GSibling)
	observed := &feedback.GortPairInfo{Gid1: 20, Gid2: 10, IsObserved: true}
	coverage.collect(t.Context(), []feedback.ConcurrencyPair{observed}, ModeGoroutine, "", true)
	run := RunContext{
		In:           Input{pairInput: &PairInput{Batch: aftergo.Batch{Entries: []aftergo.EntryTarget{target}}}},
		Out:          Output{started: true},
		entryResults: []aftergo.EntryEvent{{Target: target, Status: aftergo.Covered, LeftInstance: 2, RightInstance: 3}},
	}
	coverage.recordRun(&run, nil)
	summary := coverage.summarize(pairCoverageSession{Mode: ModeGoroutine})
	if summary.PreExecOverlaps != 1 || summary.UnattributedDispatched != 0 {
		t.Fatalf("unexpected observation and dispatch counts: %+v", summary)
	}
	checkPairCounts(t, summary, "all", "all", pairCoverageCounts{})
	checkPairCounts(t, summary, "g-sibling", "all", pairCoverageCounts{})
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
	summary := coverage.summarize(pairCoverageSession{Mode: ModeFunction})
	checkPairCounts(t, summary, "f-caller", "preexec_overlap", pairCoverageCounts{Generated: 1})
	checkPairCounts(t, summary, "f-callee", "preexec_overlap", pairCoverageCounts{Generated: 1})
	checkPairCounts(t, summary, "all", "all", pairCoverageCounts{Generated: 2})
}

func TestPairCoverageDoesNotExpandInstanceWitnessesIntoGeneratedSitePairs(t *testing.T) {
	root := aftergo.RootPath("Test")
	coverage := newPairCoverage()
	entry := newEntryCorpus(t.Context(), true)
	entry.coverage = coverage
	ids := unorderedPairIDs(10, 10)
	group := entry.group(ids, 0.5)
	a := root.Child(10, 1)
	entry.addWitness(group, map[uint64][]aftergo.Path{10: {a, a.Child(10, 1)}})
	checkPairCounts(t, coverage.summarize(pairCoverageSession{Mode: ModeGoroutine}), "all", "all", pairCoverageCounts{})
	const instances = 40_000
	paths := make([]aftergo.Path, instances)
	for i := range paths {
		paths[i] = root.Child(10, i+1)
	}
	entry.addWitness(group, map[uint64][]aftergo.Path{10: paths})
	checkPairCounts(t, coverage.summarize(pairCoverageSession{Mode: ModeGoroutine}), "all", "all", pairCoverageCounts{Generated: 1})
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
