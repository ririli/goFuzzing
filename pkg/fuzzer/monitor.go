package fuzzer

import (
	"context"
	"fmt"
	_ "net/http/pprof"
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
	etimes         int32
	max            int32
	doinit         uint32
	bugs           *bug.Set
	groupCompleted int
	groupExecuted  int
	groupFailed    int
}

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
	In           Input
	Out          Output
	groupStatus  string
	groupDetails string
	replay       bug.ReplayProgress
	spawnResult  aftergo.Event
	entryResult  aftergo.EntryEvent
	preExec      bool
	signalsRead  bool
	pairSignals  []*feedback.CoverageSignal
	opSignals    []*feedback.CoverageSignal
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
		if value := in.pairInput.ToString(); value != "" {
			parts = append(parts, "pair="+value)
		}
	}
	if in.tryOpPair != nil {
		if value := in.tryOpPair.ToString(); value != "" {
			parts = append(parts, "op="+value)
		}
	}
	if in.spawnInput != nil {
		parts = append(parts, "spawn="+in.spawnInput.String())
	}
	if in.entryInput != nil {
		parts = append(parts, "entry="+in.entryInput.String())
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
		evidence.PairInput = ctx.In.pairInput.ToString()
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
	if ctx.In.tryOpPair != nil {
		evidence.OpInput = ctx.In.tryOpPair.ToString()
	}
	if ctx.In.spawnInput != nil {
		evidence.Mode = "validate"
		evidence.SpawnInput = ctx.In.spawnInput.String()
		event := ctx.spawnResult
		if event.Status == "" {
			event = classifySpawn(session, &ctx, ctx.executionOutcome(fn))
		}
		evidence.SpawnStatus = event.Status
		evidence.SpawnInstance = event.Instance
		evidence.Associated = evidence.SpawnStatus == aftergo.Covered
	}
	if ctx.In.entryInput != nil {
		evidence.Mode = "validate"
		evidence.EntryInput = ctx.In.entryInput.String()
		event := ctx.entryResult
		if event.Status == "" {
			event = classifyEntry(session, &ctx, ctx.executionOutcome(fn))
		}
		evidence.EntryStatus = event.Status
		evidence.Associated = event.Status == aftergo.Covered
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

func classifySpawn(session context.Context, run *RunContext, outcome executionOutcome) aftergo.Event {
	result := aftergo.Event{Target: *run.In.spawnInput}
	aftergo.ReadLines(session, run.Out.O, aftergo.EventLine, func(event aftergo.Event) {
		if result.Status != "" || event.Target != result.Target {
			return
		}
		owner, entry := event.Instance, event.EntryInstance
		if event.Target.EntryPath == "" {
			if owner > 0 && (event.Status == aftergo.Covered || event.Status == aftergo.Timeout) {
				result = event
			}
		} else if (event.Status == aftergo.Covered && owner > 0 && entry > 0 && owner != entry) ||
			(event.Status == aftergo.Timeout && (owner > 0 && entry == 0 || owner == 0 && entry > 0)) {
			result = event
		}
	})
	if result.Status == "" {
		result.Status = aftergo.Interrupted
		if outcome == executionCompleted || outcome == executionSkipped {
			result.Status = aftergo.Unmatched
		}
	}
	return result
}

func classifyEntry(session context.Context, run *RunContext, outcome executionOutcome) aftergo.EntryEvent {
	result := aftergo.EntryEvent{Target: *run.In.entryInput}
	aftergo.ReadLines(session, run.Out.O, aftergo.EntryEventLine, func(event aftergo.EntryEvent) {
		if result.Status != "" || event.Target != result.Target {
			return
		}
		left, right := event.LeftInstance, event.RightInstance
		if (event.Status == aftergo.Covered && left > 0 && right > 0 && left != right) ||
			(event.Status == aftergo.Timeout && (left > 0 && right == 0 || left == 0 && right > 0)) {
			result = event
		}
	})
	if result.Status == "" {
		result.Status = aftergo.Interrupted
		if outcome == executionCompleted || outcome == executionSkipped {
			result.Status = aftergo.Unmatched
		}
	}
	return result
}

func coveredPairs(signals []*feedback.CoverageSignal) []bug.Pair {
	return coveredPairsContext(context.Background(), signals)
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
	var coverageSession pairCoverageSession
	var scheduleTurn atomic.Uint64
	if !replay {
		adapter = GetAdapter(cfg.Granularity)
		pairCorpus = adapter.newCorpusContext(session, &cfg.Phase, cfg.DisabledInference)
		coverage = newPairCoverage()
		corpusOp = NewCorpusOp(&cfg.Phase)
		corpusOp.setContext(session)
		gort, _ = pairCorpus.(*CorpusGort)
		if gort != nil {
			gort.coverage = coverage
			spawn = newSpawnCorpus(session)
			gort.spawn = spawn
			entry = newEntryCorpus(session, !cfg.DisableEntryReduction)
			entry.coverage = coverage
			entry.logPruned = debug
			gort.entry = entry
			if cfg.RandomSelect {
				spawn.setRandom(cfg.RandomSeed)
				entry.setRandom(cfg.RandomSeed)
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
		logPairCoverage("[PAIR_COVERAGE_BEGIN]", coverageSession)
	}
	ch := make(chan RunContext)
	var workers sync.WaitGroup
	defer func() {
		stop()
		workers.Wait()
		if entry != nil && entry.count() > 0 {
			fmt.Printf("[ENTRY_REDUCTION] session=%d test=%q pruned=%d\n", wid, cfg.Fn, entry.pruned.Load())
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
	dowork := func() {
		defer workers.Done()
		for {
			if work.canceled() {
				return
			}
			in := Input{
				cmd:            cfg.Bin,
				args:           testArgs(cfg.Fn),
				timeout:        cfg.TimeOut,
				recovertimeout: cfg.RecoverTimeOut,
				groupMembers:   cfg.GroupMembers,
				groupRepeat:    cfg.GroupRepeat,
				disabledRules:  cfg.DisabledInference,
			}
			if !replay && !cfg.NoSchedule {
				searchSpawn := spawn != nil && atomic.LoadUint32(&cfg.Phase) != 0
				var turn uint64
				if searchSpawn {
					turn = scheduleTurn.Add(1)
				}
				spawnFirst := turn%2 == 1
				if spawnFirst {
					in.spawnInput = spawn.get()
				}
				entryFirst := searchSpawn && turn%4 >= 2
				if in.spawnInput == nil && entryFirst {
					in.entryInput = entry.get()
				}
				if in.spawnInput == nil && in.entryInput == nil {
					in.pairInput = pairCorpus.GetInput()
					in.tryOpPair = corpusOp.Get()
					if searchSpawn && in.pairInput.IsEmpty() &&
						(in.tryOpPair == nil || len(in.tryOpPair.TryPair) == 0) {
						if !entryFirst {
							in.entryInput = entry.get()
						}
						if in.entryInput == nil && !spawnFirst {
							in.spawnInput = spawn.get()
						}
					}
				}
				if work.canceled() {
					return
				}
			}
			in.spawnTrace = spawn != nil && in.pairInput.IsEmpty() &&
				(in.tryOpPair == nil || len(in.tryOpPair.TryPair) == 0)
			attempt := attempts.Add(1)
			e := Executor{}
			run := RunContext{In: in, preExec: atomic.LoadUint32(&cfg.Phase) == 0, Out: e.RunContext(session, in)}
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
			counts[outcome].Add(1)
			if in.spawnInput != nil {
				run.spawnResult = classifySpawn(session, &run, outcome)
				fmt.Printf("[AFTERGO_RESULT] session=%d test=%q attempt=%d status=%s parent_instance=%d entry_instance=%d input=%s\n",
					wid, cfg.Fn, attempt, run.spawnResult.Status, run.spawnResult.Instance, run.spawnResult.EntryInstance, in.spawnInput)
			}
			if in.entryInput != nil {
				run.entryResult = classifyEntry(context.Background(), &run, outcome)
				fmt.Printf("[ENTRY_RESULT] session=%d test=%q attempt=%d status=%s left_instance=%d right_instance=%d input=%s\n",
					wid, cfg.Fn, attempt, run.entryResult.Status, run.entryResult.LeftInstance, run.entryResult.RightInstance, in.entryInput)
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
			select {
			case <-session.Done():
				return
			case ch <- run:
			}
		}
	}
	if cfg.MaxWorker <= 0 {
		cfg.MaxWorker = DefaultConfig().MaxWorker
	}
	for i := 0; i < cfg.MaxWorker; i++ {
		workers.Add(1)
		go dowork()
	}
	// The same deadline reaches result waits, corpus computations and child
	// executions. No additional execution or binary-level time limit is added.
	for {
		if m.etimes >= m.max {
			stop()
			return monitorResult(m.bugs)
		}
		if work.canceled() || shouldStopByFuzzTime(startTime, cfg.MaxFuzzTime) {
			if info {
				sendMonitorLogContext(session, cfg.LogCh, fmt.Sprintf("%s\t[WORKER] MaxFuzzTime %ds reached, elapsed %.3fs",
					time.Now().String(), cfg.MaxFuzzTime, time.Since(startTime).Seconds()))
			}
			stop()
			return monitorResult(m.bugs)
		}
		var ctx RunContext
		select {
		case ctx = <-ch:
		case <-session.Done():
			return monitorResult(m.bugs)
		}
		if work.canceled() {
			return monitorResult(m.bugs)
		}
		executionID := uint64(atomic.AddInt32(&m.etimes, 1))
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
			if spawn != nil && ctx.In.spawnTrace && (pairCorpus.InPreExec() || cfg.UseMutate) {
				var instanceEdges []aftergo.EntryEdge
				aftergo.ReadLines(session, ctx.Out.Trace, aftergo.EntryEdgeLine, func(edge aftergo.EntryEdge) {
					instanceEdges = append(instanceEdges, edge)
				})
				var launches []aftergo.Trace
				aftergo.ReadLines(session, ctx.Out.Trace, aftergo.TraceLine, func(trace aftergo.Trace) {
					launches = append(launches, trace)
				})
				tree = newInstanceTree(session, instanceEdges, launches)
				if ctx.In.entryInput == nil && ctx.In.spawnInput == nil && entry.addTrace(tree) {
					madeProgress = true
				}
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
			if atomic.LoadUint32(&cfg.Phase) == 0 {
				pairCorpus.TryEndPreExec(cfg.MaxPreExecRound)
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
			var instancePair pairIDs
			if target := ctx.In.entryInput; target != nil && entry.apply(*target, ctx.entryResult.Status, cfg.UseMutate) {
				madeProgress = true
				tree.mutateEntry(ctx.entryResult, cfg.DisabledInference, entry, spawn)
				if left, right := target.Left.Site(), target.Right.Site(); left != right {
					instancePair = unorderedPairIDs(left, right)
				}
			}
			if cfg.UseMutate {
				if ctx.In.spawnInput != nil && spawn.apply(*ctx.In.spawnInput, ctx.spawnResult.Status) {
					madeProgress = true
					tree.mutateAfter(ctx.spawnResult, cfg.DisabledInference, spawn)
				}
				var newlyCovered []feedback.ConcurrencyPair
				if instancePair != (pairIDs{}) {
					newlyCovered = gortToConcurrencyPairsContext(session, gort.applySignals(pairSignals, instancePair))
				} else if len(pairSignals) > 0 {
					newlyCovered = pairCorpus.ApplyConcurrencySignals(pairSignals)
				}
				if len(newlyCovered) > 0 {
					madeProgress = true
					pairCorpus.OnCoveredByOp(corpusOp, newlyCovered)
				}
				if len(opSignals) > 0 {
					if corpusOp.ApplySignals(opSignals) > 0 {
						madeProgress = true
					}
				}
			}
		}
		if work.canceled() {
			return monitorResult(m.bugs)
		}

		if madeProgress {
			quit = cfg.MaxQuit
		} else {
			quit--
		}
		if shouldStopAfterRun(cfg.SingleCrash, analysis) {
			stop()
			return monitorResult(m.bugs)
		}
		if quit <= 0 {
			if info {
				sendMonitorLogContext(session, cfg.LogCh, fmt.Sprintf("%s\t[WORKER %v] Fuzzing seems useless, QUIT", time.Now().String(), wid))
			}
			stop()
			return monitorResult(m.bugs)
		}
	}

}
