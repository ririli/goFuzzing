package operation

import (
	"encoding/json"
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"toolkit/internal/aftergo"
	"toolkit/internal/oporder"
)

type timedOperation struct {
	target  oporder.Target
	claimed atomic.Bool
}

func parseTimedOperations(input string) {
	var targets []oporder.Target
	if err := json.Unmarshal([]byte(input), &targets); err != nil {
		fmt.Fprintln(os.Stderr, "[GOPIE] invalid", oporder.InputEnv)
		return
	}
	config.mu.Lock()
	defer config.mu.Unlock()
	if config.timed == nil {
		config.timed = make(map[uint64]*timedOperation, len(targets))
	}
	for _, target := range targets {
		if target.Valid() && config.timed[target.Next] == nil {
			config.timed[target.Next] = &timedOperation{target: target}
		}
	}
}

func (op *timedOperation) run() {
	start := time.Now()
	if !op.claimed.CompareAndSwap(false, true) {
		return
	}
	result, emitted := op.wait(start, operationCompletion(op.target.Pre), cancel)
	if !emitted {
		return
	}
	aftergo.Write(os.Stdout, oporder.ResultLine, result)
	if result.Status == oporder.Covered {
		fmt.Printf("{COVERED_OP} {%d, %d}\n", op.target.Pre, op.target.Next)
	} else {
		fmt.Printf("{TIMEOUT_OP} {%d, %d}\n", op.target.Pre, op.target.Next)
	}
}

func (op *timedOperation) wait(start time.Time, prior *completion, canceled <-chan struct{}) (oporder.Result, bool) {
	limit := op.target.Wait()
	result := oporder.Result{Target: op.target, Status: oporder.Timeout, WaitMicros: limit.Microseconds()}
	cover := func() {
		elapsed := max(0, prior.endedAt.Sub(start))
		if elapsed <= limit {
			result.Status = oporder.Covered
			result.WaitMicros = elapsed.Microseconds()
		}
	}

	select {
	case <-prior.done:
		cover()
		return result, true
	default:
	}

	timer := time.NewTimer(time.Until(start.Add(limit)))
	defer timer.Stop()
	select {
	case <-prior.done:
		cover()
	case <-timer.C:
		// Prior completion can be observable at the same time as the timer.
		// Use its timestamp to decide which happened first.
		select {
		case <-prior.done:
			cover()
		default:
		}
	case <-canceled:
		return oporder.Result{}, false
	}
	return result, true
}
