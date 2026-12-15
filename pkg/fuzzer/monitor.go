package fuzzer

import (
	"context"
	"errors"
	"fmt"
	_ "net/http/pprof"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"toolkit/internal/aftergo"
	"toolkit/pkg/bug"
	"toolkit/pkg/feedback"
)

var (
	normal = true
)

type Monitor struct {
	etimes          int32
	max             int32
	doinit          uint32
	bugs            *bug.Set
	groupCompleted  int
	groupExecuted   int
	groupFailed     int
	coverageErr     error
	coverageResumed bool
}

func (m *Monitor) CoverageError() error { return m.coverageErr }

func (m *Monitor) CoverageResumed() bool { return m.coverageResumed }

// GroupStatus distinguishes an unobserved group from an oracle-clean run.
func (m *Monitor) GroupStatus() string {
	if m.groupFailed > 0 {
		return "TEST_FAIL"
	}
	if m.groupExecuted > 0 {
		return "PASS"
	}
	if m.groupCompleted > 0 {
		return "NO_COVERAGE"
	}
	return "INCOMPLETE"
}

type RunContext struct {
	In              Input
	Out             Output
	groupStatus     string
	groupDetails    string
	replay          bug.ReplayProgress
	spawnResults    []aftergo.Event
	entryResults    []aftergo.EntryEvent
	preExec         bool
	signalsRead     bool
	pairSignals     []*feedback.CoverageSignal
	opSignals       []*feedback.CoverageSignal
	globalBatch     *globalBatch
	completionPairs []instancePair
	outcome         executionOutcome
}

var workerID uint32

type bugFinding struct {
	event  bug.Event
	record bug.Record
	isNew  bool
}

type runAnalysis struct {
	pairSignals      []*feedback.CoverageSignal
	opSignals        []*feedback.CoverageSignal
	findings         []bugFinding
	newOracleFinding bool
	triggered        bool
}

// analyzeRun 解析一次执行的输出：信号与 bug 事件。
// bugs 为本 Monitor 私有集合（驱动 fuzzing 进展判断）；shared 为可选的
// 跨测试共享集合（非 nil 时同步写入，用于聚合报告）；bin/fn 记入证据供来源定位。
func analyzeRun(ctx RunContext, executionID uint64, bugs, shared *bug.Set, bin, fn string) runAnalysis {
	return analyzeRunContext(context.Background(), ctx, executionID, bugs, shared, bin, fn)
}

func inputDescription(in Input) string {
	parts := make([]string, 0, 2)
	if in.pairInput != nil {
		if value := in.pairInput.description(); value != "" {
			parts = append(parts, "pair="+value)
		}
	}
	if in.tryOpPair != nil {
		if value := in.tryOpPair.ToString(); value != "" {
			parts = append(parts, "op="+value)
		}
	}
	if len(parts) == 0 {
		return "empty chain"
	}
	return strings.Join(parts, " ")
}

func analyzeRunContext(session context.Context, ctx RunContext, executionID uint64, bugs, shared *bug.Set, bin, fn string) runAnalysis {
	pairSignals, opSignals := ctx.pairSignals, ctx.opSignals
	if !ctx.signalsRead {
		pairSignals, opSignals = feedback.ParseSignalsContext(session, ctx.Out.O)
	}
	result := runAnalysis{
		pairSignals: pairSignals,
		opSignals:   opSignals,
	}

	evidence := bug.Evidence{
		ExecutionID:  executionID,
		Mode:         "preexec",
		Bin:          bin,
		Fn:           fn,
		GroupMembers: ctx.In.groupMembers,
		Replay:       ctx.replay,
		PairCovered:  coveredPairsContext(session, pairSignals),
		OpCovered:    coveredPairsContext(session, opSignals),
		Duration:     ctx.Out.Time,
	}
	if ctx.In.groupRepeat > 1 {
		evidence.Mode = "replay"
	}
	hasInput := false
	if ctx.In.pairInput != nil && !ctx.In.pairInput.IsEmpty() {
		evidence.Mode = "validate"
		evidence.PairInput = ctx.In.pairInput.description()
		hasInput = true
	} else if ctx.In.gortPair != nil && len(ctx.In.gortPair.TryPair) > 0 {
		evidence.Mode = "validate"
		evidence.PairInput = ctx.In.gortPair.ToString()
		hasInput = true
	} else if ctx.In.funcPair != nil && len(ctx.In.funcPair.TryPair) > 0 {
		evidence.Mode = "validate"
		evidence.PairInput = ctx.In.funcPair.ToString()
		hasInput = true
	}
	if hasInput {
		evidence.Associated = matchesCoveredInputContext(session, ctx.In, pairSignals, opSignals)
	}
	if len(ctx.completionPairs) > 0 {
		evidence.Mode = "coverage_completion"
	}
	if ctx.In.tryOpPair != nil {
		evidence.OpInput = ctx.In.tryOpPair.ToString()
	}
	for _, event := range ctx.spawnResults {
		if evidence.SpawnInput == "" || evidence.SpawnStatus != aftergo.Covered && event.Status == aftergo.Covered {
			evidence.SpawnInput = event.Target.String()
			evidence.SpawnStatus = event.Status
			evidence.SpawnInstance = event.Instance
		}
		evidence.Associated = evidence.Associated || event.Status == aftergo.Covered
	}
	for _, event := range ctx.entryResults {
		if evidence.EntryInput == "" || evidence.EntryStatus != aftergo.Covered && event.Status == aftergo.Covered {
			evidence.EntryInput = event.Target.String()
			evidence.EntryStatus = event.Status
		}
		evidence.Associated = evidence.Associated || event.Status == aftergo.Covered
	}
	if ctx.Out.Err != nil {
		evidence.ExitError = ctx.Out.Err.Error()
	}

	// ParseContext stops scanning on cancellation. Preserve its completed
	// events even if the deadline expired while parsing a later report.
	for _, event := range bug.ParseContext(session, ctx.Out.O, ctx.Out.Trace) {
		record, isNew := bugs.Add(event, evidence)
		if shared != nil {
			shared.Add(event, evidence)
		}
		result.findings = append(result.findings, bugFinding{
			event:  event,
			record: record,
			isNew:  isNew,
		})
		// 新的 hang 候选即使不会让本次运行失败（回放确认实现之前），
		// 仍会作为 oracle 进展保留。
		result.newOracleFinding = result.newOracleFinding || isNew
		result.triggered = result.triggered || event.Triggered()
	}
	return result
}

// Instance feedback is keyed by the complete dispatched selector. A process
// timeout without a hook result does not count as a rendezvous timeout.
func (run *RunContext) readInstanceResults(outcome executionOutcome) {
	input := run.In.pairInput
	if input == nil || input.Batch.Empty() {
		return
	}
	missing := aftergo.Interrupted
	if outcome == executionCompleted || outcome == executionSkipped {
		missing = aftergo.Unmatched
	}

	if len(input.Spawns) > 0 {
		results := make(map[aftergo.Target]int, len(input.Spawns))
		for _, target := range input.Spawns {
			results[target] = len(run.spawnResults)
			run.spawnResults = append(run.spawnResults, aftergo.Event{Target: target, Status: missing})
		}
		aftergo.ReadLines(context.Background(), run.Out.O, aftergo.EventLine, func(event aftergo.Event) {
			index, sent := results[event.Target]
			if !sent {
				return
			}
			owner, entry := event.Instance, event.EntryInstance
			valid := event.Status == aftergo.Covered && owner > 0 && entry > 0 && owner != entry ||
				event.Status == aftergo.Timeout && (owner > 0 && entry == 0 || owner == 0 && entry > 0)
			if event.Target.EntryPath == "" {
				valid = owner > 0 && (event.Status == aftergo.Covered || event.Status == aftergo.Timeout)
			}
			if valid {
				run.spawnResults[index] = event
				delete(results, event.Target)
			}
		})
	}
	if len(input.Entries) > 0 {
		results := make(map[aftergo.EntryTarget]int, len(input.Entries))
		for _, target := range input.Entries {
			results[target] = len(run.entryResults)
			run.entryResults = append(run.entryResults, aftergo.EntryEvent{Target: target, Status: missing})
		}
		aftergo.ReadLines(context.Background(), run.Out.O, aftergo.EntryEventLine, func(event aftergo.EntryEvent) {
			index, sent := results[event.Target]
			if !sent {
				return
			}
			left, right := event.LeftInstance, event.RightInstance
			if event.Status == aftergo.Covered && left > 0 && right > 0 && left != right ||
				event.Status == aftergo.Timeout && (left > 0 && right == 0 || left == 0 && right > 0) {
				run.entryResults[index] = event
				delete(results, event.Target)
			}
		})
	}
}

func coveredPairsContext(session context.Context, signals []*feedback.CoverageSignal) []bug.Pair {
	work := sessionWork{ctx: session}
	pairs := make([]bug.Pair, 0, len(signals))
	for _, signal := range signals {
		if work.canceled() {
			return pairs
		}
		if signal == nil || !signal.Success {
			continue
		}
		pairs = append(pairs, bug.Pair{PreID: signal.PreID, NextID: signal.NextID})
	}
	return pairs
}

func matchesCoveredInput(in Input, pairSignals, opSignals []*feedback.CoverageSignal) bool {
	return matchesCoveredInputContext(context.Background(), in, pairSignals, opSignals)
}

func matchesCoveredInputContext(session context.Context, in Input, pairSignals, opSignals []*feedback.CoverageSignal) bool {
	work := sessionWork{ctx: session}
	// 先检查统一的 pairInput，再回退到旧字段
	matchPair := func() bool {
		if in.pairInput != nil && !in.pairInput.IsEmpty() {
			for _, signal := range pairSignals {
				if work.canceled() {
					return false
				}
				if signal == nil || !signal.Success {
					continue
				}
				for _, pair := range in.pairInput.Pairs {
					if work.canceled() {
						return false
					}
					if pair != nil && pairSignalKey(pair.ID1(), pair.ID2()) == pairSignalKey(signal.PreID, signal.NextID) {
						return true
					}
				}
			}
		} else if in.gortPair != nil && len(in.gortPair.TryPair) > 0 {
			for _, signal := range pairSignals {
				if work.canceled() {
					return false
				}
				if signal == nil || !signal.Success {
					continue
				}
				for _, pair := range in.gortPair.TryPair {
					if work.canceled() {
						return false
					}
					if pair != nil && pairSignalKey(pair.Gid1, pair.Gid2) == pairSignalKey(signal.PreID, signal.NextID) {
						return true
					}
				}
			}
		} else if in.funcPair != nil && len(in.funcPair.TryPair) > 0 {
			for _, signal := range pairSignals {
				if work.canceled() {
					return false
				}
				if signal == nil || !signal.Success {
					continue
				}
				for _, pair := range in.funcPair.TryPair {
					if work.canceled() {
						return false
					}
					if pair != nil && pairSignalKey(pair.FuncID1, pair.FuncID2) == pairSignalKey(signal.PreID, signal.NextID) {
						return true
					}
				}
			}
		}
		return false
	}
	if pairOk := matchPair(); pairOk {
		return true
	}
	if in.tryOpPair == nil {
		return false
	}
	for _, signal := range opSignals {
		if work.canceled() {
			return false
		}
		if signal == nil || !signal.Success {
			continue
		}
		for _, pair := range in.tryOpPair.TryPair {
			if work.canceled() {
				return false
			}
			if pair == nil || pair.Op1 == nil || pair.Op2 == nil {
				continue
			}
			if opSignalKey(pair.Op1.OpId, pair.Op2.OpId) == opSignalKey(signal.PreID, signal.NextID) {
				return true
			}
		}
	}
	return false
}

func monitorResult(bugs *bug.Set) (bool, []string) {
	if bugs != nil && bugs.HasTriggered() {
		return true, []string{"FAIL", bugs.Summary()}
	}
	return false, []string{"PASS", ""}
}

func shouldStopAfterRun(singleCrash bool, analysis runAnalysis) bool {
	return singleCrash && analysis.triggered
}

// shouldStopByFuzzTime 判断是否已达到整个 fuzzing 流程的总时长上限。
// maxFuzzTime <= 0 表示不限时，恒返回 false。
func shouldStopByFuzzTime(startTime time.Time, maxFuzzTime int) bool {
	return maxFuzzTime > 0 && time.Since(startTime) >= time.Duration(maxFuzzTime)*time.Second
}

func sendMonitorLog(logCh chan<- string, message string) {
	sendMonitorLogContext(context.Background(), logCh, message)
}

func sendMonitorLogContext(session context.Context, logCh chan<- string, message string) {
	if logCh == nil {
		return
	}
	select {
	case logCh <- message:
	case <-session.Done():
	}
}

func logBugFindings(logCh chan<- string, wid uint32, executionID uint64, findings []bugFinding) {
	logBugFindingsContext(context.Background(), logCh, wid, executionID, findings)
}

func logBugFindingsContext(session context.Context, logCh chan<- string, wid uint32, executionID uint64, findings []bugFinding) {
	work := sessionWork{ctx: session}
	for _, finding := range findings {
		if work.canceled() {
			return
		}
		if normal {
			sendMonitorLogContext(session, logCh, fmt.Sprintf(
				"%s\t[WORKER %v] ORACLE kind=%s signature=%s new=%t count=%d associated=%t execution=%d message=%q",
				time.Now().String(), wid, finding.event.Kind, finding.event.Signature,
				finding.isNew, finding.record.Count, finding.record.Last.Associated,
				executionID, finding.event.Message))
		}
		if finding.isNew && finding.event.Report != "" {
			group := ""
			if evidence := finding.record.Last; evidence.GroupMembers != "" {
				group = fmt.Sprintf(" group_entry=%s group_members=%s%s", evidence.Fn, evidence.GroupMembers, evidence.Replay.LogFields())
			}
			sendMonitorLogContext(session, logCh, fmt.Sprintf("%s\t[ORACLE REPORT] kind=%s signature=%s%s\n%s",
				time.Now().String(), finding.event.Kind, finding.event.Signature, group, finding.event.Report))
		}
	}
}

func (m *Monitor) Start(cfg *Config, ticket chan struct{}) (bool, []string) {
	startTime := time.Now()
	m.groupCompleted, m.groupExecuted, m.groupFailed = 0, 0, 0
	m.coverageErr = nil
	m.coverageResumed = false
	var attempts atomic.Uint64
	var counts executionCounts
	defer func() {
		fmt.Printf("[FUZZER] %s elapsed: %.3fs, etimes=%d\n", cfg.Fn, time.Since(startTime).Seconds(), atomic.LoadInt32(&m.etimes))
	}()
	if m.max == int32(0) {
		m.max = int32(cfg.MaxExecution)
	}
	m.doinit = uint32(1)
	m.bugs = bug.NewSet()
	debug := cfg.LogLevel == "debug"
	info := debug || cfg.LogLevel == "info"
	session, stop := newFuzzSession(startTime, cfg.MaxFuzzTime)
	defer stop()
	work := sessionWork{ctx: session}
	replay := cfg.GroupRepeat > 1
	// 根据颗粒度创建 adapter 与 PairCorpus（统一入口，避免多处模式分支）
	var adapter *GranularityAdapter
	var pairCorpus PairCorpus
	var corpusOp *CorpusOp
	var gort *CorpusGort
	var spawn *spawnCorpus
	var entry *entryCorpus
	var coverage *pairCoverage
	var global *globalSearch
	var coverageSession pairCoverageSession
	if !replay {
		adapter = GetAdapter(cfg.Granularity)
		pairCorpus = adapter.newCorpusContext(session, &cfg.Phase, cfg.DisabledInference)
		coverage = newPairCoverage()
		corpusOp = NewCorpusOp(&cfg.Phase)
		corpusOp.setContext(session)
		if !cfg.UseMutate {
			corpusOp.selectNum = 1
		}
		gort, _ = pairCorpus.(*CorpusGort)
		if gort != nil {
			gort.coverage = coverage
			if cfg.UseMutate && !cfg.NoSchedule {
				global = newGlobalSearch(session)
				global.coverage = coverage
				gort.global = global
				if cfg.RandomSelect {
					global.setRandom(cfg.RandomSeed)
				}
			} else {
				spawn = newSpawnCorpus(session)
				spawn.coverage = coverage
				gort.spawn = spawn
				entry = newEntryCorpus(session, !cfg.DisableEntryReduction)
				entry.coverage = coverage
				entry.logPruned = debug
				gort.entry = entry
			}
		} else if functions, ok := pairCorpus.(*CorpusFunc); ok {
			functions.coverage = coverage
		}
		if cfg.RandomSelect {
			if selector, ok := pairCorpus.(interface{ SetRandom(int64) }); ok {
				selector.SetRandom(cfg.RandomSeed)
			}
		}
	}
	wid := atomic.AddUint32(&workerID, 1)
	if coverage != nil {
		coverageSession = pairCoverageSession{
			Session: wid, Bin: cfg.Bin, Test: cfg.Fn, Mode: adapter.Mode, PairIdentity: "site",
		}
		if gort != nil {
			coverageSession.PairIdentity = "hook_site"
		}
		logPairCoverage("[PAIR_COVERAGE_BEGIN]", coverageSession)
	}
	completeCoverage := global != nil && cfg.CoverageCheckpoint != ""
	var completion *globalCompletion
	var completionStart time.Time
	var mainStop string
	var mainTrace, mainClosed bool
	var activeMain *RunContext
	var mainStarted map[instancePair]bool
	if completeCoverage {
		mainStarted = make(map[instancePair]bool)
		if cfg.ResumeCoverage {
			var err error
			completion, err = loadGlobalCompletion(cfg.CoverageCheckpoint)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				m.coverageErr = fmt.Errorf("read coverage checkpoint for %s: %w", cfg.Fn, err)
				return monitorResult(m.bugs)
			}
			if completion != nil {
				m.coverageResumed = true
				atomic.StoreInt32(&m.etimes, completion.mainRuns)
				if completion.exhausted() {
					completion.logSummary(wid, cfg.Fn, "complete", "already_complete")
					return monitorResult(m.bugs)
				}
				fmt.Printf("[GLOBAL_COMPLETION_RESUME] session=%d test=%q\n", wid, cfg.Fn)
				completionStart = time.Now()
			}
		}
	}
	var jobs chan RunContext
	var resultBuffer int
	if cfg.MaxWorker <= 0 {
		cfg.MaxWorker = DefaultConfig().MaxWorker
	}
	if global != nil {
		jobs = make(chan RunContext, cfg.MaxWorker)
	}
	if completeCoverage {
		resultBuffer = cfg.MaxWorker
	}
	ch := make(chan RunContext, resultBuffer)
	var workers sync.WaitGroup
	recordMainStart := func(run *RunContext) {
		if completeCoverage && run.Out.started && run.globalBatch != nil {
			for _, assignment := range run.globalBatch.assignments {
				mainStarted[assignment.target.pair] = true
			}
		}
	}
	recordCompletion := func(run RunContext) {
		completion.record(run)
		if !run.Out.started && session.Err() == nil && m.coverageErr == nil {
			m.coverageErr = fmt.Errorf("start coverage execution for %s: %w", cfg.Fn, run.Out.Err)
		}
		if traceReady(run.Out.Trace) {
			fingerprint, entries, hooks := instanceWitness(readInstanceTree(context.Background(), run.Out.Trace))
			if _, observed := completion.witnesses[fingerprint]; len(entries) > 0 && !observed {
				completion.witnesses[fingerprint] = false
				aftergo.Write(os.Stdout, "[GLOBAL_COMPLETION_WITNESS] ", struct {
					Session uint32
					Test    string
					Entries []checkpointPoint
					Hooks   []checkpointPoint
				}{wid, cfg.Fn, checkpointPoints(entries), checkpointPoints(hooks)})
			}
		}
	}
	freezeCompletion := func() {
		mainClosed = true
		fmt.Printf("[GLOBAL_MAIN_END] session=%d test=%q reason=%s executions=%d unique_covered=%d first_dispatches=%d\n",
			wid, cfg.Fn, mainStop, m.etimes, global.uniqueCovered, len(mainStarted))
		if mainTrace {
			completion = freezeGlobalCompletion(global, mainStarted, mainStop, m.etimes)
		}
	}
	defer func() {
		deadlineReached := shouldStopByFuzzTime(startTime, cfg.MaxFuzzTime)
		stop()
		if completeCoverage {
			close(jobs)
		}
		workers.Wait()
		if completeCoverage {
			finishMainRun := func(run *RunContext) {
				recordMainStart(run)
				if traceReady(run.Out.Trace) {
					mainTrace = true
					// The last in-flight results can arrive after the session
					// deadline. Preserve their already-produced topology.
					ctx := global.ctx
					global.ctx = context.Background()
					global.observe(readInstanceTree(global.ctx, run.Out.Trace), nil, false)
					global.ctx = ctx
				}
				global.apply(run, false, wid, cfg.Fn, uint64(m.etimes))
			}
			if activeMain != nil {
				finishMainRun(activeMain)
			}
			for len(ch) > 0 {
				run := <-ch
				if len(run.completionPairs) == 0 {
					atomic.AddInt32(&m.etimes, 1)
					finishMainRun(&run)
				} else {
					recordCompletion(run)
				}
			}
			if completion == nil && !mainClosed {
				if mainStop == "" {
					mainStop = "max_fuzz_time"
				}
				freezeCompletion()
			} else if completion != nil {
				// Jobs still queued at cancellation never reached a worker.
				for run := range jobs {
					completion.queue = append(completion.queue, run.completionPairs...)
				}
			}
			switch {
			case completion == nil:
				m.coverageErr = fmt.Errorf("%s: no valid instance trace for coverage completion", cfg.Fn)
				fmt.Printf("[GLOBAL_COMPLETION] session=%d test=%q status=no_trace\n", wid, cfg.Fn)
			default:
				if !completionStart.IsZero() {
					completion.elapsed += time.Since(completionStart)
				}
				status, reason := "complete", "queue_exhausted"
				if !completion.exhausted() {
					status, reason = "incomplete", "stopped"
					if m.coverageErr != nil {
						reason = "execution_or_checkpoint_error"
					} else if deadlineReached {
						reason = "max_fuzz_time"
					} else if mainStop == "single_crash" {
						reason = "single_crash"
					}
					if m.coverageErr == nil {
						m.coverageErr = fmt.Errorf("%s: first-dispatch coverage incomplete", cfg.Fn)
					}
				}
				if err := completion.save(cfg.CoverageCheckpoint); err != nil {
					status, reason = "checkpoint_error", "write_failed"
					m.coverageErr = errors.Join(m.coverageErr, fmt.Errorf("save coverage checkpoint for %s: %w", cfg.Fn, err))
				}
				completion.logSummary(wid, cfg.Fn, status, reason)
			}
		}
		if entry != nil && entry.count() > 0 {
			fmt.Printf("[ENTRY_REDUCTION] session=%d test=%q pruned=%d\n", wid, cfg.Fn, entry.pruned.Load())
		}
		if global != nil {
			global.logSummary(wid, cfg.Fn)
		}
		counts.logSummary(wid, cfg.Fn)
		if coverage != nil {
			logPairCoverage("[PAIR_COVERAGE]", coverage.summarize(coverageSession))
		}
		if cfg.GroupMembers != "" {
			totalAttempts := attempts.Load()
			fmt.Printf("[TEST_GROUP_SUMMARY] entry=%s attempts=%d complete=%d all_skipped=%d incomplete=%d\n",
				cfg.Fn, totalAttempts, m.groupCompleted, m.groupCompleted-m.groupExecuted, totalAttempts-uint64(m.groupCompleted))
		}
	}()
	quit := cfg.MaxQuit
	newRun := func() RunContext {
		return RunContext{
			preExec: atomic.LoadUint32(&cfg.Phase) == 0,
			In: Input{
				cmd: cfg.Bin, args: testArgs(cfg.Fn), timeout: cfg.TimeOut, recovertimeout: cfg.RecoverTimeOut,
				groupMembers: cfg.GroupMembers, groupRepeat: cfg.GroupRepeat, disabledRules: cfg.DisabledInference,
			},
		}
	}
	dowork := func() {
		defer workers.Done()
		for {
			if work.canceled() {
				return
			}
			var run RunContext
			if jobs != nil {
				select {
				case job, open := <-jobs:
					if !open {
						return
					}
					run = job
				case <-session.Done():
					return
				}
			} else {
				run = newRun()
				if !replay && !cfg.NoSchedule {
					run.In.pairInput = pairCorpus.GetInput()
					run.In.tryOpPair = corpusOp.getInput(cfg.UseMutate)
					if work.canceled() {
						return
					}
				}
				run.preExec = atomic.LoadUint32(&cfg.Phase) == 0
				run.In.spawnTrace = gort != nil && (run.In.pairInput != nil && !run.In.pairInput.Batch.Empty() ||
					run.In.pairInput.IsEmpty() && (run.In.tryOpPair == nil || len(run.In.tryOpPair.TryPair) == 0))
			}
			in := run.In
			attempt := attempts.Add(1)
			e := Executor{}
			run.Out = e.RunContext(session, in)
			if err := session.Err(); !completeCoverage && !run.Out.started && err != nil && errors.Is(run.Out.Err, err) {
				return
			}
			if in.groupMembers != "" {
				if replay {
					run.groupStatus, run.groupDetails, run.replay = groupReplayResult(run.Out.O, in.groupMembers, in.groupRepeat, testProcessAborted(run.Out.Err))
				} else {
					run.groupStatus, run.groupDetails = groupResult(run.Out.O)
				}
				if run.groupStatus == "complete" && run.Out.Err != nil {
					run.groupStatus = "test_failed"
				}
			}
			// Account for the result before sending it. The monitor can stop
			// consuming results while the workers are still finishing.
			outcome := run.executionOutcome(cfg.Fn)
			run.outcome = outcome
			run.readInstanceResults(outcome)
			if len(run.completionPairs) > 0 {
				if outcome == executionTimedOut {
					fmt.Printf("{TIMEOUT_EXEC} session=%d test=%q phase=coverage_completion timeout_s=%d elapsed_s=%.3f\n",
						wid, cfg.Fn, in.timeout, run.Out.Time.Seconds())
				}
				ch <- run
				continue
			}
			counts[outcome].Add(1)
			for _, result := range run.spawnResults {
				fmt.Printf("[AFTERGO_RESULT] session=%d test=%q attempt=%d status=%s parent_instance=%d entry_instance=%d input=%s\n",
					wid, cfg.Fn, attempt, result.Status, result.Instance, result.EntryInstance, result.Target)
			}
			for _, result := range run.entryResults {
				fmt.Printf("[ENTRY_RESULT] session=%d test=%q attempt=%d status=%s left_instance=%d right_instance=%d input=%s\n",
					wid, cfg.Fn, attempt, result.Status, result.LeftInstance, result.RightInstance, result.Target)
			}
			if coverage != nil && run.Out.started {
				if !in.pairInput.IsEmpty() {
					run.pairSignals, run.opSignals = feedback.ParseSignals(run.Out.O)
					run.signalsRead = true
				}
				coverage.recordRun(&run, run.pairSignals)
			}
			if outcome == executionTimedOut {
				fmt.Printf("{TIMEOUT_EXEC} session=%d test=%q attempt=%d timeout_s=%d elapsed_s=%.3f\n",
					wid, cfg.Fn, attempt, in.timeout, run.Out.Time.Seconds())
			}
			if completeCoverage {
				ch <- run
				continue
			}
			select {
			case <-session.Done():
				return
			case ch <- run:
			}
		}
	}
	for i := 0; i < cfg.MaxWorker; i++ {
		workers.Add(1)
		go dowork()
	}
	var inProgress, preExecInProgress int
	dispatch := func() {
		if global == nil || m.coverageErr != nil {
			return
		}
		if completion != nil {
			for inProgress < cfg.MaxWorker && !work.canceled() {
				pairs, input := completion.dispatch(session)
				if input == nil {
					break
				}
				run := newRun()
				run.preExec = false
				run.In.spawnTrace = true
				run.In.pairInput = input
				run.completionPairs = pairs
				// The supervised jobs channel has room for every reservation.
				jobs <- run
				inProgress++
			}
			return
		}
		if mainStop != "" {
			return
		}
		preExec := pairCorpus.InPreExec()
		// Drain concurrent pre-execution witnesses before ranking the first
		// validation batch, including those launched before stability was met.
		if !preExec && preExecInProgress > 0 {
			return
		}
		for inProgress < cfg.MaxWorker && m.etimes+int32(inProgress) < m.max && !work.canceled() {
			run := newRun()
			run.In.spawnTrace = true
			if preExec {
				preExecInProgress++
			} else {
				run.globalBatch, run.In.pairInput = global.dispatch(wid, cfg.Fn)
				run.In.tryOpPair = corpusOp.Get()
			}
			select {
			case jobs <- run:
				inProgress++
			case <-session.Done():
				return
			}
		}
	}
	// The same deadline reaches result waits, corpus computations and child
	// executions. No additional execution or binary-level time limit is added.
	for {
		if !completeCoverage && m.etimes >= m.max {
			stop()
			return monitorResult(m.bugs)
		}
		if completeCoverage && completion == nil && m.etimes >= m.max && mainStop == "" {
			mainStop = "max_execution"
		}
		if work.canceled() || shouldStopByFuzzTime(startTime, cfg.MaxFuzzTime) {
			if info {
				sendMonitorLogContext(session, cfg.LogCh, fmt.Sprintf("%s\t[WORKER] MaxFuzzTime %ds reached, elapsed %.3fs",
					time.Now().String(), cfg.MaxFuzzTime, time.Since(startTime).Seconds()))
			}
			stop()
			return monitorResult(m.bugs)
		}
		if completeCoverage && completion == nil && mainStop != "" && inProgress == 0 {
			freezeCompletion()
			if completion == nil {
				return monitorResult(m.bugs)
			}
			if !completion.exhausted() {
				if err := completion.save(cfg.CoverageCheckpoint); err != nil {
					m.coverageErr = fmt.Errorf("save coverage checkpoint for %s: %w", cfg.Fn, err)
					return monitorResult(m.bugs)
				}
				completionStart = time.Now()
			}
		}
		dispatch()
		if completion != nil && inProgress == 0 && (completion.exhausted() || m.coverageErr != nil) {
			return monitorResult(m.bugs)
		}
		var ctx RunContext
		select {
		case ctx = <-ch:
		case <-session.Done():
			return monitorResult(m.bugs)
		}
		if global != nil {
			inProgress--
			if ctx.preExec {
				preExecInProgress--
			}
		}
		if len(ctx.completionPairs) > 0 {
			recordCompletion(ctx)
			executionID := uint64(completion.mainRuns) + uint64(completion.runs)
			analysis := analyzeRunContext(session, ctx, executionID, m.bugs, cfg.SharedBugs, cfg.Bin, cfg.Fn)
			logBugFindingsContext(session, cfg.LogCh, wid, executionID, analysis.findings)
			if shouldStopAfterRun(cfg.SingleCrash, analysis) {
				mainStop = "single_crash"
				return monitorResult(m.bugs)
			}
			continue
		}
		executionID := uint64(atomic.AddInt32(&m.etimes, 1))
		if completeCoverage {
			activeMain = &ctx
			recordMainStart(&ctx)
		}
		if work.canceled() {
			return monitorResult(m.bugs)
		}
		if cfg.GroupMembers != "" {
			label := "members"
			if replay {
				label = "rounds"
			}
			status := ctx.groupStatus
			if status != "incomplete" {
				m.groupCompleted++
			}
			if status == "complete" || status == "test_failed" {
				m.groupExecuted++
			}
			if status == "test_failed" {
				m.groupFailed++
			}
			sendMonitorLogContext(session, cfg.LogCh, fmt.Sprintf("[TEST_GROUP_RESULT] entry=%s execution=%d status=%s%s %s=%s",
				cfg.Fn, executionID, status, ctx.replay.LogFields(), label, ctx.groupDetails))
		}
		var inputc string

		inputc = inputDescription(ctx.In)

		if debug {
			sendMonitorLogContext(session, cfg.LogCh, fmt.Sprintf("%s\t[WORKER %v] Input: %s", time.Now().String(), wid, inputc))
		}

		analysis := analyzeRunContext(session, ctx, executionID, m.bugs, cfg.SharedBugs, cfg.Bin, cfg.Fn)
		logBugFindingsContext(session, cfg.LogCh, wid, executionID, analysis.findings)
		if work.canceled() {
			return monitorResult(m.bugs)
		}

		madeProgress := analysis.newOracleFinding
		if !replay {
			// stderr → 种子信息（通过 GranularityAdapter 解析，按颗粒度分发）
			pairs, opInfos, err := adapter.ParsePairsContext(session, ctx.Out.Trace)
			if err == nil {
				if len(pairs) > 0 {
					coverage.collect(session, pairs, adapter.Mode, ctx.Out.Trace, ctx.preExec)
					pairCorpus.AddConcurrencyPairs(pairs)
				}
				if len(opInfos) > 0 {
					corpusOp.Add(opInfos)
				}
			}
			if work.canceled() {
				return monitorResult(m.bugs)
			}
			var tree instanceTree
			validTrace := global != nil && traceReady(ctx.Out.Trace)
			mainTrace = mainTrace || validTrace
			if validTrace || spawn != nil && ctx.In.spawnTrace && (pairCorpus.InPreExec() || cfg.UseMutate) {
				tree = readInstanceTree(session, ctx.Out.Trace)
				if global != nil {
					natural := ctx.In.pairInput.IsEmpty() && (ctx.In.tryOpPair == nil || len(ctx.In.tryOpPair.TryPair) == 0)
					madeProgress = global.observe(tree, pairs, natural) || madeProgress
				} else if (ctx.In.pairInput == nil || ctx.In.pairInput.Batch.Empty()) && entry.addTrace(tree) {
					madeProgress = true
				}
			}
			if global != nil && !validTrace && ctx.outcome == executionCompleted {
				global.traceMissing++
			}
			newEdges := 0
			edges, err := adapter.ParseEdgesContext(session, ctx.Out.Trace)
			if len(edges) > 0 {
				newEdges = pairCorpus.AddConcurrencyEdges(edges)
			}
			if err != nil && debug {
				sendMonitorLogContext(session, cfg.LogCh, fmt.Sprintf("%s\t[WORKER %v] Failed to parse some topology edges: %v", time.Now().String(), wid, err))
			}
			if work.canceled() {
				return monitorResult(m.bugs)
			}

			// 预执行阶段判断（通过接口统一调用）
			wasPreExec := pairCorpus.InPreExec()
			if wasPreExec {
				pairCorpus.TryEndPreExec(cfg.MaxPreExecRound)
			}
			if global != nil && ctx.preExec && preExecInProgress == 0 && !pairCorpus.InPreExec() {
				fmt.Printf("[GLOBAL_PRESTAGE] witnesses=%d overlap_evidence=%d session=%d test=%q\n",
					len(global.traces), len(global.overlapEvidence), wid, cfg.Fn)
				pairCorpus.OnPreExecEnd(corpusOp)
			} else if global == nil && wasPreExec {
				pairCorpus.OnPreExecEnd(corpusOp)
			}
			if work.canceled() {
				return monitorResult(m.bugs)
			}

			// fuzzing 阶段
			pairSignals, opSignals := analysis.pairSignals, analysis.opSignals
			if debug {
				sendMonitorLogContext(session, cfg.LogCh, fmt.Sprintf("%s\t[WORKER %v] Signals: pair=%d op=%d",
					time.Now().String(), wid, len(pairSignals), len(opSignals)))
			}
			madeProgress = madeProgress || newEdges > 0 || pairCorpus.InPreExec()
			if global != nil {
				before := global.uniqueCovered
				newSites := global.apply(&ctx, validTrace, wid, cfg.Fn, executionID)
				madeProgress = madeProgress || ctx.preExec || global.uniqueCovered > before
				corpusOp.OnGortCovered(gort.addPairs(newSites))
			} else {
				var instancePairs []pairIDs
				var instanceHit, instanceTimeout bool
				for _, result := range ctx.entryResults {
					instanceHit = instanceHit || result.Status == aftergo.Covered
					instanceTimeout = instanceTimeout || result.Status == aftergo.Timeout
					if entry.apply(result.Target, result.Status, cfg.UseMutate) {
						madeProgress = true
						tree.mutateEntry(result, cfg.DisabledInference, entry, spawn)
						if ids := entryPairIDs(result.Target); ids.first != ids.second {
							instancePairs = append(instancePairs, ids)
						}
					}
				}
				if cfg.UseMutate {
					for _, result := range ctx.spawnResults {
						instanceHit = instanceHit || result.Status == aftergo.Covered
						instanceTimeout = instanceTimeout || result.Status == aftergo.Timeout
						if spawn.apply(result.Target, result.Status) {
							madeProgress = true
							tree.mutateAfter(result, cfg.DisabledInference, spawn)
						}
					}
					var newlyCovered []feedback.ConcurrencyPair
					if gort != nil && (instanceHit || instanceTimeout || len(pairSignals) > 0) {
						newlyCovered = gortToConcurrencyPairsContext(session, gort.applySignals(pairSignals, instancePairs, instanceHit, instanceTimeout))
					} else if len(pairSignals) > 0 {
						newlyCovered = pairCorpus.ApplyConcurrencySignals(pairSignals)
					}
					if len(newlyCovered) > 0 {
						madeProgress = true
						pairCorpus.OnCoveredByOp(corpusOp, newlyCovered)
					}
				}
			}
			if corpusOp.applyRun(&ctx, wid, cfg.Fn) > 0 {
				madeProgress = true
			}
		}
		if work.canceled() {
			return monitorResult(m.bugs)
		}
		activeMain = nil

		if madeProgress {
			quit = cfg.MaxQuit
		} else {
			quit--
		}
		if shouldStopAfterRun(cfg.SingleCrash, analysis) {
			mainStop = "single_crash"
			stop()
			return monitorResult(m.bugs)
		}
		if quit <= 0 {
			if completeCoverage {
				if mainStop == "" {
					mainStop = "max_quit"
				}
				continue
			}
			if info {
				sendMonitorLogContext(session, cfg.LogCh, fmt.Sprintf("%s\t[WORKER %v] Fuzzing seems useless, QUIT", time.Now().String(), wid))
			}
			stop()
			return monitorResult(m.bugs)
		}
	}

}
