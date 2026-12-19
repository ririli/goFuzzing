package fuzzer

import (
	"testing"

	"toolkit/internal/oporder"
	"toolkit/pkg/feedback"
)

func TestDelayedPairFeedbackSurvivesRefill(t *testing.T) {
	phase := uint32(1)
	corpus := NewCorpusGort(&phase)
	pairs := []*feedback.GortPairInfo{&feedback.GortPairInfo{Gid1: 1, Gid2: 2, Confidence: 1}, &feedback.GortPairInfo{Gid1: 3, Gid2: 4, Confidence: .1}}
	corpus.AddPair(pairs)
	// A result can arrive after another worker has replaced TryPairs.
	covered := corpus.addPairs([]*feedback.GortPairInfo{{Gid1: 3, Gid2: 4, IsObserved: true, Confidence: 1}})
	if len(covered) != 1 {
		t.Fatalf("delayed feedback discarded: %v", covered)
	}
}

func TestOpSuccessWinsOverTimeoutAndCountsProgress(t *testing.T) {
	phase := uint32(1)
	c := NewCorpusOp(&phase)
	c.generated = true
	pair := &feedback.OpPair{Op1: &feedback.OpInfo{OpId: 1}, Op2: &feedback.OpInfo{OpId: 2}}
	key := opPairKey(pair)
	c.SusConPairs[key] = pair
	c.pairTimeouts[opSitePair(pair)] = opMaxTimeouts - 1
	input := c.Get()
	target := input.Targets[0]
	run := opResultRun(input,
		oporder.Result{Target: target, Status: oporder.Timeout, WaitMicros: target.Wait().Microseconds()},
		oporder.Result{Target: target, Status: oporder.Covered},
	)
	got := c.applyRun(&run, 1, t.Name())
	if got != 1 || len(c.InfeasiblePairs) != 0 || len(c.CoveredConPairs) != 1 {
		t.Fatalf("coverage lost to timeout: progress=%d", got)
	}
}

func TestCandidatesWithoutSignalsDoNotStarveSearch(t *testing.T) {
	phase := uint32(1)
	c := NewCorpusGort(&phase)
	c.AddPair([]*feedback.GortPairInfo{
		{Gid1: 1, Gid2: 2, Confidence: 1},
		{Gid1: 3, Gid2: 4, Confidence: .1},
	})
	for i := 0; i < 50; i++ {
		in := c.GetInput()
		for _, pair := range in.Pairs {
			if pair.Gid1 == 3 {
				return
			}
		}
	}
	t.Fatal("unreached high-confidence candidate monopolized all executions")
}
