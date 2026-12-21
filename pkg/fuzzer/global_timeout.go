package fuzzer

import (
	"fmt"
	"math"
	"slices"
	"time"

	"toolkit/internal/aftergo"
)

const (
	timeoutThreshold = len(globalWaitMS)
	transitiveWeight = 0.85
	maxGlobalTimeout = 600 // seconds, including cold start
)

// globalExecutionTimeout consumes completed pre-execution durations. Use
// nearest-rank P95 and round the resulting process limit up to whole seconds.
func globalExecutionTimeout(samples []time.Duration) int {
	n := len(samples)
	if n == 0 {
		return maxGlobalTimeout
	}
	slices.Sort(samples)
	median := (samples[(n-1)/2].Seconds() + samples[n/2].Seconds()) / 2
	p95 := samples[(95*n-1)/100].Seconds()
	return min(maxGlobalTimeout, max(30, int(math.Ceil(max(3*median, 1.5*p95)))))
}

// Only direct entry observations enter this graph. Paths encode the full
// instancePoint for an entry (site and seq fields of the point are zero).
type directionEvidence struct {
	Left, Right int
	Covered     bool
}
type adjacency map[aftergo.Path]map[aftergo.Path]bool
type timeoutGraph struct {
	Evidence map[aftergo.EntryTarget]directionEvidence
	Out, In  adjacency
}

func (a adjacency) set(x, y aftergo.Path, enabled bool) {
	if !enabled {
		delete(a[x], y)
		return
	}
	if a[x] == nil {
		a[x] = make(map[aftergo.Path]bool)
	}
	a[x][y] = true
}

func entryFeedback(e aftergo.EntryEvent) (aftergo.EntryTarget, globalFeedback) {
	key := aftergo.NewEntryTarget(e.Target.Left, e.Target.Right)
	f := globalFeedback{status: e.Status, waitMicros: e.WaitMicros}
	if e.Status == aftergo.Timeout && (e.LeftInstance > 0) != (e.RightInstance > 0) {
		f.waiter = firstSide
		if (e.LeftInstance > 0) != (key.Left == e.Target.Left) {
			f.waiter = secondSide
		}
	}
	return key, f
}

func (g *timeoutGraph) observe(key aftergo.EntryTarget, f globalFeedback) {
	if f.status != aftergo.Covered && (f.status != aftergo.Timeout || f.waiter == 0) {
		return
	}
	if g.Evidence == nil {
		g.Evidence = make(map[aftergo.EntryTarget]directionEvidence)
		g.Out, g.In = make(adjacency), make(adjacency)
	}
	e := g.Evidence[key]
	switch {
	case f.status == aftergo.Covered:
		e.Covered = true
	case f.waiter == firstSide:
		e.Left++
	case f.waiter == secondSide:
		e.Right++
	}
	g.Evidence[key] = e
	set := func(x, y aftergo.Path, count, reverse int) {
		enabled := count >= timeoutThreshold && reverse == 0 && !e.Covered
		g.Out.set(x, y, enabled)
		g.In.set(y, x, enabled)
	}
	set(key.Left, key.Right, e.Left, e.Right)
	set(key.Right, key.Left, e.Right, e.Left)
}

// Pick a reproducible witness even when several paths imply the same hint.
func (g *timeoutGraph) via(x, y aftergo.Path) aftergo.Path {
	a, b := g.Out[x], g.In[y]
	if len(a) > len(b) {
		a, b = b, a
	}
	var via aftergo.Path
	for m := range a {
		if m != x && m != y && b[m] && (via == "" || m < via) {
			via = m
		}
	}
	return via
}

type timeoutHint struct {
	side waitingSide
	via  aftergo.Path
}

func (g *timeoutGraph) hint(p instancePair) timeoutHint {
	if p.first.seq != 0 || p.second.seq != 0 || p.first.path == p.second.path || len(g.Out) == 0 {
		return timeoutHint{}
	}
	key := p.entryTarget()
	e := g.Evidence[key]
	if e.Covered {
		return timeoutHint{}
	}
	forward, reverse := g.via(key.Left, key.Right), g.via(key.Right, key.Left)
	switch {
	case forward != "" && reverse == "" && e.Right == 0:
		return timeoutHint{firstSide, forward}
	case reverse != "" && forward == "" && e.Left == 0:
		return timeoutHint{secondSide, reverse}
	}
	return timeoutHint{}
}

type timeoutStats struct {
	hits, changed, pruned, reducedCovered, counterexamples int
	entryFirst, entryCovered                               int
	waitMicros                                             int64
}

func (s *globalSearch) logEntryStats(id uint32, test string) {
	var untried, missed int
	for t := range s.pending {
		if t.pair.first.seq == 0 && t.attempts == 0 {
			untried++
			if t.hinted {
				missed++
			}
		}
	}
	v := s.timeoutStats
	fmt.Printf("[GLOBAL_ENTRY] session=%d test=%q policy=%s first_attempts=%d materialized_untried=%d covered=%d wait_us=%d transitive_hits=%d score_changed=%d ever_pruned=%d reduced_covered=%d counterexamples=%d hinted_untried=%d\n", id, test, s.timeoutPolicy, v.entryFirst, untried, v.entryCovered, v.waitMicros, v.hits, v.changed, v.pruned, v.reducedCovered, v.counterexamples, missed)
}
