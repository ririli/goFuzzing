package fuzzer

import (
	"os"
	"testing"
	"time"

	"toolkit/internal/aftergo"
	"toolkit/pkg/feedback"
)

func globalEntry(a, b aftergo.Path) instancePair {
	target := aftergo.NewEntryTarget(a, b)
	return instancePair{instancePoint{path: target.Left}, instancePoint{path: target.Right}}
}

func globalAfter(owner, launch, entry aftergo.Path) instancePair {
	return instancePair{instancePoint{path: owner, site: launch.Site(), seq: launch.Seq()}, instancePoint{path: entry}}
}

func globalExample(t *testing.T) (map[string]aftergo.Path, instanceTree) {
	t.Helper()
	root := aftergo.RootPath("Test")
	paths := map[string]aftergo.Path{"Test": root}
	ids := map[string]int{"Test": 1}
	var edges []aftergo.EntryEdge
	var traces []aftergo.Trace
	for _, group := range []struct {
		owner    string
		children []string
	}{
		{"Test", []string{"A", "B", "C"}},
		{"A", []string{"D", "E"}},
		{"D", []string{"F", "G"}},
		{"B", []string{"H", "I"}},
		{"H", []string{"K", "N"}},
		{"N", []string{"W"}},
	} {
		parent := paths[group.owner]
		trace := aftergo.Trace{Owner: parent.Site(), Path: parent, Instance: ids[group.owner]}
		for i, label := range group.children {
			site, sequence := uint64(len(edges)+1), i+1
			id := len(edges) + 2
			child := parent.Child(site, sequence)
			paths[label], ids[label] = child, id
			edges = append(edges, aftergo.EntryEdge{Parent: trace.Instance, Child: id, Site: site, Seq: sequence, Path: child})
			trace.Sites = append(trace.Sites, site)
		}
		traces = append(traces, trace)
	}
	return paths, newInstanceTree(t.Context(), edges, traces)
}

func TestGlobalNeighborKeepsOneEndpoint(t *testing.T) {
	paths, tree := globalExample(t)
	s := newGlobalSearch(t.Context())
	s.observe(tree, nil, true)
	old := globalEntry(paths["D"], paths["H"])
	source := &globalCandidate{pair: old, waiter: firstSide, stableDirection: true}
	if old.first.path != paths["D"] {
		source.waiter = secondSide
	}
	s.retired = []*globalCandidate{source}
	for _, left := range []string{"D", "A", "F", "G", "E"} {
		for _, right := range []string{"H", "B", "K", "N", "I", "W"} {
			want := 1.0
			switch left + right {
			case "DK", "DN":
				want = 0.75
			case "DI", "AH", "EH":
				want = 0.90
			}
			if got := s.neighborWeight(globalEntry(paths[left], paths[right])); got != want {
				t.Errorf("(%s,%s): got %v, want %v", left, right, got, want)
			}
		}
	}

	source.pair = globalAfter(paths["B"], paths["H"], paths["W"])
	source.waiter = secondSide
	if got := s.neighborWeight(globalAfter(paths["B"], paths["I"], paths["N"])); got != 1 {
		t.Errorf("both AfterGo and entry changed: got %v, want 1", got)
	}
}

func TestGlobalCandidatesFromOneWitness(t *testing.T) {
	paths, tree := globalExample(t)
	search := newGlobalSearch(t.Context())
	if !search.observe(tree, nil, true) || search.observe(tree, nil, true) {
		t.Fatal("identical structure should be recorded once")
	}
	search.refill(structuralEntries)
	search.refill(structuralAfterGo)
	if search.untried[structuralEntries] != 51 || search.untried[structuralAfterGo] != 104 {
		t.Fatalf("got %d entry and %d AfterGo candidates", search.untried[structuralEntries], search.untried[structuralAfterGo])
	}
	for name, want := range map[string]bool{"Test": false, "B": false, "H": false, "I": false, "N": true, "W": true, "C": true} {
		if got := search.known[globalAfter(paths["B"], paths["H"], paths[name])]; got != want {
			t.Errorf("after[B,H]–%s present = %t, want %t", name, got, want)
		}
	}
	if search.known[globalEntry(paths["B"], paths["W"])] {
		t.Fatal("ancestor entrance added")
	}
}

func TestGlobalCandidatesNeverCombineSeparateWitnesses(t *testing.T) {
	search := newGlobalSearch(t.Context())
	root := aftergo.RootPath(t.Name())
	a, b, c := root.Child(10, 1), root.Child(20, 2), root.Child(10, 3)
	for _, entries := range [][]aftergo.Path{{a}, {b, c}} {
		var edges []aftergo.EntryEdge
		for i, path := range entries {
			edges = append(edges, aftergo.EntryEdge{Parent: 1, Child: i + 2, Site: path.Site(), Seq: path.Seq(), Path: path})
		}
		search.observe(newInstanceTree(t.Context(), edges, nil), nil, true)
	}
	search.refill(structuralEntries)
	if len(search.known) != 1 || !search.known[globalEntry(b, c)] {
		t.Fatalf("unexpected candidates: %v", search.known)
	}

	sameSite := &feedback.GortPairInfo{Gid1: 10, Gid2: 10, IsObserved: true, SourceType: "observed"}
	tree := newInstanceTree(t.Context(), []aftergo.EntryEdge{
		{Parent: 1, Child: 2, Site: a.Site(), Seq: a.Seq(), Path: a},
		{Parent: 1, Child: 3, Site: c.Site(), Seq: c.Seq(), Path: c},
	}, nil)
	search.observe(tree, []*feedback.GortPairInfo{sameSite}, false)
	if got := search.prior(globalEntry(a, c)); got != 1.0 {
		t.Fatalf("directed run set the prior to %v", got)
	}
	search.observe(tree, []*feedback.GortPairInfo{sameSite}, true)
	_, input := search.dispatch(1, t.Name())
	if len(input.Entries) != 1 || input.Entries[0] != aftergo.NewEntryTarget(a, c) {
		t.Fatalf("same-site distinct instances with overlap did not rank first: %v", input)
	}
}

func TestGlobalBatchRejectsCreationCycles(t *testing.T) {
	paths, _ := globalExample(t)
	aw, bf := globalEntry(paths["A"], paths["W"]), globalEntry(paths["B"], paths["F"])
	var graph instanceBatchGraph
	if !graph.add(aw) || graph.add(bf) {
		t.Fatal("A–W and B–F would wait on each other")
	}

	root := paths["Test"]
	a, b, c := paths["A"], paths["B"], paths["C"]
	aChild, bChild, cChild := a.Child(70, 1), b.Child(71, 1), c.Child(72, 1)
	graph = instanceBatchGraph{}
	if !graph.add(globalEntry(a, bChild)) || !graph.add(globalEntry(b, cChild)) || graph.add(globalEntry(c, aChild)) {
		t.Fatal("missed a cycle through three targets")
	}
	graph = instanceBatchGraph{}
	if !graph.add(globalAfter(root, a, aChild)) || !graph.add(globalAfter(root, b, aChild)) {
		t.Fatal("a one-way dependency with a shared arrival can make progress")
	}
}

func TestGlobalBatchCycleBeyond64(t *testing.T) {
	root := aftergo.RootPath(t.Name())
	a, b, c := root.Child(1, 1), root.Child(2, 2), root.Child(3, 3)
	var graph instanceBatchGraph
	for i := 0; i < 130; i++ {
		p := globalEntry(root.Child(10, 10), root.Child(uint64(100+i), 100+i))
		switch i {
		case 64:
			p = globalEntry(a, b.Child(4, 1))
		case 128:
			p = globalEntry(b, c.Child(5, 1))
		}
		if !graph.add(p) {
			t.Fatalf("unexpected cycle at %d", i)
		}
	}
	if graph.add(globalEntry(c, a.Child(6, 1))) {
		t.Fatal("missed cycle through targets 65 and 129")
	}
}

func TestGlobalFirstTryQuota(t *testing.T) {
	for _, capacity := range []int{1, 2, 4, 8, 16, 32, 64, 128} {
		s := newGlobalSearch(t.Context())
		s.capacity = capacity
		root := aftergo.RootPath(t.Name())
		// The oldest new targets are downweighted neighbors. Other targets
		// have higher scores, so only reserved slots should take them.
		d, h := root.Child(1, 1), root.Child(2, 2)
		old := globalEntry(d, h)
		s.retired = []*globalCandidate{{pair: old, waiter: firstSide, stableDirection: true}}
		for i := 0; i < 2*capacity; i++ {
			path := root.Child(uint64(i+10), i+10)
			if i < capacity {
				path = h.Child(uint64(i+10), i+1)
			}
			c := &globalCandidate{pair: globalEntry(d, path), order: uint64(i)}
			s.pending[c] = true
			s.untried[c.lane]++
		}
		b, _ := s.dispatch(1, t.Name())
		if len(b.assignments) != capacity {
			t.Fatal(capacity, len(b.assignments))
		}
		for i, a := range b.assignments {
			want := i < capacity/4
			if a.firstTry != want || want && a.target.order != uint64(i) || !want && a.target.order < uint64(capacity) {
				t.Fatalf("capacity=%d slot=%d reserved=%t order=%d", capacity, i, a.firstTry, a.target.order)
			}
		}
	}
}

func TestGlobalCapacityBeyond64(t *testing.T) {
	root := aftergo.RootPath(t.Name())
	var edges []aftergo.EntryEdge
	for i := 1; i <= 24; i++ {
		edges = append(edges, aftergo.EntryEdge{Parent: 1, Child: i + 1, Site: uint64(i), Seq: i, Path: root.Child(uint64(i), i)})
	}
	s := newGlobalSearch(t.Context())
	s.capacity = 64
	s.observe(newInstanceTree(t.Context(), edges, nil), nil, true)
	// 276 sibling pairs. After three full misses the remaining batch is short.
	for _, size := range []int{64, 128, 256, 276} {
		b, _ := s.dispatch(1, t.Name())
		if b == nil || len(b.assignments) != size {
			t.Fatalf("expected %d assignments at capacity %d", size, s.capacity)
		}
		s.apply(&RunContext{globalBatch: b, outcome: executionCompleted}, true, 1, t.Name(), b.id)
		if s.capacity != min(size*2, 512) || s.batchStats[size].noSignal != size {
			t.Fatalf("size=%d capacity=%d stats=%+v", size, s.capacity, s.batchStats[size])
		}
	}
	s.logSummary(1, t.Name())
}

func TestGlobalCapacityRequiresFullValidMiss(t *testing.T) {
	for _, test := range []struct {
		name       string
		capacity   int
		trace, hit bool
		want       int
	}{
		{name: "miss", capacity: 1, trace: true, want: 2},
		{name: "hit", capacity: 1, trace: true, hit: true, want: 1},
		{name: "missing trace", capacity: 1, want: 1},
		{name: "short batch", capacity: 2, trace: true, want: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			search := newGlobalSearch(t.Context())
			search.capacity = test.capacity
			search.observe(repeatedSites(t, 1, 1), nil, true)
			batch, _ := search.dispatch(1, t.Name())
			if actual := len(batch.assignments); actual != 1 {
				t.Fatalf("actual batch = %d, want 1", actual)
			}
			run := &RunContext{outcome: executionCompleted, globalBatch: batch}
			if test.hit {
				run.entryResults = []aftergo.EntryEvent{{
					Target: batch.assignments[0].target.pair.entryTarget(), Status: aftergo.Covered,
					LeftInstance: 2, RightInstance: 3,
				}}
			}
			search.apply(run, test.trace, 1, t.Name(), 1)
			if search.capacity != test.want {
				t.Fatalf("capacity = %d, want %d", search.capacity, test.want)
			}
			if test.hit && (search.uniqueCovered != 1 || search.pending[batch.assignments[0].target]) {
				t.Fatal("covered target was not finalized")
			}
		})
	}
}

func TestGlobalFullHitGrowth(t *testing.T) {
	_, tree := globalExample(t)
	s := newGlobalSearch(t.Context())
	s.observe(tree, nil, true)
	for round := 1; round <= 8; round++ {
		b, in := s.dispatch(1, t.Name())
		if b == nil || len(in.Entries) != 1 {
			t.Fatalf("round %d: expected one entry", round)
		}
		run := &RunContext{globalBatch: b, outcome: executionCompleted,
			entryResults: []aftergo.EntryEvent{{Target: in.Entries[0], Status: aftergo.Covered}}}
		// A missing trace breaks the first streak. The next four hits grow B.
		s.apply(run, round != 4, 1, t.Name(), b.id)
		if s.capacity != 1+round/8 || s.fullHits != round%4 {
			t.Fatalf("round %d: capacity=%d streak=%d", round, s.capacity, s.fullHits)
		}
	}
}

func TestGlobalFeedbackFromOldCapacityAcceptedOnce(t *testing.T) {
	paths, tree := globalExample(t)
	search := newGlobalSearch(t.Context())
	search.observe(tree, nil, true)
	first, _ := search.dispatch(1, t.Name())
	second, _ := search.dispatch(1, t.Name())
	if first.assignments[0].target == second.assignments[0].target {
		t.Fatal("same pair was assigned concurrently")
	}
	search.apply(&RunContext{globalBatch: second, outcome: executionCompleted}, true, 1, t.Name(), 1)
	target := first.assignments[0].target
	event := aftergo.EntryEvent{Target: target.pair.entryTarget(), Status: aftergo.Timeout, LeftInstance: 2}
	run := &RunContext{globalBatch: first, outcome: executionCompleted, entryResults: []aftergo.EntryEvent{event}}
	search.apply(run, true, 1, t.Name(), 2)
	search.apply(run, true, 1, t.Name(), 2)
	if search.capacity != 2 || target.timeouts != 1 || second.assignments[0].target.noSignal != 1 {
		t.Fatalf("capacity=%d, old timeout count=%d; expected old result counted exactly once", search.capacity, target.timeouts)
	}
	next, _ := search.dispatch(1, t.Name())
	if next.capacity != 2 || len(next.assignments) != 2 {
		t.Fatalf("next batch: %+v", next)
	}
	search.apply(&RunContext{globalBatch: next, outcome: executionTimedOut}, true, 1, t.Name(), 3)
	if search.capacity != 2 {
		t.Fatal("process timeout grew capacity")
	}
	for _, assignment := range next.assignments {
		if assignment.target.noSignal != 0 || assignment.target.timeouts != 0 || !search.pending[assignment.target] {
			t.Fatal("interruption changed the wait level or left the target in flight")
		}
	}
	if !search.known[globalEntry(paths["A"], paths["W"])] {
		t.Fatal("valid target was lost during several dispatches")
	}
}

func TestGlobalWaitAndRetirementDirection(t *testing.T) {
	for _, flipped := range []bool{false, true} {
		name := "same"
		if flipped {
			name = "flipped"
		}
		t.Run(name, func(t *testing.T) {
			paths, tree := globalExample(t)
			search := newGlobalSearch(t.Context())
			search.observe(tree, nil, true)
			search.products = [globalLaneCount][]instanceProduct{}
			original := globalAfter(paths["B"], paths["H"], paths["W"])
			target := &globalCandidate{pair: original, attempts: 1}
			search.pending[target] = true
			for round, wait := range []int{10, 10, 20, 250, 1000, 2000} {
				batch, input := search.dispatch(1, t.Name())
				if len(input.SpawnWaitMS) != 1 || input.SpawnWaitMS[0] != wait {
					t.Fatalf("round %d: wait %v, want %d", round, input.SpawnWaitMS, wait)
				}
				run := &RunContext{globalBatch: batch, outcome: executionCompleted}
				if round > 0 {
					event := aftergo.Event{Target: original.afterTarget(), Status: aftergo.Timeout, EntryInstance: 4}
					if flipped && wait == 20 {
						event.Instance, event.EntryInstance = 2, 0
					}
					run.spawnResults = append(run.spawnResults, event)
				}
				search.apply(run, false, 1, t.Name(), uint64(round)+1)
				if round == 0 && (target.timeouts != 0 || target.noSignal != 1) || round > 0 && target.noSignal != 0 {
					t.Fatalf("wrong counters after round %d: %+v", round, target)
				}
			}
			if target.timeouts != 5 || search.pending[target] || target.stableDirection == flipped {
				t.Fatalf("target retired incorrectly: %+v", target)
			}
			want := 0.75
			if flipped {
				want = 1
			}
			if got := search.neighborWeight(globalAfter(paths["B"], paths["I"], paths["W"])); got != want {
				t.Fatalf("later missing AfterGo weight = %v, want %v", got, want)
			}
			ownerWaiting := &globalCandidate{pair: original, waiter: firstSide, stableDirection: true}
			search.retired = []*globalCandidate{ownerWaiting}
			for _, relaxed := range []instancePair{
				globalAfter(paths["B"], paths["I"], paths["W"]),
				globalAfter(paths["B"], paths["H"], paths["N"]),
			} {
				if got := search.neighborWeight(relaxed); got != 1 {
					t.Fatalf("relaxing %v should keep weight 1, got %v", relaxed, got)
				}
			}
		})
	}
}

func TestGlobalWaitProtocol(t *testing.T) {
	for i, ms := range []int{10, 20, 250, 1000, 2000} {
		if got := aftergo.TargetWait(globalWaitMS[:], i); got != time.Duration(ms)*time.Millisecond {
			t.Fatalf("level %d: %v", i, got)
		}
	}
	if aftergo.TargetWait([]int{2001}, 0) != 0 {
		t.Fatal("accepted a wait above 2000ms")
	}
}

func TestGlobalLargeBatchTransport(t *testing.T) {
	t.Setenv("GOPIE_CANDIDATE_TWO_CHILD", "1")
	t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	t.Setenv("TEMP", dir)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const child = "TestCandidateTwoChildProcess"
	root := aftergo.RootPath(child)
	b := aftergo.Batch{Global: true}
	for i := 1; i <= 2048; i++ {
		b.Entries = append(b.Entries, aftergo.NewEntryTarget(root.Child(99, 99), root.Child(uint64(i+100), i)))
		b.EntryWaitMS = append(b.EntryWaitMS, 10)
	}
	// Only the last target matches a hook. Its feedback verifies that the
	// instrumented child received the whole batch, including its wait levels.
	last := aftergo.NewEntryTarget(root.Child(10, 1), root.Child(90, 90))
	b.Entries = append(b.Entries, last)
	b.EntryWaitMS = append(b.EntryWaitMS, 20)
	if len(b.String()) <= 128<<10 {
		t.Fatal("expected an oversized batch")
	}
	in := Input{cmd: exe, args: testArgs(child), timeout: 10, spawnTrace: true, pairInput: &PairInput{Batch: b}}
	run := RunContext{In: in, Out: new(Executor).RunContext(t.Context(), in)}
	if run.Out.Err != nil {
		t.Fatal(run.Out.Err)
	}
	run.readInstanceResults(run.executionOutcome(child))
	if got := run.entryResults[len(b.Entries)-1]; got.Status != aftergo.Timeout || got.WaitMicros < 19000 {
		t.Fatalf("missing final target: %+v", got)
	}
	in.cmd = dir + "/missing-executable"
	if out := new(Executor).RunContext(t.Context(), in); out.Err == nil {
		t.Fatal("expected start failure")
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("temporary files after execution: %v, %v", files, err)
	}
}

func TestGlobalMixedWaitsInSyntheticProcess(t *testing.T) {
	t.Setenv("GOPIE_CANDIDATE_TWO_CHILD", "1")
	t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const childTest = "TestCandidateTwoChildProcess"
	root := aftergo.RootPath(childTest)
	a, b := root.Child(10, 1), root.Child(20, 2)
	entry := aftergo.NewEntryTarget(a, root.Child(90, 90))
	crossBranch := globalAfter(b, b.Child(40, 1), a).afterTarget()
	missingOwner := root.Child(99, 99)
	missing := globalAfter(missingOwner, missingOwner.Child(12, 1), a).afterTarget()
	in := Input{cmd: exe, args: testArgs(childTest), timeout: 5, spawnTrace: true, pairInput: &PairInput{
		Batch: aftergo.Batch{
			Global: true, Entries: []aftergo.EntryTarget{entry}, EntryWaitMS: []int{20},
			Spawns: []aftergo.Target{crossBranch, missing}, SpawnWaitMS: []int{2000, 250},
		},
	}}
	run := RunContext{In: in, Out: new(Executor).RunContext(t.Context(), in)}
	if run.Out.Err != nil || !traceReady(run.Out.Trace) {
		t.Fatalf("synthetic child did not complete trace: %v\n%s\n%s", run.Out.Err, run.Out.O, run.Out.Trace)
	}
	run.readInstanceResults(run.executionOutcome(childTest))
	if got := run.entryResults[0]; got.Status != aftergo.Timeout || got.WaitMicros < 19000 || got.LeftInstance == 0 {
		t.Fatalf("unexpected entry feedback: %+v", got)
	}
	if got := run.spawnResults[0]; got.Status != aftergo.Covered {
		t.Fatalf("cross-branch hook should cover: %+v", got)
	}
	if got := run.spawnResults[1]; got.Status != aftergo.Timeout || got.WaitMicros < 249000 || got.EntryInstance == 0 {
		t.Fatalf("unexpected AfterGo feedback: %+v", got)
	}
}
