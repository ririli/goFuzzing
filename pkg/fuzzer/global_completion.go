package fuzzer

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"toolkit/internal/aftergo"
)

// globalCompletion owns the frozen main-search universe. A seen value is true
// only after the pair was included in a successfully started process.
type globalCompletion struct {
	filter            entryFilter
	timeoutPolicy     string
	graph             timeoutGraph
	timeoutPruned     int
	products          []instanceProduct
	queue             []instancePair
	seen              map[instancePair]bool
	groups            map[pairIDs]bool
	pool              []siteWitness
	mainInstances     int
	mainInstanceHits  int
	extraInstances    int
	extraInstanceHits int
	witnesses         map[[32]byte]bool // value is true for witnesses from the main search
	mainReason        string
	mainRuns          int32
	mainHits          int
	mainSent          int
	runs              int
	started           int
	hits              int
	timeouts          int
	unmatched         int
	interrupted       int
	elapsed           time.Duration
}

func freezeGlobalCompletion(search *globalSearch, started map[instancePair]bool, reason string, runs int32) *globalCompletion {
	c := &globalCompletion{
		filter: search.filter, timeoutPolicy: search.timeoutPolicy,
		groups: maps.Clone(search.groups), pool: search.pool, mainInstances: len(search.instances),
		seen: make(map[instancePair]bool, len(search.known)), witnesses: maps.Clone(search.traces),
		mainReason: reason, mainRuns: runs, mainHits: search.uniqueCovered, mainSent: len(started),
	}
	c.filter.Counts = maps.Clone(search.filter.Counts)
	c.filter.SameCounts = maps.Clone(search.filter.SameCounts)
	c.filter.SitePairs = maps.Clone(search.filter.SitePairs)
	c.filter.Rejected = maps.Clone(search.filter.Rejected)
	for _, hit := range search.instances {
		if hit {
			c.mainInstanceHits++
		}
	}
	if c.timeoutPolicy == "prune" {
		c.graph = search.graph
	}
	for pair := range search.known {
		sent := started[pair]
		if !sent {
			var ok bool
			pair, ok = c.eligible(context.Background(), pair)
			if !ok {
				continue
			}
		}
		c.seen[pair] = sent
		if !sent {
			c.queue = append(c.queue, pair)
		}
	}
	sortCoverageQueue(c.queue)
	// Overlap products only change ranking. Structural products already
	// enumerate all of their pairs, including those not yet materialized.
	c.products = append(c.products, search.products[structuralEntries]...)
	c.products = append(c.products, search.products[structuralAfterGo]...)
	return c
}

// Completion freezes direct observations with the main-search universe.
func (c *globalCompletion) eligible(ctx context.Context, p instancePair) (instancePair, bool) {
	if c.timeoutPolicy != "prune" || c.graph.hint(p).side == 0 {
		return p, true
	}
	var cursor instanceCursor
	if alt, ok := cursor.pick(ctx, c.pool, entryPairIDs(p.entryTarget()), p, &c.graph); ok {
		return alt, true
	}
	if ctx.Err() != nil {
		return instancePair{}, false
	}
	c.timeoutPruned++
	c.filter.reject(p.entryTarget())
	return instancePair{}, false
}

func sortCoverageQueue(queue []instancePair) {
	slices.SortFunc(queue, func(a, b instancePair) int {
		if order := strings.Compare(string(a.first.path), string(b.first.path)); order != 0 {
			return order
		}
		if order := cmp.Compare(a.first.seq, b.first.seq); order != 0 {
			return order
		}
		if order := cmp.Compare(a.first.site, b.first.site); order != 0 {
			return order
		}
		return strings.Compare(string(a.second.path), string(b.second.path))
	})
}

func (c *globalCompletion) exhausted() bool {
	return len(c.queue) == 0 && len(c.products) == 0
}

func (c *globalCompletion) next(ctx context.Context) (instancePair, bool) {
	for len(c.products) > 0 && ctx.Err() == nil {
		before := c.products[0]
		pair, ok := c.products[0].next()
		if !ok {
			c.products[0] = instanceProduct{}
			c.products = c.products[1:]
			continue
		}
		if pair.first.seq == 0 {
			ids := entryPairIDs(pair.entryTarget())
			if c.groups[ids] {
				continue
			}
			if before.witness != 0 {
				var cursor instanceCursor
				pair, ok = cursor.first(ctx, c.pool, before.witness, ids)
				if ctx.Err() != nil {
					c.products[0] = before
					return instancePair{}, false
				}
				if !ok {
					continue
				}
			}
			if !pair.valid() {
				continue
			}
			if c.filter.skip(pair) {
				c.groups[ids] = true
				continue
			}
			pair, ok = c.eligible(ctx, pair)
			if ctx.Err() != nil {
				c.products[0] = before
				return instancePair{}, false
			}
			c.groups[ids] = true
			if !ok {
				continue
			}
		} else if _, seen := c.seen[pair]; seen || !pair.valid() {
			continue
		}
		c.seen[pair] = false
		return pair, true
	}
	return instancePair{}, false
}

func (c *globalCompletion) dispatch(ctx context.Context) ([]instancePair, *PairInput) {
	input := &PairInput{Batch: aftergo.Batch{Global: true}}
	var graph instanceBatchGraph
	var selected []instancePair
	accept := func(pair instancePair) bool {
		if !graph.add(pair) {
			return false
		}
		selected = append(selected, pair)
		if pair.first.seq == 0 {
			input.Entries = append(input.Entries, pair.entryTarget())
			input.EntryWaitMS = append(input.EntryWaitMS, 10)
		} else {
			input.Spawns = append(input.Spawns, pair.afterTarget())
			input.SpawnWaitMS = append(input.SpawnWaitMS, 10)
		}
		return true
	}
	deferred := c.queue[:0]
	for i, pair := range c.queue {
		if len(selected) == globalMaxBatch || ctx.Err() != nil {
			deferred = append(deferred, c.queue[i:]...)
			break
		}
		if !accept(pair) {
			deferred = append(deferred, pair)
		}
	}
	clear(c.queue[len(deferred):])
	c.queue = deferred
	for len(selected) < globalMaxBatch {
		pair, ok := c.next(ctx)
		if !ok {
			break
		}
		if !accept(pair) {
			c.queue = append(c.queue, pair)
		}
	}
	if len(selected) == 0 {
		return nil, nil
	}
	return selected, input
}

func (c *globalCompletion) record(run RunContext) {
	c.runs++
	if !run.Out.started {
		c.queue = append(c.queue, run.completionPairs...)
		return
	}
	for _, pair := range run.completionPairs {
		c.seen[pair] = true
		c.started++
		if pair.first.seq == 0 {
			c.extraInstances++
		}
	}
	record := func(status string) {
		switch status {
		case aftergo.Covered:
			c.hits++
		case aftergo.Timeout:
			c.timeouts++
		case aftergo.Unmatched:
			c.unmatched++
		default:
			c.interrupted++
		}
	}
	for _, event := range run.entryResults {
		if event.Status == aftergo.Covered {
			c.extraInstanceHits++
		}
		record(event.Status)
	}
	for _, event := range run.spawnResults {
		record(event.Status)
	}
}

func (c *globalCompletion) logSummary(sessionID uint32, test, status, reason string) {
	c.filter.log(sessionID, test, "cumulative")
	fmt.Printf("[GLOBAL_ENTRY_INSTANCES] session=%d test=%q phase=cumulative distinct=%d covered=%d\n", sessionID, test, c.mainInstances+c.extraInstances, c.mainInstanceHits+c.extraInstanceHits)
	lateWitnesses := 0
	for _, main := range c.witnesses {
		if !main {
			lateWitnesses++
		}
	}
	fmt.Printf("[GLOBAL_COMPLETION] session=%d test=%q status=%s reason=%s main_stop=%s main_executions=%d main_unique_hits=%d main_first_dispatches=%d extra_executions=%d extra_first_dispatches=%d extra_unique_hits=%d extra_timeouts=%d extra_unmatched=%d extra_interrupted=%d extra_elapsed_ms=%d known_candidates=%d known_remaining=%d enumeration_complete=%t new_witnesses=%d timeout_pruned=%d\n",
		sessionID, test, status, reason, c.mainReason, c.mainRuns, c.mainHits, c.mainSent, c.runs, c.started,
		c.hits, c.timeouts, c.unmatched, c.interrupted, c.elapsed.Milliseconds(),
		c.mainSent+c.started+len(c.queue), len(c.queue), len(c.products) == 0, lateWitnesses, c.timeoutPruned)
}
