package fuzzer

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"toolkit/internal/aftergo"
	"toolkit/internal/oporder"
	"toolkit/pkg/feedback"
	"toolkit/pkg/operation"
)

func opResultRun(input *feedback.InputOpPair, events ...oporder.Result) RunContext {
	var output strings.Builder
	for _, event := range events {
		aftergo.Write(&output, oporder.ResultLine, event)
	}
	return RunContext{In: Input{tryOpPair: input}, Out: Output{O: output.String()}, outcome: executionCompleted}
}

func addOpFixture(co *CorpusOp, pre, next uint64) {
	pair := &feedback.OpPair{
		Op1: &feedback.OpInfo{OpId: pre}, Op2: &feedback.OpInfo{OpId: next},
		Danger: feedback.DangerCloseBeforeClose,
	}
	co.SusConPairs[opPairKey(pair)] = pair
}

func TestOpReservationsIsolateWorkerFeedback(t *testing.T) {
	phase := uint32(1)
	corpus := NewCorpusOp(&phase)
	corpus.generated = true
	corpus.selectNum = 1
	addOpFixture(corpus, 11, 12)
	addOpFixture(corpus, 21, 22)

	requests := make(chan *feedback.InputOpPair, 2)
	go func() { requests <- corpus.Get() }()
	go func() { requests <- corpus.Get() }()
	first, second := <-requests, <-requests
	if first == nil || second == nil || first.Targets[0].Pair == second.Targets[0].Pair || corpus.Get() != nil {
		t.Fatal("workers must acquire unique targets while both are in flight")
	}
	target := second.Targets[0]
	report := opResultRun(second, oporder.Result{Target: target, Status: oporder.Timeout, WaitMicros: target.Wait().Microseconds()})
	corpus.applyRun(&report, 1, t.Name())
	next := corpus.Get()
	if next == nil || next.Targets[0].Pair != target.Pair || next.Targets[0].WaitMS != 200 {
		t.Fatalf("retry after out-of-order result = %+v", next)
	}
	corpus.applyRun(&report, 1, t.Name())
	if corpus.Get() != nil {
		t.Fatal("a duplicate result released the reservation for the new batch")
	}
	// The old signal names lack the dispatched wait. A child timeout without
	// a matching OP result must release the target at the same level.
	interrupted := opResultRun(next, oporder.Result{Target: target, Status: oporder.Timeout, WaitMicros: 100000})
	interrupted.Out.O += "{TIMEOUT_OP} {21, 22}\n"
	interrupted.outcome = executionTimedOut
	corpus.applyRun(&interrupted, 1, t.Name())
	retry := corpus.Get()
	if retry == nil || retry.Targets[0] != next.Targets[0] {
		t.Fatalf("unknown feedback changed the wait: %+v", retry)
	}
}

func TestGlobalOpUnmatchedExhaustion(t *testing.T) {
	phase := uint32(1)
	co := NewCorpusOp(&phase)
	co.enableGlobalRetries()
	co.generated = true
	addOpFixture(co, 11, 12)
	site := oporder.Pair{Pre: 11, Next: 12}
	for round := 1; round <= 7; round++ {
		in := co.Get()
		if in == nil {
			t.Fatalf("stopped before round %d", round)
		}
		run := opResultRun(in)
		if round == 3 || round == 5 {
			run = opResultRun(in, oporder.Result{Target: in.Targets[0], Status: oporder.Timeout})
			if round == 5 {
				run.outcome = executionTimedOut
			}
		}
		co.applyRun(&run, 1, t.Name())
	}
	if co.Get() != nil || co.terminal[site] != aftergo.Unmatched || len(co.InfeasiblePairs) != 0 {
		t.Fatalf("unexpected terminal state: %v", co.terminal)
	}
}

func TestOpBatchRejectsSharedSuccessorsAndCycles(t *testing.T) {
	phase := uint32(1)
	corpus := NewCorpusOp(&phase)
	corpus.generated = true
	for _, pair := range [][2]uint64{{1, 2}, {2, 3}, {3, 1}, {4, 2}, {5, 6}} {
		addOpFixture(corpus, pair[0], pair[1])
	}
	first, second := corpus.Get(), corpus.Get()
	if first == nil || second == nil || len(first.Targets) != 3 || len(second.Targets) != 2 {
		t.Fatalf("unexpected batches: %+v / %+v", first, second)
	}
	for _, pair := range first.Targets {
		if pair.Pre == 3 || pair.Pre == 4 {
			t.Fatalf("conflicting dependency made it into the first batch: %+v", pair)
		}
	}
}

func TestOpCompletionFixture(t *testing.T) {
	if os.Getenv("GOPIE_OP_COMPLETION_FIXTURE") == "" {
		return
	}
	operation.ParseInput()
	done := make(chan struct{})
	wg := new(sync.WaitGroup)
	go func() {
		time.Sleep(275 * time.Millisecond)
		operation.InstWgAF(11, wg, "done")
		close(done)
	}()
	operation.InstWgBF(12)
	<-done
	operation.InstWgBF(12) // a later arrival at the same site emits no second result
}

func TestOpAdaptiveWaitInSyntheticProcess(t *testing.T) {
	t.Setenv("GOPIE_OP_COMPLETION_FIXTURE", "1")
	t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const childTest = "TestOpCompletionFixture"
	phase := uint32(1)
	corpus := NewCorpusOp(&phase)
	corpus.generated = true
	addOpFixture(corpus, 11, 12)
	for _, wait := range []int{100, 200, 400} {
		assignment := corpus.Get()
		if assignment == nil || assignment.Targets[0].WaitMS != wait {
			t.Fatalf("unexpected assignment for %d ms: %+v", wait, assignment)
		}
		input := Input{cmd: binary, args: testArgs(childTest), timeout: 5, tryOpPair: assignment}
		run := RunContext{In: input, Out: new(Executor).RunContext(t.Context(), input)}
		if run.Out.Err != nil {
			t.Fatalf("child: %v\n%s\n%s", run.Out.Err, run.Out.O, run.Out.Trace)
		}
		run.outcome = run.executionOutcome(childTest)
		if count := strings.Count(run.Out.O, oporder.ResultLine); count != 1 {
			t.Fatalf("child produced %d OP results, want 1:\n%s", count, run.Out.O)
		}
		want := 0
		if wait == 400 {
			want = 1
		}
		if got := corpus.applyRun(&run, 1, t.Name()); got != want {
			t.Fatalf("coverage at %d ms = %d, want %d:\n%s", wait, got, want, run.Out.O)
		}
	}
	if corpus.Get() != nil {
		t.Fatal("covered pair should have no further assignments")
	}
}
