package goroutine

import (
	"testing"
	"time"
)

func TestGlobalGateDeadlineStartsBeforeWaiting(t *testing.T) {
	gate := &barrierGate{release: make(chan struct{})}
	first := gate.beginTarget(1, time.Millisecond, time.Second)
	time.Sleep(10 * time.Millisecond)
	// The first side might still be waiting on a different target at its hook.
	late := gate.beginTarget(2, time.Millisecond, time.Second)
	if got := late.wait(); got != gatePending {
		t.Fatalf("late arrival reported %v", got)
	}
	if got := first.wait(); got != gateTimeout || first.waitMicros() != 1000 {
		t.Fatalf("first arrival reported %v after %dµs", got, first.waitMicros())
	}
}
