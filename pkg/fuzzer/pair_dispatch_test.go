package fuzzer

import (
	"os"
	"testing"

	"toolkit/internal/aftergo"
	"toolkit/internal/inference"
	"toolkit/pkg/feedback"
)

func TestMuDispatchRanksSitesAndEntries(t *testing.T) {
	phase := uint32(1)
	corpus := NewCorpusGort(&phase)
	corpus.entry = newEntryCorpus(t.Context(), true)
	root := aftergo.RootPath("Test")
	left, right := root.Child(1, 1), root.Child(2, 2)
	entry := aftergo.NewEntryTarget(left, right)
	site := &feedback.GortPairInfo{Gid1: 3, Gid2: 4, Confidence: 0.61}
	corpus.AddPair([]*feedback.GortPairInfo{site})
	corpus.entry.addTrace(newInstanceTree(t.Context(), []aftergo.EntryEdge{
		{Parent: 1, Child: 2, Site: 1, Seq: 1, Path: left},
		{Parent: 1, Child: 3, Site: 2, Seq: 2, Path: right},
	}, nil))
	corpus.entry.addGroup(unorderedPairIDs(1, 2), 0.6)
	input := corpus.GetInput()
	if input == nil || len(input.Pairs) != 1 || input.Pairs[0] != site {
		t.Fatalf("site should outrank the entry: %+v", input)
	}
	input = corpus.GetInput()
	if input == nil || len(input.Entries) != 1 || input.Entries[0] != entry {
		t.Fatalf("entry should outrank the previously dispatched pairs: %+v", input)
	}
	corpus.entry.release(entry)
	if got := corpus.entry.tried[entry]; got.inFlight || got.count != 1 {
		t.Fatalf("unexpected attempt: %+v", got)
	}
}

func TestGortPairBatchExecutesAndAccountsForEverySelector(t *testing.T) {
	t.Setenv("GOPIE_CANDIDATE_TWO_CHILD", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const childTest = "TestCandidateTwoChildProcess"
	root := aftergo.RootPath(childTest)
	a, b, c := root.Child(10, 1), root.Child(20, 2), root.Child(30, 3)
	d := b.Child(40, 1)
	entry := aftergo.NewEntryTarget(a, c)
	first := aftergo.Target{OwnerPath: root, AfterSite: 20, AfterSeq: 2, EntryPath: d}
	second := aftergo.Target{OwnerPath: root, AfterSite: 30, AfterSeq: 3, EntryPath: d}
	site := &feedback.GortPairInfo{Gid1: 10, Gid2: 40}
	in := Input{cmd: exe, args: testArgs(childTest), timeout: 5, pairInput: &PairInput{
		Pairs: []*feedback.GortPairInfo{site},
		Batch: aftergo.Batch{Entries: []aftergo.EntryTarget{entry}, Spawns: []aftergo.Target{first, second}},
	}}
	run := RunContext{In: in, Out: new(Executor).RunContext(t.Context(), in)}
	if run.Out.Err != nil {
		t.Fatalf("child process: %v\n%s\n%s", run.Out.Err, run.Out.O, run.Out.Trace)
	}
	run.readInstanceResults(run.executionOutcome(childTest))

	coverage := newPairCoverage()
	coverage.generateSite(unorderedPairIDs(10, 40), pairOrigin{rule: inference.GParent})
	coverage.generateSite(entryPairIDs(entry), pairOrigin{rule: inference.GParent})
	for _, target := range []aftergo.Target{first, second} {
		coverage.generateGlobal(instancePair{instancePoint{path: target.OwnerPath, site: target.AfterSite, seq: target.AfterSeq}, instancePoint{path: target.EntryPath}})
	}
	// A path-selected AfterGo and a site-selected entry use different hooks.
	coverage.generateSite(unorderedPairIDs(30, 40), pairOrigin{rule: inference.GParent})
	signals, _ := feedback.ParseSignals(run.Out.O)
	coverage.recordRun(&run, signals)
	checkPairCounts(t, coverage.summarize(pairCoverageSession{Mode: "goroutine"}),
		"all", "all", pairCoverageCounts{Generated: 5, Dispatched: 4, Hit: 4})
}
