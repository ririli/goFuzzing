package goroutine

import (
	"sync/atomic"
	"testing"
	"time"

	"toolkit/internal/aftergo"
)

func TestEntryMatchesSameSiteByCreationPath(t *testing.T) {
	root := aftergo.RootPath("TestEntry_1")
	control := &entryControl{
		target: aftergo.NewEntryTarget(root.Child(42, 1), root.Child(42, 2)),
		gate:   barrierGate{release: make(chan struct{})},
	}
	run := &spawnRun{trace: true, entries: []*entryControl{control}, timeout: time.Second}
	run.parents.Store(1, &spawnParent{instance: 1, path: root})
	first, second, unrelated := run.prepare(42, 1), run.prepare(42, 1), run.prepare(42, 1)
	run.enterChild(unrelated, 30)
	if got := atomic.LoadInt32(&control.gate.arrived); got != 0 {
		t.Fatalf("unselected instance entered gate: %d", got)
	}
	done := make(chan struct{})
	go func() {
		run.enterChild(second, 20)
		close(done)
	}()
	waitForSpawnSide(t, &control.gate, 2)
	run.enterChild(first, 10)
	<-done
	if control.left.Load() != 10 || control.right.Load() != 20 || atomic.LoadInt32(&control.gate.arrived) != 3 {
		t.Fatal("arrival order changed the selected sides")
	}
	nested := run.prepare(99, 20)
	run.enterChild(nested, 40)
	if edge := run.edges[len(run.edges)-1]; edge.Parent != 20 || edge.Child != 40 || edge.Path != second.path.Child(99, 1) {
		t.Fatalf("unexpected nested creation edge: %+v", edge)
	}
}
