package fuzzer

import (
	"context"
	"os"
	"testing"
	"time"

	"toolkit/internal/inference"
	"toolkit/pkg/feedback"
	"toolkit/pkg/function"
	"toolkit/pkg/goroutine"
)

func TestCorpusDisabledInference(t *testing.T) {
	const gRules = inference.GParent | inference.GChild | inference.GSibling
	const fRules = inference.FCaller | inference.FCallee
	for _, tc := range []struct {
		mode       GranularityMode
		rules      inference.Rule
		edges      []feedback.ConcurrencyEdge
		candidates map[inference.Rule]uint64
		anchor     feedback.ConcurrencyPair
	}{
		{ModeGoroutine, gRules, []feedback.ConcurrencyEdge{
			&feedback.GortEdge{ParentGid: 1, ChildGid: 10, Count: 1},
			&feedback.GortEdge{ParentGid: 1, ChildGid: 11, Count: 1},
			&feedback.GortEdge{ParentGid: 10, ChildGid: 12, Count: 1},
		}, map[inference.Rule]uint64{inference.GParent: 1, inference.GSibling: 11, inference.GChild: 12},
			&feedback.GortPairInfo{Gid1: 10, Gid2: 20, IsObserved: true, SourceType: "observed", Confidence: 1}},
		{ModeFunction, fRules, []feedback.ConcurrencyEdge{
			&feedback.FuncEdge{Caller: 1, Callee: 10, Count: 1},
			&feedback.FuncEdge{Caller: 10, Callee: 12, Count: 1},
		}, map[inference.Rule]uint64{inference.FCaller: 1, inference.FCallee: 12},
			&feedback.SuspiciousPairInfo{FuncID1: 10, FuncID2: 20, IsObserved: true, SourceType: "observed", Confidence: 1}},
	} {
		masks := []inference.Rule{0, tc.rules}
		for rule := range tc.candidates {
			masks = append(masks, rule)
		}
		for _, mask := range masks {
			disabled := inference.Disabled(mask)
			t.Run(string(tc.mode)+"/"+disabled.String(), func(t *testing.T) {
				var phase uint32 = 1
				corpus := GetAdapter(tc.mode).newCorpusContext(context.Background(), &phase, disabled)
				corpus.AddConcurrencyEdges(tc.edges)
				corpus.AddConcurrencyPairs([]feedback.ConcurrencyPair{tc.anchor})
				var pairs []feedback.ConcurrencyPair
				switch c := corpus.(type) {
				case *CorpusGort:
					for _, pair := range c.SusConPairs {
						pairs = append(pairs, pair)
					}
				case *CorpusFunc:
					for _, pair := range c.SusConPairs {
						pairs = append(pairs, pair)
					}
				}
				for rule, id := range tc.candidates {
					assertInferencePair(t, pairs, id, 20, !disabled.Has(rule), false)
				}
			})
		}
	}
}

func TestCorpusCandidateFromAnotherEnabledRule(t *testing.T) {
	for _, disabled := range []inference.Disabled{inference.Disabled(inference.GSibling), inference.Disabled(inference.GChild)} {
		t.Run(disabled.String(), func(t *testing.T) {
			var phase uint32 = 1
			corpus := NewCorpusGort(&phase)
			corpus.disabledInference = disabled
			corpus.AddGortEdges([]*feedback.GortEdge{
				{ParentGid: 1, ChildGid: 10, Count: 1},
				{ParentGid: 1, ChildGid: 12, Count: 1},
				{ParentGid: 10, ChildGid: 12, Count: 1},
			})
			corpus.AddPair([]*feedback.GortPairInfo{{Gid1: 10, Gid2: 20, IsObserved: true, SourceType: "observed", Confidence: 1}})
			if disabled.Has(inference.GSibling) {
				assertGortCandidate(t, corpus, 12, 20, 0.3, "fuzz_inferred_adjacent")
			} else {
				assertGortCandidate(t, corpus, 12, 20, 0.5, "fuzz_inferred_sibling")
			}
		})
	}
}

func TestInferenceFeedbackHelper(t *testing.T) {
	switch os.Getenv("GOPIE_INFERENCE_TEST_MODE") {
	case string(ModeGoroutine):
		goroutine.Enter(10, 1)
		goroutine.Enter(11, 1)
		goroutine.Enter(12, 10)
		goroutine.Enter(20, 9)
		time.Sleep(time.Millisecond)
		goroutine.Exit(20)
		goroutine.Exit(10)
		goroutine.PrintGoroutinePairs()
	case string(ModeFunction):
		defer function.Trace(1)()
		exit := function.Trace(10)
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer function.Trace(20)()
			time.Sleep(time.Millisecond)
		}()
		<-done
		exit()
		function.PrintFunctionPairs()
	}
}

func TestExecutorInferenceFeedback(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	all := inference.GParent | inference.GChild | inference.GSibling | inference.GSiblingAll | inference.FCaller | inference.FCallee
	// The executor must override an inherited value, even when the session enables every rule.
	t.Setenv(inference.EnvDisabled, inference.Disabled(all).String())
	t.Setenv("RECORD_STACK", "")

	for _, tc := range []struct {
		mode       GranularityMode
		masks      []inference.Rule
		candidates map[inference.Rule][2]uint64
	}{
		{ModeGoroutine, []inference.Rule{0, inference.GParent, inference.GChild, inference.GSibling, inference.GSiblingAll, inference.GChild | inference.GSiblingAll, all},
			map[inference.Rule][2]uint64{
				inference.GParent: {1, 20}, inference.GChild: {12, 20}, inference.GSibling: {11, 20}, inference.GSiblingAll: {10, 11},
			}},
		{ModeFunction, []inference.Rule{0, inference.FCaller, all}, map[inference.Rule][2]uint64{inference.FCaller: {1, 20}}},
	} {
		for _, mask := range tc.masks {
			disabled := inference.Disabled(mask)
			t.Run(string(tc.mode)+"/"+disabled.String(), func(t *testing.T) {
				t.Setenv("GOPIE_INFERENCE_TEST_MODE", string(tc.mode))
				out := (&Executor{}).Run(Input{
					cmd: executable, args: []string{"-test.run", "^TestInferenceFeedbackHelper$"},
					timeout: 10, disabledRules: disabled,
				})
				if out.Err != nil {
					t.Fatalf("child: %v\n%s\n%s", out.Err, out.O, out.Trace)
				}
				adapter := GetAdapter(tc.mode)
				edges, err := adapter.ParseEdges(out.Trace)
				if err != nil || len(edges) == 0 {
					t.Fatalf("expected topology feedback, got %v, %v\n%s", edges, err, out.Trace)
				}
				pairs, _, err := adapter.ParsePairs(out.Trace)
				if err != nil {
					t.Fatal(err)
				}
				assertInferencePair(t, pairs, 10, 20, true, true)
				for rule, ids := range tc.candidates {
					assertInferencePair(t, pairs, ids[0], ids[1], !disabled.Has(rule), false)
				}
				if mask == all && len(pairs) != 1 {
					t.Errorf("expected only the observed pair; feedback:\n%s", out.Trace)
				}
			})
		}
	}
}

func assertInferencePair(t *testing.T, pairs []feedback.ConcurrencyPair, a, b uint64, want, observed bool) {
	t.Helper()
	for _, pair := range pairs {
		if pair.GetObserved() == observed &&
			(pair.ID1() == a && pair.ID2() == b || pair.ID1() == b && pair.ID2() == a) {
			if !want {
				t.Errorf("unexpected pair (%d,%d), observed=%t", a, b, observed)
			}
			return
		}
	}
	if want {
		t.Errorf("missing pair (%d,%d), observed=%t; got %v", a, b, observed, pairs)
	}
}
