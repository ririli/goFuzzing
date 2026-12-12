package fuzzer

import (
	"context"
	"fmt"
	"math"
	"strings"

	"toolkit/internal/aftergo"
	"toolkit/pkg/feedback"
)

const (
	globalMaxBatch = 64
	globalFrontier = 2 * globalMaxBatch
)

type waitingSide uint8

const (
	firstSide waitingSide = iota + 1
	secondSide
)

type globalCandidate struct {
	pair            instancePair
	lane            globalLane
	order           uint64
	attempts        int
	timeouts        int
	noSignal        int
	waiter          waitingSide
	stableDirection bool
}

type globalAssignment struct {
	target   *globalCandidate
	waitMS   int
	neighbor float64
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
	traces          map[[32]byte]bool
	hookNeighbors   map[[2]instancePoint]bool
	overlapEvidence map[overlapEvidenceKey]bool
	overlaps        map[pairIDs][]overlapWitness
	products        [globalLaneCount][]instanceProduct
	untried         [globalLaneCount]int
	known           map[instancePair]bool
	pending         map[*globalCandidate]bool
	retired         []*globalCandidate
	inFlight        map[uint64]*globalBatch
	capacity        int
	nextBatch       uint64
	slots           uint64
	exploreAfterGo  bool
	uniqueCovered   int
	stableRetired   int
	flippedRetired  int
	reducedSent     int
	reducedCovered  int
	traceMissing    int
	waitStats       [5]globalStats
	batchStats      [globalMaxBatch + 1]globalStats
}

func newGlobalSearch(ctx context.Context) *globalSearch {
	return &globalSearch{
		sessionWork: sessionWork{ctx: ctx}, capacity: 1,
		traces: make(map[[32]byte]bool), hookNeighbors: make(map[[2]instancePoint]bool),
		overlapEvidence: make(map[overlapEvidenceKey]bool), overlaps: make(map[pairIDs][]overlapWitness),
		known: make(map[instancePair]bool), pending: make(map[*globalCandidate]bool),
		inFlight: make(map[uint64]*globalBatch),
	}
}

func (s *globalSearch) refill(lane globalLane) {
	for s.untried[lane] < globalFrontier && s.nextCandidate(lane) != nil {
	}
}

func (s *globalSearch) nextCandidate(lane globalLane) *globalCandidate {
	for len(s.products[lane]) > 0 && !s.canceled() {
		product := &s.products[lane][0]
		pair, ok := product.next()
		if !ok {
			*product = instanceProduct{}
			s.products[lane] = s.products[lane][1:]
			continue
		}
		if s.known[pair] || !pair.valid() {
			continue
		}
		target := &globalCandidate{pair: pair, lane: lane, order: uint64(len(s.known))}
		s.known[pair] = true
		s.pending[target] = true
		s.untried[lane]++
		s.coverage.generateGlobal(pair)
		return target
	}
	return nil
}

type rankedGlobalCandidate struct {
	target   *globalCandidate
	score    float64
	neighbor float64
}

func (s *globalSearch) rank(target *globalCandidate) rankedGlobalCandidate {
	neighbor := s.neighborWeight(target.pair)
	score := s.prior(target.pair) * math.Pow(0.8, float64(target.timeouts)) *
		math.Pow(0.9, float64(target.noSignal)) * neighbor
	return rankedGlobalCandidate{target, score, neighbor}
}

func (r rankedGlobalCandidate) outranks(other rankedGlobalCandidate) bool {
	return other.target == nil || r.score > other.score ||
		r.score == other.score && r.target.order < other.target.order
}

func (s *globalSearch) choose(ranked *[]rankedGlobalCandidate, graph *instanceBatchGraph, firstTry, preferredKind bool) rankedGlobalCandidate {
	var best rankedGlobalCandidate
	consider := func(item rankedGlobalCandidate) {
		target := item.target
		if s.pending[target] && (!firstTry || target.attempts == 0) &&
			(!preferredKind || (target.pair.first.seq != 0) == s.exploreAfterGo) &&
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
		if preferredKind && (lane == structuralAfterGo) != s.exploreAfterGo {
			continue
		}
		upper := 1.0
		if lane == overlapEntries {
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
		explore := s.rng == nil && s.slots%4 == 3
		var item rankedGlobalCandidate
		if explore {
			item = s.choose(&ranked, &graph, true, true)
			if item.target == nil {
				item = s.choose(&ranked, &graph, true, false)
			}
		}
		if item.target == nil {
			item = s.choose(&ranked, &graph, false, false)
		}
		if item.target == nil || s.canceled() {
			break
		}
		graph.add(item.target.pair)
		if explore {
			s.exploreAfterGo = !s.exploreAfterGo
		}
		target := item.target
		waitMS := 10 << target.timeouts
		delete(s.pending, target)
		if target.attempts == 0 {
			s.untried[target.lane]--
		}
		target.attempts++
		batch.assignments = append(batch.assignments, globalAssignment{target: target, waitMS: waitMS, neighbor: item.neighbor})
		s.waitStats[target.timeouts].dispatched++
		if item.neighbor < 1 {
			s.reducedSent++
		}
		if target.pair.first.seq == 0 {
			input.Entries = append(input.Entries, target.pair.entryTarget())
			input.EntryWaitMS = append(input.EntryWaitMS, waitMS)
		} else {
			input.Spawns = append(input.Spawns, target.pair.afterTarget())
			input.SpawnWaitMS = append(input.SpawnWaitMS, waitMS)
		}
		s.slots++
	}
	actual := len(batch.assignments)
	if actual == 0 {
		return nil, nil
	}
	s.nextBatch = batch.id
	s.inFlight[batch.id] = batch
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
		side := secondSide
		if event.LeftInstance > 0 {
			side = firstSide
		}
		entries[event.Target] = globalFeedback{event.Status, side, event.WaitMicros}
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
		if outcome.status != aftergo.Covered && outcome.status != aftergo.Timeout {
			outcome.status = aftergo.Interrupted
			if run.outcome == executionCompleted {
				outcome.status = aftergo.Unmatched
			}
		}
		s.waitStats[target.timeouts].record(outcome.status, outcome.waitMicros)
		s.batchStats[actual].record(outcome.status, outcome.waitMicros)
		switch outcome.status {
		case aftergo.Covered:
			hit = true
			s.uniqueCovered++
			if assignment.neighbor < 1 {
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
			target.timeouts++
			if target.timeouts == len(s.waitStats) {
				target.stableDirection = target.waiter == outcome.waiter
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
		}
		if outcome.status != aftergo.Covered && target.timeouts < len(s.waitStats) {
			s.pending[target] = true
		}
		waiter := waitingSide(0)
		if outcome.status == aftergo.Timeout {
			waiter = outcome.waiter
		}
		fmt.Printf("[GLOBAL_TARGET] session=%d test=%q execution=%d batch_id=%d actual=%d wait_ms=%d status=%s wait_us=%d process_ms=%d waiter=%d retired=%t neighbor=%.2f unique_covered=%d input=%s\n",
			sessionID, test, execution, batch.id, actual, assignment.waitMS, outcome.status, outcome.waitMicros,
			run.Out.Time.Milliseconds(), waiter, target.timeouts == len(s.waitStats), assignment.neighbor, s.uniqueCovered, identity)
	}
	if !hit && run.outcome == executionCompleted && traceValid && actual == batch.capacity && batch.capacity == s.capacity && s.capacity < globalMaxBatch {
		s.capacity *= 2
		fmt.Printf("[GLOBAL_CAPACITY] session=%d test=%q batch_id=%d previous=%d capacity=%d\n",
			sessionID, test, batch.id, batch.capacity, s.capacity)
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
	fmt.Printf("[GLOBAL_SUMMARY] session=%d test=%q witnesses=%d materialized=%d unique_covered=%d retired_same=%d retired_flipped=%d reduced_dispatched=%d reduced_covered=%d trace_missing=%d capacity=%d\n",
		sessionID, test, len(s.traces), len(s.known), s.uniqueCovered, s.stableRetired,
		s.flippedRetired, s.reducedSent, s.reducedCovered, s.traceMissing, s.capacity)
	logStats := func(dimension string, value int, stats globalStats) {
		if stats.dispatched > 0 {
			fmt.Printf("[GLOBAL_STATS] session=%d test=%q %s=%d dispatched=%d covered=%d timeout=%d no_signal=%d interrupted=%d pending=%d wait_us=%d\n",
				sessionID, test, dimension, value, stats.dispatched, stats.covered, stats.timeout, stats.noSignal,
				stats.interrupted, stats.dispatched-stats.covered-stats.timeout-stats.noSignal-stats.interrupted, stats.waitMicros)
		}
	}
	for level, stats := range s.waitStats {
		logStats("wait_ms", 10<<level, stats)
	}
	for size, stats := range s.batchStats {
		logStats("actual", size, stats)
	}
}
