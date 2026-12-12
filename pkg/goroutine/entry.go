package goroutine

import (
	"os"
	"sync/atomic"
	"time"

	"toolkit/internal/aftergo"
)

type entryControl struct {
	target  aftergo.EntryTarget
	timeout time.Duration
	gate    barrierGate
	left    atomic.Int64
	right   atomic.Int64
}

func (c *entryControl) begin(path aftergo.Path, instance int, timeout time.Duration) func() {
	var side int32
	switch path {
	case c.target.Left:
		if !c.left.CompareAndSwap(0, int64(instance)) {
			return nil
		}
		side = 1
	case c.target.Right:
		if !c.right.CompareAndSwap(0, int64(instance)) {
			return nil
		}
		side = 2
	default:
		return nil
	}
	arrival := c.gate.beginTarget(side, c.timeout, timeout)
	return func() {
		event := aftergo.EntryEvent{Target: c.target}
		switch arrival.wait() {
		case gateCovered:
			event.Status = aftergo.Covered
			event.LeftInstance = int(c.left.Load())
			event.RightInstance = int(c.right.Load())
		case gateTimeout:
			event.Status = aftergo.Timeout
			if side == 1 {
				event.LeftInstance = instance
			} else {
				event.RightInstance = instance
			}
		default:
			return
		}
		event.WaitMicros = arrival.waitMicros()
		aftergo.Write(os.Stdout, aftergo.EntryEventLine, event)
	}
}
