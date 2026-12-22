package fuzzer

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"toolkit/internal/aftergo"
	"toolkit/pkg/feedback"
)

const (
	globalMaxUnmatched = 3
	globalHitsToGrow   = 4
	globalFrontier     = 128 // Prefetch only. choose can materialize more in the same batch.
)

var globalWaitMS = [...]int{10, 20, 250, 1000, aftergo.MaxTargetWaitMS}

type waitingSide uint8

const (
	firstSide waitingSide = iota + 1
	secondSide
)

type globalCandidate struct {
	pair            instancePair
	originalPair    instancePair
	cursor          instanceCursor
	rotate          bool
	lane            globalLane
	order           uint64
	attempts        int
	timeouts        int
	noSignal        int
	waiter          waitingSide
	timeoutEntry    aftergo.EntryTarget
	stableDirection bool
	hinted, changed bool
}

type globalAssignment struct {
	rankedGlobalCandidate
	waitMS int
}

type globalBatch struct {
	id          uint64
	capacity    int
	assignments []globalAssignment
}

type globalStats struct {
	dispatched, covered, timeout, noSignal, interrupted int
	waitMicros                                          int64
}

func (s *globalStats) record(status string, micros int64) {
	s.waitMicros += micros
	switch status {
	case aftergo.Covered:
		s.covered++
	case aftergo.Timeout:
		s.timeout++
	case aftergo.Unmatched:
		s.noSignal++
	default:
		s.interrupted++
	}
}

// globalSearch is owned by the monitor. Workers receive immutable batches
// and return observations without reserving or changing targets themselves.
type globalSearch struct {
	sessionWork
	coverage        *pairCoverage
	timeoutPolicy   string
	graph           timeoutGraph
	timeoutStats    timeoutStats
	filter          entryFilter
	traces          map[[32]byte]bool
	hookNeighbors   map[[2]instancePoint]bool
	overlapEvidence map[overlapEvidenceKey]bool
	overlaps        map[pairIDs][]overlapWitness
	products        [globalLaneCount][]instanceProduct
	untried         [globalLaneCount]int
	known           map[instancePair]bool
	pool            []siteWitness
	groups          map[pairIDs]bool
	instances       map[aftergo.EntryTarget]bool
	pending         map[*globalCandidate]bool
	retired         []*globalCandidate
	inFlight        map[uint64]*globalBatch
	capacity        int
	nextBatch       uint64
	fullHits        int
	unresolved      int
	uniqueCovered   int
	stableRetired   int
	flippedRetired  int
	reducedSent     int
	reducedCovered  int
	traceMissing    int
	waitStats       [timeoutThreshold]globalStats
	batchStats      map[int]*globalStats
}

func newGlobalSearch(ctx context.Context) *globalSearch {
	return &globalSearch{
		timeoutPolicy: "downweight", sessionWork: sessionWork{ctx: ctx}, capacity: 1,
		traces: make(map[[32]byte]bool), hookNeighbors: make(map[[2]instancePoint]bool),
		overlapEvidence: make(map[overlapEvidenceKey]bool), overlaps: make(map[pairIDs][]overlapWitness),
		known: make(map[instancePair]bool), pending: make(map[*globalCandidate]bool),
		groups: make(map[pairIDs]bool), instances: make(map[aftergo.EntryTarget]bool),
		inFlight:   make(map[uint64]*globalBatch),
		batchStats: make(map[int]*globalStats),
	}
}

func (s *globalSearch) refill(lane globalLane) {
	for s.untried[lane] < globalFrontier && s.nextCandidate(lane) != nil {
	}
}

func (s *globalSearch) nextCandidate(lane globalLane) *globalCandidate {
	return s.scanCandidates(lane, false)
}

func (s *globalSearch) scanCandidates(lane globalLane, measureOnly bool) *globalCandidate {
	for len(s.products[lane]) > 0 && !s.canceled() {
		product := &s.products[lane][0]
		before := *product
		pair, ok := product.next()
		if !ok {
			*product = instanceProduct{}
			s.products[lane] = s.products[lane][1:]
			continue
		}
		var cursor instanceCursor
		if pair.first.seq == 0 {
			ids := entryPairIDs(pair.entryTarget())
			if s.groups[ids] {
				continue
			}
			if product.witness != 0 {
				pair, ok = cursor.first(s.ctx, s.pool, product.witness, ids)
				if s.canceled() {
					*product = before
					return nil
				}
				if !ok {
					continue
				}
			}
			if !pair.valid() {
				continue
			}
			s.groups[ids] = true
		} else if s.known[pair] || !pair.valid() {
			continue
		}
		if s.filter.skip(pair) || measureOnly {
			continue
		}
		target := &globalCandidate{pair: pair, originalPair: pair, cursor: cursor, lane: lane, order: uint64(len(s.known))}
		s.known[pair] = true
		s.pending[target] = true
		s.untried[lane]++
		s.coverage.generateGlobal(pair)
		return target
	}
	return nil
}

type rankedGlobalCandidate struct {
	target           *globalCandidate
	score            float64
	neighbor         float64
	original, factor float64
	hint             timeoutHint
	firstTry, pruned bool
}

func (s *globalSearch) rank(target *globalCandidate) rankedGlobalCandidate {
	s.selectInstance(target)
	neighbor := s.neighborWeight(target.pair)
	base := s.prior(target.pair) * math.Pow(0.8, float64(target.timeouts)) * math.Pow(0.9, float64(target.noSignal))
	r := rankedGlobalCandidate{target: target, neighbor: neighbor, score: base * neighbor, original: base * neighbor, factor: 1}
	if s.rng != nil || s.timeoutPolicy == "off" {
		return r
	}
	r.hint = s.graph.hint(target.pair)
	if r.hint.side == 0 {
		return r
	}
	r.pruned = s.timeoutPolicy == "prune"
	if !target.hinted {
		target.hinted = true
		s.timeoutStats.hits++
		if r.pruned {
			s.timeoutStats.pruned++
			fmt.Printf("[GLOBAL_TIMEOUT_PRUNE] input=%s direction=%d via=%q\n", target.pair.entryTarget(), r.hint.side, r.hint.via)
		}
	}
	if !r.pruned {
		r.factor = transitiveWeight
		r.score = base * min(neighbor, r.factor)
		if r.score < r.original && !target.changed {
			target.changed = true
			s.timeoutStats.changed++
		}
	}
	return r
}

func (r rankedGlobalCandidate) outranks(other rankedGlobalCandidate) bool {
	return other.target == nil || r.score > other.score ||
		r.score == other.score && r.target.order < other.target.order
}

func (s *globalSearch) choose(ranked *[]rankedGlobalCandidate, graph *instanceBatchGraph, firstTry bool) rankedGlobalCandidate {
	var best rankedGlobalCandidate
	consider := func(item rankedGlobalCandidate) {
		if item.pruned {
			return
		}
		if firstTry {
			// Reserved slots use materialization order, independent of all weights.
			item.score = 1
			item.firstTry = true
		}
		target := item.target
		if s.pending[target] && (!firstTry || target.attempts == 0) &&
			item.outranks(best) && graph.accepts(target.pair) {
			best = item
		}
	}
	for _, item := range *ranked {
		if s.canceled() {
			return rankedGlobalCandidate{}
		}
		consider(item)
		if s.rng != nil && best.target != nil {
			return best
		}
	}
	// Advance beyond the frontier when an unseen legal target could beat the
	// current choice. Every boosted candidate appears in an overlap product,
	// so the other products only need to be searched up to the default prior.
	for lane := range globalLaneCount {
		if firstTry && best.target != nil {
			break // Newly materialized candidates cannot be older.
		}
		upper := 1.0
		if !firstTry && lane == overlapEntries {
			upper = 1.5
		}
		for best.target == nil || best.score < upper {
			target := s.nextCandidate(lane)
			if target == nil {
				break
			}
			item := s.rank(target)
			*ranked = append(*ranked, item)
			consider(item)
			if s.rng != nil && best.target != nil {
				return best
			}
		}
	}
	return best
}

func (s *globalSearch) dispatch(sessionID uint32, test string) (*globalBatch, *PairInput) {
	for lane := range globalLaneCount {
		s.refill(lane)
	}
	ranked := make([]rankedGlobalCandidate, 0, len(s.pending))
	for target := range s.pending {
		if s.canceled() {
			return nil, nil
		}
		ranked = append(ranked, s.rank(target))
	}
	if s.rng != nil {
		if !s.sort(ranked, func(i, j int) bool { return ranked[i].target.order < ranked[j].target.order }) {
			return nil, nil
		}
		s.rng.Shuffle(len(ranked), func(i, j int) { ranked[i], ranked[j] = ranked[j], ranked[i] })
	}

	var graph instanceBatchGraph
	batch := &globalBatch{id: s.nextBatch + 1, capacity: s.capacity}
	input := &PairInput{Batch: aftergo.Batch{Global: true}}
	for len(batch.assignments) < batch.capacity && !s.canceled() {
		firstTry := s.rng == nil && len(batch.assignments) < batch.capacity/4
		item := s.choose(&ranked, &graph, firstTry)
		if firstTry && item.target == nil {
			item = s.choose(&ranked, &graph, false)
		}
		if item.target == nil || s.canceled() {
			break
		}
		graph.add(item.target.pair)
		target := item.target
		waitMS := globalWaitMS[target.timeouts]
		delete(s.pending, target)
		if target.attempts == 0 {
			s.untried[target.lane]--
			if target.pair.first.seq == 0 {
				s.timeoutStats.entryFirst++
			}
		}
		target.attempts++
		batch.assignments = append(batch.assignments, globalAssignment{item, waitMS})
		s.waitStats[target.timeouts].dispatched++
		if !item.firstTry && item.neighbor < 1 {
			s.reducedSent++
		}
		if target.pair.first.seq == 0 {
			input.Entries = append(input.Entries, target.pair.entryTarget())
			input.EntryWaitMS = append(input.EntryWaitMS, waitMS)
		} else {
			input.Spawns = append(input.Spawns, target.pair.afterTarget())
			input.SpawnWaitMS = append(input.SpawnWaitMS, waitMS)
		}
	}
	actual := len(batch.assignments)
	if actual == 0 {
		return nil, nil
	}
	s.nextBatch = batch.id
	s.inFlight[batch.id] = batch
	if s.batchStats[actual] == nil {
		s.batchStats[actual] = &globalStats{}
	}
	s.batchStats[actual].dispatched += actual
	fmt.Printf("[GLOBAL_BATCH] session=%d test=%q batch_id=%d capacity=%d actual=%d input=%s\n",
		sessionID, test, batch.id, batch.capacity, actual, input.Batch.String())
	return batch, input
}

type globalFeedback struct {
	status     string
	waiter     waitingSide
	waitMicros int64
}

func (s *globalSearch) apply(run *RunContext, traceValid bool, sessionID uint32, test string, execution uint64) []*feedback.GortPairInfo {
	batch := run.globalBatch
	if batch == nil || s.inFlight[batch.id] != batch {
		return nil
	}
	delete(s.inFlight, batch.id)
	entries := make(map[aftergo.EntryTarget]globalFeedback, len(run.entryResults))
	for _, event := range run.entryResults {
		key, f := entryFeedback(event)
		entries[key] = f
	}
	spawns := make(map[aftergo.Target]globalFeedback, len(run.spawnResults))
	for _, event := range run.spawnResults {
		side := secondSide
		if event.Instance > 0 {
			side = firstSide
		}
		spawns[event.Target] = globalFeedback{event.Status, side, event.WaitMicros}
	}
	actual := len(batch.assignments)
	var newSites []*feedback.GortPairInfo
	hit := false
	for _, assignment := range batch.assignments {
		target := assignment.target
		pair := target.pair
		var outcome globalFeedback
		var identity fmt.Stringer
		if pair.first.seq == 0 {
			selector := pair.entryTarget()
			outcome, identity = entries[selector], selector
		} else {
			selector := pair.afterTarget()
			outcome, identity = spawns[selector], selector
		}
		if outcome.status != aftergo.Covered && (outcome.status != aftergo.Timeout || run.outcome != executionCompleted) {
			outcome.status = aftergo.Interrupted
			if run.outcome == executionCompleted {
				outcome.status = aftergo.Unmatched
			}
		}
		if pair.first.seq == 0 {
			if run.Out.started || outcome.status == aftergo.Covered || outcome.status == aftergo.Timeout {
				s.instances[pair.entryTarget()] = outcome.status == aftergo.Covered
			}
			s.timeoutStats.waitMicros += outcome.waitMicros
			if s.timeoutPolicy != "off" && s.rng == nil {
				s.graph.observe(pair.entryTarget(), outcome)
			}
			if outcome.status == aftergo.Covered {
				s.timeoutStats.entryCovered++
				if assignment.hint.side != 0 {
					s.timeoutStats.counterexamples++
				}
				if !assignment.firstTry && assignment.score < assignment.original {
					s.timeoutStats.reducedCovered++
				}
			}
		}
		s.waitStats[target.timeouts].record(outcome.status, outcome.waitMicros)
		s.batchStats[actual].record(outcome.status, outcome.waitMicros)
		switch outcome.status {
		case aftergo.Covered:
			hit = true
			s.uniqueCovered++
			if !assignment.firstTry && assignment.neighbor < 1 {
				s.reducedCovered++
			}
			if pair.first.seq == 0 {
				ids := entryPairIDs(pair.entryTarget())
				newSites = append(newSites, &feedback.GortPairInfo{
					Gid1: ids.first, Gid2: ids.second, Confidence: 1,
					IsObserved: true, SourceType: instanceCoverageSource,
				})
			}
		case aftergo.Timeout:
			target.noSignal = 0
			// Only actual timeouts count. An interrupted retry on another
			// instance must not invalidate evidence on the original path.
			var key aftergo.EntryTarget
			if pair.first.seq == 0 {
				key = pair.entryTarget()
			}
			if target.timeouts == 0 {
				target.timeoutEntry = key
			}
			target.stableDirection = outcome.waiter != 0 && (target.timeouts == 0 ||
				target.stableDirection && target.waiter == outcome.waiter && target.timeoutEntry == key)
			target.timeouts++
			if target.timeouts == timeoutThreshold {
				s.retired = append(s.retired, target)
				if target.stableDirection {
					s.stableRetired++
				} else {
					s.flippedRetired++
				}
			}
			target.waiter = outcome.waiter
		case aftergo.Unmatched:
			target.noSignal++
			if target.noSignal == globalMaxUnmatched {
				s.unresolved++
			}
		}
		if outcome.status != aftergo.Covered && target.timeouts < timeoutThreshold && target.noSignal < globalMaxUnmatched {
			target.rotate = pair.first.seq == 0
			s.pending[target] = true
		}
		waiter := waitingSide(0)
		if outcome.status == aftergo.Timeout {
			waiter = outcome.waiter
		}
		fmt.Printf("[GLOBAL_TARGET] session=%d test=%q execution=%d batch_id=%d actual=%d wait_ms=%d status=%s wait_us=%d process_ms=%d waiter=%d retired=%t unresolved=%t neighbor=%.2f unique_covered=%d transitive=%d via=%q T=%.2f original=%.6f score=%.6f first_try_score=%t input=%s\n",
			sessionID, test, execution, batch.id, actual, assignment.waitMS, outcome.status, outcome.waitMicros,
			run.Out.Time.Milliseconds(), waiter, target.timeouts == timeoutThreshold, target.noSignal == globalMaxUnmatched, assignment.neighbor, s.uniqueCovered, assignment.hint.side, assignment.hint.via, assignment.factor, assignment.original, assignment.score, assignment.firstTry, identity)
	}
	// Only returns from the current capacity participate in its streak.
	if batch.capacity == s.capacity {
		switch {
		case run.outcome != executionCompleted || !traceValid || actual != batch.capacity:
			s.fullHits = 0
		default:
			if hit {
				s.fullHits++
			}
			if !hit || s.fullHits == globalHitsToGrow {
				s.fullHits = 0
				s.capacity *= 2
				fmt.Printf("[GLOBAL_CAPACITY] session=%d test=%q batch_id=%d previous=%d capacity=%d\n",
					sessionID, test, batch.id, batch.capacity, s.capacity)
			}
		}
	}
	return newSites
}

func traceReady(trace string) bool {
	for line := range strings.SplitSeq(trace, "\n") {
		if strings.TrimSuffix(line, "\r") == aftergo.TraceReadyLine {
			return true
		}
	}
	return false
}

func (s *globalSearch) logSummary(sessionID uint32, test string) {
	s.logEntryStats(sessionID, test)
	s.filter.log(sessionID, test, "main")
	hits := 0
	for _, covered := range s.instances {
		if covered {
			hits++
		}
	}
	fmt.Printf("[GLOBAL_ENTRY_INSTANCES] session=%d test=%q phase=main distinct=%d covered=%d\n", sessionID, test, len(s.instances), hits)
	fmt.Printf("[GLOBAL_SUMMARY] session=%d test=%q witnesses=%d materialized=%d unique_covered=%d retired_same=%d retired_flipped=%d reduced_dispatched=%d reduced_covered=%d trace_missing=%d capacity=%d unresolved=%d\n",
		sessionID, test, len(s.traces), len(s.known), s.uniqueCovered, s.stableRetired,
		s.flippedRetired, s.reducedSent, s.reducedCovered, s.traceMissing, s.capacity, s.unresolved)
	logStats := func(dimension string, value int, stats globalStats) {
		if stats.dispatched > 0 {
			fmt.Printf("[GLOBAL_STATS] session=%d test=%q %s=%d dispatched=%d covered=%d timeout=%d no_signal=%d interrupted=%d pending=%d wait_us=%d\n",
				sessionID, test, dimension, value, stats.dispatched, stats.covered, stats.timeout, stats.noSignal,
				stats.interrupted, stats.dispatched-stats.covered-stats.timeout-stats.noSignal-stats.interrupted, stats.waitMicros)
		}
	}
	for level, stats := range s.waitStats {
		logStats("wait_ms", globalWaitMS[level], stats)
	}
	for _, size := range slices.Sorted(maps.Keys(s.batchStats)) {
		logStats("actual", size, *s.batchStats[size])
	}
}
