package goroutine

import (
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"toolkit/internal/aftergo"
)

func TestAfterGoEarlierChildStaysWithItsParent(t *testing.T) {
	control := &spawnControl{
		target: aftergo.Target{ChildSite: 11, ChildSeq: 1, AfterSite: 22, AfterSeq: 2},
		gate:   barrierGate{release: make(chan struct{})},
	}
	run := &spawnRun{spawns: []*spawnControl{control}, trace: true, timeout: time.Second}
	child := run.prepare(11, 41)
	AfterGo(child)
	otherChild := run.prepare(11, 42)
	AfterGo(otherChild)
	ChildSpawnEntry(otherChild)
	if got := atomic.LoadInt32(&control.gate.arrived); got != 0 {
		t.Fatalf("other child reached the selected gate: %d", got)
	}
	done := make(chan struct{})
	go func() {
		ChildSpawnEntry(child)
		close(done)
	}()
	waitForSpawnSide(t, &control.gate, 1)
	AfterGo(run.prepare(22, 42))
	if got := atomic.LoadInt32(&control.gate.arrived); got != 1 {
		t.Fatalf("other parent released the selected gate: %d", got)
	}
	AfterGo(run.prepare(22, 41))
	<-done
	if got := atomic.LoadInt32(&control.gate.arrived); got != 3 {
		t.Fatalf("selected earlier pair did not rendezvous: %d", got)
	}
	if sites := child.parent.sites; !reflect.DeepEqual(sites, []uint64{11, 22}) {
		t.Fatalf("parent sites = %v", sites)
	}
}

func TestAfterGoParentCanArriveFirst(t *testing.T) {
	control := &spawnControl{
		target: aftergo.Target{ChildSite: 11, ChildSeq: 1, AfterSite: 11, AfterSeq: 2},
		gate:   barrierGate{release: make(chan struct{})},
	}
	run := &spawnRun{spawns: []*spawnControl{control}, timeout: time.Second}
	first := run.prepare(11, 41)
	AfterGo(first)
	second := run.prepare(11, 41)
	done := make(chan struct{})
	go func() {
		AfterGo(second)
		close(done)
	}()
	waitForSpawnSide(t, &control.gate, 2)
	ChildSpawnEntry(first)
	<-done
	if got := atomic.LoadInt32(&control.gate.arrived); got != 3 {
		t.Fatalf("second launch did not rendezvous: %d", got)
	}
}

func TestAfterGoTimeoutReleasesChild(t *testing.T) {
	control := &spawnControl{
		target: aftergo.Target{ChildSite: 11, ChildSeq: 1, AfterSite: 22, AfterSeq: 2},
		gate:   barrierGate{release: make(chan struct{})},
	}
	run := &spawnRun{spawns: []*spawnControl{control}, timeout: time.Millisecond}
	ChildSpawnEntry(run.prepare(11, 41))
	AfterGo(run.prepare(22, 41))
	if got := atomic.LoadInt32(&control.gate.arrived); got != 4 {
		t.Fatalf("late parent changed the timeout result: %d", got)
	}
}

func TestAfterGoMatchesDescendantInEitherArrivalOrder(t *testing.T) {
	for _, entryFirst := range []bool{false, true} {
		name := "after-first"
		if entryFirst {
			name = "entry-first"
		}
		t.Run(name, func(t *testing.T) {
			root := aftergo.RootPath("Test")
			owner := root.Child(10, 1)
			entry := owner.Child(11, 1).Child(22, 1)
			control := &spawnControl{
				target: aftergo.Target{Owner: 10, OwnerPath: owner, AfterSite: 11, AfterSeq: 1, EntryPath: entry},
				gate:   barrierGate{release: make(chan struct{})},
			}
			run := &spawnRun{spawns: []*spawnControl{control}, timeout: 3 * time.Second}
			run.parents.Store(41, &spawnParent{instance: 41, path: root})
			run.enterChild(run.prepare(10, 41), 42)
			run.enterChild(run.prepare(10, 41), 43)

			wrongAfter := run.prepare(11, 43)
			run.enterChild(wrongAfter, 44)
			run.enterChild(run.prepare(22, 44), 45)
			AfterGo(wrongAfter)
			if got := atomic.LoadInt32(&control.gate.arrived); got != 0 {
				t.Fatalf("another instance of the same launch site reached the gate: %d", got)
			}

			rightAfter := run.prepare(11, 42)
			run.enterChild(rightAfter, 46)
			rightEntry := run.prepare(22, 46)
			first := func() { AfterGo(rightAfter) }
			second := func() { run.enterChild(rightEntry, 47) }
			side := int32(2)
			if entryFirst {
				first, second, side = second, first, 1
			}
			done := make(chan struct{})
			go func() {
				first()
				close(done)
			}()
			waitForSpawnSide(t, &control.gate, side)
			second()
			<-done
			if got := atomic.LoadInt32(&control.gate.arrived); got != 3 || control.bound.Load() != 42 || control.childID.Load() != 47 {
				t.Fatalf("wrong rendezvous: state=%d owner=%d entry=%d", got, control.bound.Load(), control.childID.Load())
			}
		})
	}
}

func waitForSpawnSide(t *testing.T, gate *barrierGate, want int32) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for atomic.LoadInt32(&gate.arrived) != want {
		if time.Now().After(deadline) {
			t.Fatalf("gate did not reach side %d", want)
		}
		time.Sleep(time.Millisecond)
	}
}
