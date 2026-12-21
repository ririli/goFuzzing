package fuzzer

import (
	"context"
	"fmt"

	"toolkit/internal/aftergo"
	"toolkit/internal/oporder"
)

// Each operation can wait on one predecessor in a batch. Following the
// predecessor chain rules out cycles before adding a new dependency.
func addOpDependency(predecessors map[uint64]uint64, pair oporder.Pair) bool {
	if predecessors[pair.Next] != 0 {
		return false
	}
	for pre := pair.Pre; pre != 0; pre = predecessors[pre] {
		if pre == pair.Next {
			return false
		}
	}
	predecessors[pair.Next] = pair.Pre
	return true
}

func (co *CorpusOp) applyRun(run *RunContext, sessionID uint32, test string) int {
	input := run.In.tryOpPair
	if input == nil || len(input.Targets) == 0 {
		return 0
	}
	expected := make(map[oporder.Target]oporder.Result, len(input.Targets))
	for _, target := range input.Targets {
		status := aftergo.Interrupted
		if run.outcome == executionCompleted {
			status = aftergo.Unmatched
		}
		expected[target] = oporder.Result{Target: target, Status: status}
	}
	ctx := co.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	aftergo.ReadLines(ctx, run.Out.O, oporder.ResultLine, func(event oporder.Result) {
		previous, sent := expected[event.Target]
		if !sent || event.WaitMicros < 0 || event.WaitMicros > event.Wait().Microseconds() {
			return
		}
		validTimeout := event.Status == oporder.Timeout && (co.unmatched == nil || run.outcome == executionCompleted)
		if event.Status == oporder.Covered || validTimeout && previous.Status != oporder.Covered {
			expected[event.Target] = event
		}
	})

	if !co.lock(&co.mu) {
		return 0
	}
	defer co.mu.Unlock()

	covered := 0
	finished := make(map[oporder.Pair]string)
	for _, target := range input.Targets {
		site := target.Pair
		if co.inFlight[site] != input {
			continue
		}
		delete(co.inFlight, site)
		event := expected[target]
		switch event.Status {
		case oporder.Covered:
			covered++
			finished[site] = oporder.Covered
		case oporder.Timeout:
			delete(co.unmatched, site)
			co.pairTimeouts[site]++
			if co.pairTimeouts[site] == opMaxTimeouts {
				finished[site] = oporder.Timeout
			}
		case aftergo.Unmatched:
			// OP-only batches must also converge when a site never executes.
			if co.unmatched != nil {
				co.unmatched[site]++
				if co.unmatched[site] == globalMaxUnmatched {
					finished[site] = aftergo.Unmatched
				}
			}
		}
		fmt.Printf("[OP_ATTEMPT] session=%d test=%q batch_id=%d pre=%d next=%d wait_ms=%d status=%s wait_us=%d retired=%t unresolved=%t\n",
			sessionID, test, input.BatchID, site.Pre, site.Next, target.WaitMS,
			event.Status, event.WaitMicros, finished[site] == oporder.Timeout, finished[site] == aftergo.Unmatched)
	}
	if len(finished) == 0 {
		return covered
	}
	for site, status := range finished {
		co.terminal[site] = status
		delete(co.unmatched, site)
		delete(co.pairTimeouts, site)
		delete(co.attempts, site)
	}
	for key, pair := range co.SusConPairs {
		if pair == nil || pair.Op1 == nil || pair.Op2 == nil {
			continue
		}
		switch finished[opSitePair(pair)] {
		case oporder.Covered:
			co.CoveredConPairs[key] = pair
		case oporder.Timeout:
			co.InfeasiblePairs[key] = pair
		case aftergo.Unmatched:
			// No signal is not evidence of infeasibility.
		default:
			continue
		}
		delete(co.SusConPairs, key)
		delete(co.TryPairs, key)
	}
	return covered
}
