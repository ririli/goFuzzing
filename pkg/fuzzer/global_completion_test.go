package fuzzer

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"toolkit/internal/aftergo"
)

func TestGlobalCompletionResumesFrozenUniverse(t *testing.T) {
	_, tree := globalExample(t)
	search := newGlobalSearch(t.Context())
	search.observe(tree, nil, true)

	// Materialize one main batch. Only a successfully launched process
	// contributes to the first-dispatch count.
	batch, _ := search.dispatch(1, t.Name())
	first := batch.assignments[0].target.pair
	completion := freezeGlobalCompletion(search, map[instancePair]bool{first: true}, "max_execution", 250)
	firstSupplement, _ := completion.dispatch(t.Context())
	if len(firstSupplement) != globalMaxBatch {
		t.Fatalf("supplemental batch size = %d, want %d", len(firstSupplement), globalMaxBatch)
	}
	completion.record(RunContext{Out: Output{started: true}, completionPairs: firstSupplement})

	// An execution rejected before start must remain eligible on resume.
	unstarted, _ := completion.dispatch(t.Context())
	completion.record(RunContext{completionPairs: unstarted})
	checkpoint := filepath.Join(t.TempDir(), "checkpoint.gob")
	if err := completion.save(checkpoint); err != nil {
		t.Fatal(err)
	}
	got, err := loadGlobalCompletion(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[instancePair]bool{first: true}
	for _, pair := range firstSupplement {
		seen[pair] = true
	}
	for !got.exhausted() {
		pairs, _ := got.dispatch(t.Context())
		if len(pairs) == 0 && !got.exhausted() {
			t.Fatal("eligible pairs remain, but no batch can be formed")
		}
		var graph instanceBatchGraph
		for _, pair := range pairs {
			if seen[pair] || !graph.add(pair) {
				t.Fatalf("duplicate or conflicting pair: %+v", pair)
			}
			seen[pair] = true
		}
		if len(pairs) > 0 {
			got.record(RunContext{Out: Output{started: true}, completionPairs: pairs})
		}
	}
	if got.mainSent != 1 || got.started != 154 || len(seen) != 155 {
		t.Fatalf("main=%d, extra=%d, total=%d, want 1, 154, 155", got.mainSent, got.started, len(seen))
	}
	if err := got.save(checkpoint); err != nil {
		t.Fatal(err)
	}
	done, err := loadGlobalCompletion(checkpoint)
	if err != nil || !done.exhausted() || done.started != got.started {
		t.Fatalf("completed checkpoint did not round trip: %+v %v", done, err)
	}
}

func TestGlobalCompletionMainBudgetAndResume(t *testing.T) {
	t.Setenv("GOPIE_CANDIDATE_TWO_CHILD", "1")
	t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	checkpoint := filepath.Join(t.TempDir(), "checkpoint.gob")
	newConfig := func() *Config {
		cfg := DefaultConfig()
		cfg.Bin, cfg.Fn = exe, "TestCandidateTwoChildProcess"
		cfg.MaxWorker, cfg.MaxPreExecRound = 1, 1
		cfg.MaxExecution, cfg.MaxFuzzTime = 2, 10
		cfg.CoverageCheckpoint = checkpoint
		return cfg
	}
	monitor := &Monitor{}
	monitor.Start(newConfig(), nil)
	if err := monitor.CoverageError(); err != nil {
		t.Fatal(err)
	}
	state, err := loadGlobalCompletion(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	if !state.exhausted() || state.mainReason != "max_execution" || state.mainRuns != 2 ||
		state.mainSent != 1 || state.started == 0 || state.runs == 0 || state.runs >= state.started {
		t.Fatalf("unexpected completion: %+v", state)
	}
	resume := newConfig()
	resume.ResumeCoverage = true
	// A complete checkpoint skips execution even when the executable is
	// unavailable. The CLI also checks binary identity when deriving the path.
	resume.Bin = "no-such-test-executable.exe"
	monitor = &Monitor{}
	monitor.Start(resume, nil)
	if err := monitor.CoverageError(); err != nil {
		t.Fatal(err)
	}
}

func TestGlobalCompletionUnmatchedFixture(t *testing.T) {
	if os.Getenv("GOPIE_COMPLETION_UNMATCHED_FIXTURE") == "" {
		return
	}
	var batch aftergo.Batch
	if input := os.Getenv(aftergo.BatchEnv); input != "" {
		if err := json.Unmarshal([]byte(input), &batch); err != nil {
			t.Fatal(err)
		}
	}
	entries := 3
	if len(batch.Entries)+len(batch.Spawns) > 1 {
		entries++
	}
	root := aftergo.RootPath(t.Name())
	trace := aftergo.Trace{Path: root, Instance: 1}
	for i := 1; i <= entries; i++ {
		site := uint64(i)
		aftergo.Write(os.Stderr, aftergo.EntryEdgeLine, aftergo.EntryEdge{
			Parent: 1, Child: i + 1, Site: site, Seq: i, Path: root.Child(site, i),
		})
		trace.Sites = append(trace.Sites, site)
	}
	aftergo.Write(os.Stderr, aftergo.TraceLine, trace)
	fmt.Fprintln(os.Stderr, aftergo.TraceReadyLine)
}

func TestGlobalCompletionMaxQuitFreezesMainWitnesses(t *testing.T) {
	t.Setenv("GOPIE_COMPLETION_UNMATCHED_FIXTURE", "1")
	t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.Bin, cfg.Fn = exe, "TestGlobalCompletionUnmatchedFixture"
	cfg.MaxWorker, cfg.MaxPreExecRound = 1, 1
	cfg.MaxExecution, cfg.MaxQuit, cfg.MaxFuzzTime = 250, 1, 8
	cfg.CoverageCheckpoint = filepath.Join(t.TempDir(), "checkpoint.gob")
	monitor := &Monitor{}
	monitor.Start(cfg, nil)
	if err := monitor.CoverageError(); err != nil {
		t.Fatal(err)
	}
	got, err := loadGlobalCompletion(cfg.CoverageCheckpoint)
	if err != nil {
		t.Fatal(err)
	}
	if !got.exhausted() || got.mainReason != "max_quit" || got.mainRuns != 2 || got.mainSent != 1 ||
		got.started != 5 || got.unmatched != 5 || len(got.witnesses) != 2 {
		t.Fatalf("unexpected frozen-universe completion: %+v", got)
	}
}

func TestGlobalCompletionDeadlineCheckpointKeepsUnstartedPairs(t *testing.T) {
	_, tree := globalExample(t)
	search := newGlobalSearch(t.Context())
	search.observe(tree, nil, true)
	state := freezeGlobalCompletion(search, nil, "max_quit", 133)
	inFlight, _ := state.dispatch(t.Context())
	queued, _ := state.dispatch(t.Context())

	// Model cancellation after the first process starts but before the
	// second worker starts. Only the first batch counts toward coverage.
	state.record(RunContext{Out: Output{started: true}, completionPairs: inFlight})
	state.queue = append(state.queue, queued...)
	checkpoint := filepath.Join(t.TempDir(), "checkpoint.gob")
	if err := state.save(checkpoint); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.Bin, cfg.Fn = "no-such-test-executable.exe", "Test"
	cfg.MaxWorker, cfg.MaxFuzzTime = 2, 2
	cfg.CoverageCheckpoint, cfg.ResumeCoverage = checkpoint, true
	monitor := &Monitor{}
	monitor.Start(cfg, nil)
	if err := monitor.CoverageError(); err == nil {
		t.Fatal("launch failure should keep coverage incomplete")
	}
	restored, err := loadGlobalCompletion(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	if restored.started != len(inFlight) || restored.exhausted() {
		t.Fatalf("recorded coverage changed after launch failure: %+v", restored)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if pairs, input := restored.dispatch(ctx); pairs != nil || input != nil {
		t.Fatalf("canceled coverage produced a batch: %v", input)
	}
}

func TestGlobalCompletionWallTimeThenResume(t *testing.T) {
	cfg := sessionHelperConfig(t, "wait")
	cfg.MaxWorker = 1
	cfg.ResumeCoverage = true
	cfg.CoverageCheckpoint = filepath.Join(t.TempDir(), "checkpoint.gob")
	_, tree := globalExample(t)
	search := newGlobalSearch(t.Context())
	search.observe(tree, nil, true)
	checkpoint := freezeGlobalCompletion(search, nil, "max_quit", 133)
	if err := checkpoint.save(cfg.CoverageCheckpoint); err != nil {
		t.Fatal(err)
	}
	monitor := &Monitor{}
	monitor.Start(cfg, nil)
	if monitor.CoverageError() == nil {
		t.Fatal("wall-clock limit should leave a checkpoint with undispatched pairs")
	}
	partial, err := loadGlobalCompletion(cfg.CoverageCheckpoint)
	if err != nil {
		t.Fatal(err)
	}
	if partial.exhausted() || partial.started != globalMaxBatch || partial.interrupted != globalMaxBatch || partial.mainRuns != 133 {
		t.Fatalf("unexpected checkpoint after deadline: %+v", partial)
	}

	// The same synthetic executable now returns immediately. The former
	// started batch must be skipped even though it had no explicit feedback.
	t.Setenv("GOPIE_SESSION_TEST_HELPER", "")
	cfg.MaxFuzzTime = 8
	monitor = &Monitor{}
	monitor.Start(cfg, nil)
	if err := monitor.CoverageError(); err != nil {
		t.Fatal(err)
	}
	done, err := loadGlobalCompletion(cfg.CoverageCheckpoint)
	if err != nil || !done.exhausted() || done.started != 155 || done.mainRuns != 133 {
		t.Fatalf("unexpected resumed checkpoint: %+v, %v", done, err)
	}
}
