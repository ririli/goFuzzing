package fuzzer

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"toolkit/internal/aftergo"
)

func TestSpawnCorpusKeepsOnlyEarlierOccurrences(t *testing.T) {
	pool := newSpawnCorpus(context.Background())
	for _, trace := range []aftergo.Trace{
		{Owner: 100, Instance: 1, Sites: []uint64{11, 11, 22}},
		{Owner: 100, Instance: 2, Sites: []uint64{11, 11, 22}},
		{Owner: 100, Instance: 3, Sites: []uint64{33}},
		{Owner: 100, Instance: 4, Sites: []uint64{44, 55, 66}},
	} {
		pool.addTrace(trace)
	}
	if got := pool.count(); got != 5 {
		t.Fatalf("static candidates = %d, want 5", got)
	}
	var targets = make(map[aftergo.Target]bool)
	for target := pool.get(); target != nil; target = pool.get() {
		if targets[*target] || !pool.apply(*target, aftergo.Covered) {
			t.Fatalf("duplicate or unrecognized target: %v", target)
		}
		targets[*target] = true
	}
	want := make(map[aftergo.Target]bool)
	for _, occurrence := range [][4]int{{11, 1, 11, 2}, {11, 1, 22, 3}, {11, 2, 22, 3},
		{44, 1, 55, 2}, {44, 1, 66, 3}, {55, 2, 66, 3}} {
		want[aftergo.Target{
			Owner: 100, ChildSite: uint64(occurrence[0]), ChildSeq: occurrence[1],
			AfterSite: uint64(occurrence[2]), AfterSeq: occurrence[3],
		}] = true
	}
	if !reflect.DeepEqual(targets, want) {
		t.Fatalf("targets = %v, want %v", targets, want)
	}
}

func TestSpawnOutcomeDistinguishesUnmatchedAndInterrupted(t *testing.T) {
	target := aftergo.Target{ChildSite: 11, ChildSeq: 1, AfterSite: 22, AfterSeq: 2}
	run := RunContext{In: Input{spawnInput: &target}}
	if got := classifySpawn(context.Background(), &run, executionCompleted).Status; got != aftergo.Unmatched {
		t.Fatalf("completed without a gate = %q", got)
	}
	if got := classifySpawn(context.Background(), &run, executionTimedOut).Status; got != aftergo.Interrupted {
		t.Fatalf("process timeout without a gate result = %q", got)
	}
	run.Out.O = fmt.Sprintf("%s{\"target\":%s,\"instance\":1,\"status\":\"timeout\"}\n", aftergo.EventLine, target)
	if got := classifySpawn(context.Background(), &run, executionCompleted); got.Status != aftergo.Timeout || got.Instance != 1 {
		t.Fatalf("gate timeout = %+v", got)
	}
}
