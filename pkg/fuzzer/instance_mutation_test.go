package fuzzer

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"toolkit/internal/aftergo"
	"toolkit/internal/inference"
	"toolkit/pkg/goroutine"
)

func TestInstanceMutationFromEntryThroughAfterGo(t *testing.T) {
	root := aftergo.RootPath("Test")
	var edges []aftergo.EntryEdge
	var traces []aftergo.Trace
	instances := map[aftergo.Path]int{root: 1}
	children := func(parent aftergo.Path, sites ...uint64) []aftergo.Path {
		traces = append(traces, aftergo.Trace{Owner: parent.Site(), Instance: instances[parent], Path: parent, Sites: sites})
		paths := make([]aftergo.Path, len(sites))
		for index, site := range sites {
			path := parent.Child(site, index+1)
			id := len(edges) + 2
			instances[path] = id
			edges = append(edges, aftergo.EntryEdge{Parent: instances[parent], Child: id, Site: site, Seq: index + 1, Path: path})
			paths[index] = path
		}
		return paths
	}
	top := children(root, 10, 20, 30)
	a, b, c := top[0], top[1], top[2]
	left := children(a, 40, 50)
	d, e := left[0], left[1]
	grandchildren := children(d, 60, 70)
	f, g := grandchildren[0], grandchildren[1]
	right := children(b, 80, 90)
	h, i := right[0], right[1]
	deep := children(h, 100, 110)
	k, n := deep[0], deep[1]
	children(n, 120)

	tree := newInstanceTree(t.Context(), edges, traces)
	entry := newEntryCorpus(t.Context(), true)
	spawn := newSpawnCorpus(t.Context())
	entry.addTrace(tree)
	entry.addGroup(unorderedPairIDs(d.Site(), h.Site()), 1)
	if spawn.count() != 0 {
		t.Fatal("observation seeded AfterGo")
	}
	anchor := aftergo.NewEntryTarget(d, h)
	if got := entry.get(); got == nil || *got != anchor || !entry.apply(anchor, aftergo.Covered, true) {
		t.Fatalf("initial entry target = %v, want %v", got, anchor)
	}
	coveredEntry := func(target aftergo.EntryTarget) aftergo.EntryEvent {
		return aftergo.EntryEvent{Target: target, Status: aftergo.Covered, LeftInstance: instances[target.Left], RightInstance: instances[target.Right]}
	}
	tree.mutateEntry(coveredEntry(anchor), 0, entry, spawn)
	wantEntries := map[aftergo.EntryTarget]bool{}
	for _, path := range []aftergo.Path{a, f, g, e} {
		wantEntries[aftergo.NewEntryTarget(path, h)] = true
	}
	for _, path := range []aftergo.Path{b, k, n, i} {
		wantEntries[aftergo.NewEntryTarget(d, path)] = true
	}
	for got := entry.get(); got != nil; got = entry.get() {
		if !wantEntries[*got] {
			t.Fatalf("unexpected entry target %v", got)
		}
		delete(wantEntries, *got)
	}
	if len(wantEntries) != 0 || spawn.count() != 0 {
		t.Fatalf("missing entry targets %v or unexpected AfterGo targets", wantEntries)
	}

	aAndH := aftergo.NewEntryTarget(a, h)
	if !entry.apply(aAndH, aftergo.Covered, true) {
		t.Fatal("failed to cover A–H")
	}
	wrong := coveredEntry(aAndH)
	wrong.RightInstance += 1000
	tree.mutateEntry(wrong, 0, entry, spawn)
	tree.mutateEntry(coveredEntry(aAndH), inference.Disabled(inference.GParent|inference.GSibling), entry, spawn)
	if spawn.count() != 0 {
		t.Fatal("invalid evidence or a disabled parent move produced an AfterGo target")
	}
	// Isolate the parent route to Test–H. The sibling route through B–H
	// can also discover afterI–H independently of AfterGo feedback.
	tree.mutateEntry(coveredEntry(aAndH), inference.Disabled(inference.GSibling), entry, spawn)
	after := func(x, y aftergo.Path) aftergo.Target {
		return aftergo.Target{Owner: x.Parent().Site(), OwnerPath: x.Parent(), AfterSite: x.Site(), AfterSeq: x.Seq(), EntryPath: y}
	}
	afterCH := after(c, h)
	wantAfter := map[aftergo.Target]bool{after(b, h): true, afterCH: true}
	checkAfter := func() {
		t.Helper()
		for got := spawn.get(); got != nil; got = spawn.get() {
			if !wantAfter[*got] {
				t.Fatalf("unexpected AfterGo target %v", got)
			}
			delete(wantAfter, *got)
		}
		if len(wantAfter) > 0 {
			t.Fatalf("missing AfterGo targets %v", wantAfter)
		}
	}
	checkAfter()

	feedback := aftergo.Event{Target: afterCH, Status: aftergo.Timeout, Instance: instances[root]}
	tree.mutateAfter(feedback, 0, spawn)
	checkAfter()
	if !spawn.apply(afterCH, aftergo.Covered) {
		t.Fatal("failed to cover afterC–H")
	}
	feedback.Status = aftergo.Covered
	feedback.EntryInstance = instances[h]
	tree.mutateAfter(feedback, 0, spawn)
	wantAfter = map[aftergo.Target]bool{
		after(i, h): true, after(c, b): true, after(c, k): true, after(c, n): true, after(c, i): true,
	}
	checkAfter()
}

func TestInstanceMutationAfterGoUsesCreationOccurrences(t *testing.T) {
	root := aftergo.RootPath("Test")
	x1, x2 := root.Child(10, 1), root.Child(10, 2)
	y := x1.Child(20, 1)
	edges := []aftergo.EntryEdge{
		{Parent: 1, Child: 2, Site: 10, Seq: 1, Path: x1},
		{Parent: 1, Child: 3, Site: 10, Seq: 2, Path: x2},
		{Parent: 2, Child: 4, Site: 20, Seq: 1, Path: y},
	}
	spawn := newSpawnCorpus(t.Context())
	wrongRun := newInstanceTree(t.Context(), edges, []aftergo.Trace{{Instance: 9, Path: root, Sites: []uint64{10, 10}}})
	wrongRun.inferAfter(root, y, spawn, 0.5, 0)
	if spawn.count() != 0 {
		t.Fatal("combined incompatible entry and launch traces")
	}
	tree := newInstanceTree(t.Context(), edges, []aftergo.Trace{{Instance: 1, Path: root, Sites: []uint64{10, 10}}})
	tree.inferAfter(root, x1, spawn, 0.5, 0)
	tree.inferAfter(root, x2, spawn, 0.5, 0)
	tree.inferAfter(root, y, spawn, 0.5, 0)
	expected := map[aftergo.Target]bool{
		{OwnerPath: root, AfterSite: 10, AfterSeq: 2, EntryPath: x1}: true,
		{OwnerPath: root, AfterSite: 10, AfterSeq: 1, EntryPath: y}:  true,
		{OwnerPath: root, AfterSite: 10, AfterSeq: 2, EntryPath: y}:  true,
	}
	for got := spawn.get(); got != nil; got = spawn.get() {
		if !got.Valid() || !expected[*got] {
			t.Fatalf("unexpected target %v", got)
		}
		delete(expected, *got)
	}
	if len(expected) != 0 {
		t.Fatalf("missing targets %v", expected)
	}
}

func TestCandidateTwoChildProcess(t *testing.T) {
	if os.Getenv("GOPIE_CANDIDATE_TWO_CHILD") == "" {
		return
	}
	goroutine.ParseInput()
	goroutine.BindSpawnRoot(t.Name())
	var running sync.WaitGroup
	start := func(site uint64, body func()) {
		launch := goroutine.PrepareSpawn(site)
		running.Add(1)
		go func() {
			defer running.Done()
			goroutine.ChildSpawnEntry(launch)
			if os.Getenv("Input") != "" {
				goroutine.Enter(site, 0)
				defer goroutine.Exit(site)
			}
			if body != nil {
				body()
			}
		}()
		goroutine.AfterGo(launch)
	}
	start(10, nil)
	start(20, func() { start(40, nil) })
	start(30, nil)
	running.Wait()
	if os.Getenv(aftergo.BatchEnv) == "" {
		fmt.Fprintln(os.Stderr, "[COVERED] 10,40|:10,:40|1.00|observed;")
	}
	goroutine.PrintGoroutinePairs()
}

func TestCandidateTwoMonitorProcess(t *testing.T) {
	if os.Getenv("GOPIE_CANDIDATE_TWO_DRIVER") == "" {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.Bin, cfg.Fn = exe, "TestCandidateTwoChildProcess"
	cfg.MaxWorker, cfg.MaxPreExecRound = 3, 2
	cfg.MaxExecution, cfg.MaxFuzzTime = 20, 12
	if failed, _ := new(Monitor).Start(cfg, nil); failed {
		t.Fatal("unexpected finding")
	}
}

func TestCandidateTwoMonitorDispatch(t *testing.T) {
	t.Setenv("GOPIE_CANDIDATE_TWO_DRIVER", "1")
	t.Setenv("GOPIE_CANDIDATE_TWO_CHILD", "1")
	t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, exe, "-test.run", "^TestCandidateTwoMonitorProcess$").CombinedOutput()
	if err != nil {
		t.Fatalf("monitor fixture: %v\n%s", err, output)
	}
	root := aftergo.RootPath("TestCandidateTwoChildProcess")
	entry := root.Child(20, 2).Child(40, 1)
	anchor := aftergo.NewEntryTarget(root.Child(10, 1), entry)
	derived := aftergo.Target{OwnerPath: root, EntryPath: entry, AfterSite: 30, AfterSeq: 3}
	var entryCovered, afterCovered bool
	var report pairCoverageSummary
	for line := range strings.SplitSeq(string(output), "\n") {
		if payload, ok := strings.CutPrefix(line, "[PAIR_COVERAGE] "); ok {
			if err := json.Unmarshal([]byte(payload), &report); err != nil {
				t.Fatalf("decode pair summary: %v", err)
			}
		}
		if !strings.Contains(line, "status=covered") {
			continue
		}
		if strings.HasPrefix(line, "[ENTRY_RESULT]") && strings.Contains(line, anchor.String()) {
			entryCovered = true
		}
		if strings.HasPrefix(line, "[AFTERGO_RESULT]") && strings.Contains(line, derived.String()) {
			afterCovered = true
		}
	}
	if !afterCovered || !entryCovered || !strings.Contains(string(output), "[GLOBAL_PRESTAGE] witnesses=1 overlap_evidence=1") ||
		!strings.Contains(string(output), "batch_id=1 capacity=1 actual=1 input={\"entries\":["+anchor.String()+"]") {
		t.Fatalf("expected the overlapping entry to dispatch first, and both target kinds to cover:\n%s", output)
	}
	for _, row := range report.Rows {
		if row.Rule == "all" && row.Anchor == "all" && row.Hit > 0 && report.PreExecOverlaps == 1 {
			return
		}
	}
	t.Fatalf("ordinary entry coverage missing from session report:\n%s", output)
}
