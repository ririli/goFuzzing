package fuzzer

import (
	"os"
	"testing"

	"toolkit/internal/aftergo"
	"toolkit/internal/inference"
	"toolkit/pkg/feedback"
)

func TestGortPairDispatchRanksAllKindsByWeight(t *testing.T) {
	phase := uint32(1)
	corpus := NewCorpusGort(&phase)
	corpus.entry = newEntryCorpus(t.Context(), true)
	corpus.spawn = newSpawnCorpus(t.Context())
	root := aftergo.RootPath("Test")
	left, right := root.Child(1, 1), root.Child(2, 2)
	entry := aftergo.NewEntryTarget(left, right)
	spawn := aftergo.Target{OwnerPath: root, AfterSite: 2, AfterSeq: 2, EntryPath: left}
	otherSpawn := aftergo.Target{OwnerPath: root, AfterSite: 3, AfterSeq: 3, EntryPath: left}
	site := &feedback.GortPairInfo{Gid1: 3, Gid2: 4, Confidence: 0.61}
	corpus.AddPair([]*feedback.GortPairInfo{site})
	corpus.entry.addTarget(entry, 0.6, inference.GParent)
	corpus.spawn.add(spawn, 0.8, inference.GParent)
	corpus.spawn.add(otherSpawn, 0.75, inference.GParent)

	input := corpus.GetInput()
	if input == nil || len(input.Spawns) != 1 || input.Spawns[0] != spawn {
		t.Fatalf("highest confidence AfterGo not selected: %+v", input)
	}
	corpus.spawn.apply(spawn, aftergo.Timeout)
	input = corpus.GetInput()
	if input == nil || len(input.Spawns) != 1 || input.Spawns[0] != otherSpawn {
		t.Fatalf("second AfterGo not selected: %+v", input)
	}
	corpus.spawn.apply(otherSpawn, aftergo.Covered)

	input = corpus.GetInput()
	if input == nil || len(input.Pairs) != 1 || input.Pairs[0] != site {
		t.Fatalf("site should outrank the AfterGo retry: %+v", input)
	}
	input = corpus.GetInput()
	if input == nil || len(input.Entries) != 1 || input.Entries[0] != entry {
		t.Fatalf("entry should outrank the previously dispatched pairs: %+v", input)
	}

	corpus.entry.apply(entry, aftergo.Timeout, true)
	corpus.applySignals(nil, nil, false, true)
	corpus.applySignals(nil, nil, false, true)
	corpus.applySignals(nil, nil, true, true)
	input = corpus.GetInput()
	if corpus.selectNum != 4 || input == nil || len(input.Pairs) != 1 || len(input.Entries) != 1 || len(input.Spawns) != 1 {
		t.Fatalf("shared capacity %d, input %+v", corpus.selectNum, input)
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
		Pairs: []feedback.ConcurrencyPair{site},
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
	coverage.generateAfter(first, inference.GParent)
	coverage.generateAfter(second, inference.GParent)
	// A path-selected AfterGo and a site-selected entry use different hooks.
	coverage.generateSite(unorderedPairIDs(30, 40), pairOrigin{rule: inference.GParent})
	signals, _ := feedback.ParseSignals(run.Out.O)
	coverage.recordRun(&run, signals)
	checkPairCounts(t, coverage.summarize(pairCoverageSession{Mode: ModeGoroutine}),
		"all", "all", pairCoverageCounts{Generated: 5, Dispatched: 4, Hit: 4})
}
