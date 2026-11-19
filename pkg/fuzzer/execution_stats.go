package fuzzer

import (
	"fmt"
	"strings"
	"sync/atomic"
)

type executionOutcome uint8

const (
	executionCompleted executionOutcome = iota
	executionSkipped
	executionTimedOut
	executionCanceled
	executionOtherExit
	executionStartError
)

type executionCounts [executionStartError + 1]atomic.Uint64

func (counts *executionCounts) logSummary(sessionID uint32, test string) {
	completed := counts[executionCompleted].Load()
	skipped := counts[executionSkipped].Load()
	timeouts := counts[executionTimedOut].Load()
	canceled := counts[executionCanceled].Load()
	otherExits := counts[executionOtherExit].Load()
	started := completed + skipped + timeouts + canceled + otherExits
	fmt.Printf("[FUZZER_EXEC_SUMMARY] session=%d test=%q started=%d completed=%d skipped=%d execution_timeouts=%d session_canceled=%d other_exits=%d start_errors=%d\n",
		sessionID, test, started, completed, skipped, timeouts, canceled, otherExits, counts[executionStartError].Load())
}

func (run *RunContext) executionOutcome(test string) executionOutcome {
	if !run.Out.started {
		return executionStartError
	}
	switch run.Out.termination {
	case processTimedOut:
		return executionTimedOut
	case processCanceled:
		return executionCanceled
	}
	if testProcessAborted(run.Out.Err) {
		return executionOtherExit
	}

	if run.In.groupMembers != "" {
		switch run.groupStatus {
		case "complete", "test_failed":
			return executionCompleted
		case "all_skipped":
			return executionSkipped
		default:
			return executionOtherExit
		}
	}

	testPrefix := test + " ("
	for line := range strings.SplitSeq(run.Out.O, "\n") {
		report, ok := strings.CutPrefix(line, "--- ")
		if !ok {
			continue
		}
		status, detail, ok := strings.Cut(report, ": ")
		if !ok || !strings.HasPrefix(detail, testPrefix) {
			continue
		}
		switch status {
		case "PASS", "FAIL":
			return executionCompleted
		case "SKIP":
			return executionSkipped
		}
	}
	return executionOtherExit
}
