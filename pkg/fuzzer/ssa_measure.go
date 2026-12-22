package fuzzer

import (
	"fmt"
	"sync/atomic"
	"time"

	"toolkit/pkg/bug"
	"toolkit/pkg/feedback"
)

// MeasureSSAOnce uses the same trace, structural validation and site grouping
// as full search, without starting concurrent pre-executions or directed jobs.
func MeasureSSAOnce(cfg *Config) (string, error) {
	if cfg.SSAIndex == nil || cfg.SSAMode == "off" || cfg.SSAReportDir == "" {
		return "", fmt.Errorf("missing SSA index, enabled mode or report directory")
	}
	session, stop := newFuzzSession(time.Now(), cfg.MaxFuzzTime)
	defer stop()
	id := atomic.AddUint32(&workerID, 1)
	var counts executionCounts
	defer counts.logSummary(id, cfg.Fn)
	run := RunContext{preExec: true, In: Input{cmd: cfg.Bin, args: testArgs(cfg.Fn), timeout: maxGlobalTimeout,
		recovertimeout: cfg.RecoverTimeOut, disabledRules: cfg.DisabledInference, spawnTrace: true}}
	run.Out = new(Executor).RunContext(session, run.In)
	outcome := run.executionOutcome(cfg.Fn)
	counts[outcome].Add(1)
	result := analyzeRunContext(session, run, 1, bug.NewSet(), cfg.SharedBugs, cfg.Bin, cfg.Fn)
	logBugFindingsContext(session, cfg.LogCh, id, 1, result.findings)
	if outcome == executionSkipped {
		return "SSA_SKIPPED", nil
	}
	if outcome != executionCompleted || !traceReady(run.Out.Trace) {
		return "", fmt.Errorf("incomplete pre-execution: outcome=%d trace_ready=%t exit=%v", outcome, traceReady(run.Out.Trace), run.Out.Err)
	}
	pairs, _, err := feedback.ParseGortPairsContext(session, run.Out.Trace)
	if err != nil {
		return "", err
	}
	s := newGlobalSearch(session)
	s.configure(cfg)
	s.observe(readInstanceTree(session, run.Out.Trace), pairs, true)
	s.measureEntries()
	if err := session.Err(); err != nil {
		return "", err
	}
	if err := s.filter.log(id, cfg.Fn, "preexec"); err != nil {
		return "", err
	}
	strict := s.filter.Counts["independent"]
	fmt.Printf("[GLOBAL_SSA_COMPARE] session=%d test=%q raw=%d strict=%d v7=%d extra=%d test_failed=%t\n",
		id, cfg.Fn, len(s.filter.SitePairs), strict, strict+len(s.filter.Heuristics), len(s.filter.Heuristics), run.Out.Err != nil)
	if run.Out.Err != nil {
		return "SSA_MEASURED_TEST_FAILED", nil
	}
	return "SSA_MEASURED", nil
}

// Drain both entry products beyond the normal dispatch frontier. AfterGo
// never participates in the SSA denominator. Do not retain pending jobs.
func (s *globalSearch) measureEntries() {
	s.scanCandidates(overlapEntries, true)
	s.scanCandidates(structuralEntries, true)
}
