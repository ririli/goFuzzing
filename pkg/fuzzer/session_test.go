package fuzzer

import (
	"context"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"
)

func TestFuzzSessionDeadline(t *testing.T) {
	start := time.Now()
	for _, limit := range []int{-1, 0, 1800} {
		ctx, cancel := newFuzzSession(start, limit)
		deadline, bounded := ctx.Deadline()
		if bounded != (limit > 0) {
			t.Fatalf("limit %d: deadline present = %t", limit, bounded)
		}
		if bounded && !deadline.Equal(start.Add(1800*time.Second)) {
			t.Fatalf("deadline = %s, want original session start + 1800s", deadline)
		}
		cancel()
	}
}

func TestSessionSortPreservesOrdering(t *testing.T) {
	type candidate struct {
		id    int
		score int
	}
	want := make([]candidate, 1000)
	for i := range want {
		want[i] = candidate{id: i, score: (i * 31) % 13}
	}
	got := append([]candidate(nil), want...)
	sort.Slice(want, func(i, j int) bool { return want[i].score > want[j].score })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	work := sessionWork{ctx: ctx}
	if !work.sort(got, func(i, j int) bool { return got[i].score > got[j].score }) {
		t.Fatal("an active session must complete its sort")
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("session sorting changed ordering, including equal-score ties")
	}
}

func TestSessionSortCancelsInsideComparator(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	work := sessionWork{ctx: ctx}
	values := []int{5, 4, 3, 2, 1}
	comparisons := 0
	if work.sort(values, func(i, j int) bool {
		comparisons++
		cancel()
		return values[i] < values[j]
	}) {
		t.Fatal("canceled sort reported completion")
	}
	if comparisons != 1 {
		t.Fatalf("comparisons after cancel = %d, want 1", comparisons)
	}
}

func TestSessionSortPropagatesOtherPanics(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	work := sessionWork{ctx: ctx}
	defer func() {
		if recovered := recover(); recovered != "comparison failed" {
			t.Fatalf("unexpected sort panic was lost: %v", recovered)
		}
	}()
	work.sort([]int{2, 1}, func(i, j int) bool { panic("comparison failed") })
}

func TestSessionLockWaitCancels(t *testing.T) {
	for _, read := range []bool{false, true} {
		t.Run(map[bool]string{false: "write", true: "read"}[read], func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			work := sessionWork{ctx: ctx}
			var mu sync.RWMutex
			mu.Lock()
			result := make(chan bool, 1)
			go func() {
				if read {
					result <- work.rlock(&mu)
				} else {
					result <- work.lock(&mu)
				}
			}()
			cancel()
			select {
			case acquired := <-result:
				if acquired {
					t.Fatal("canceled waiter acquired a held lock")
				}
			case <-time.After(time.Second):
				mu.Unlock()
				t.Fatal("lock waiter did not cancel")
			}
			mu.Unlock()
			if !mu.TryLock() {
				t.Fatal("canceled waiter left a lock acquisition behind")
			}
			mu.Unlock()
		})
	}
}
