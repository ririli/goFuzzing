package fuzzer

import (
	"fmt"
	"testing"

	"toolkit/internal/aftergo"
)

func TestSpawnCorpusDeduplicatesInFlightAndExhaustedTargets(t *testing.T) {
	root := aftergo.RootPath("TestSpawn")
	target := aftergo.Target{OwnerPath: root, AfterSite: 22, AfterSeq: 2, EntryPath: root.Child(11, 1)}
	pool := newSpawnCorpus(t.Context())
	pool.add(target, 0.5, 0)
	for range gortMaxTimeouts {
		selected := pool.get()
		if selected == nil || *selected != target {
			t.Fatalf("selected %v, want %v", selected, target)
		}
		pool.add(target, 0.5, 0)
		if duplicate := pool.get(); duplicate != nil {
			t.Fatalf("dispatched %v while the target was in flight", duplicate)
		}
		if pool.apply(target, aftergo.Timeout) || pool.apply(target, aftergo.Covered) {
			t.Fatal("an unsuccessful attempt or duplicate result was accepted as coverage")
		}
	}
	pool.add(target, 0.5, 0)
	if duplicate := pool.get(); duplicate != nil || pool.count() != 1 {
		t.Fatalf("exhausted target was requeued: %v", duplicate)
	}
}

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
