package fuzzer

import (
	"fmt"
	"testing"

	"toolkit/internal/aftergo"
)

func TestSpawnOutcomeDistinguishesUnmatchedAndInterrupted(t *testing.T) {
	target := aftergo.Target{ChildSite: 11, ChildSeq: 1, AfterSite: 22, AfterSeq: 2}
	run := RunContext{In: Input{pairInput: &PairInput{Batch: aftergo.Batch{Spawns: []aftergo.Target{target}}}}}
	run.readInstanceResults(executionCompleted)
	if got := run.spawnResults[0].Status; got != aftergo.Unmatched {
		t.Fatalf("completed without a gate = %q", got)
	}
	run.spawnResults = nil
	run.readInstanceResults(executionTimedOut)
	if got := run.spawnResults[0].Status; got != aftergo.Interrupted {
		t.Fatalf("process timeout without a gate result = %q", got)
	}
	run.Out.O = fmt.Sprintf("%s{\"target\":%s,\"instance\":1,\"status\":\"timeout\"}\n", aftergo.EventLine, target)
	run.spawnResults = nil
	run.readInstanceResults(executionCompleted)
	if got := run.spawnResults[0]; got.Status != aftergo.Timeout || got.Instance != 1 {
		t.Fatalf("gate timeout = %+v", got)
	}
}
