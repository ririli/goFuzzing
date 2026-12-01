package fuzzer

import (
	"context"
	"encoding/binary"
	"fmt"
	"sync"

	"toolkit/internal/aftergo"
)

type spawnPairKey struct {
	owner, afterSite, childSite uint64
	earlier                     bool
}

func (k spawnPairKey) String() string {
	return fmt.Sprintf("%d/%d/%d/%t", k.owner, k.afterSite, k.childSite, k.earlier)
}

func spawnKey(t aftergo.Target) spawnPairKey {
	return spawnPairKey{t.Owner, t.AfterSite, t.ChildSite, t.ChildSeq < t.AfterSeq}
}

type spawnTraceKey struct {
	owner uint64
	path  aftergo.Path
	sites string
}

type spawnSequence struct {
	sites     []uint64
	positions map[uint64][]int
	ownerPath aftergo.Path
}

type spawnAttempt struct {
	tries, timeouts, misses int
	covered                 bool
}

type spawnCandidate struct {
	key       spawnPairKey
	sequences []*spawnSequence
	attempts  map[aftergo.Target]spawnAttempt
	dispatch  int
	boost     bool
}

// The pool counts static relationships. Each sequence is stored once and
// selector combinations within it are enumerated only when dispatching.
type spawnCorpus struct {
	sessionWork
	mu      sync.RWMutex
	traces  map[spawnTraceKey]struct{}
	all     map[spawnPairKey]*spawnCandidate
	pending map[string]*spawnCandidate
}

func newSpawnCorpus(ctx context.Context) *spawnCorpus {
	return &spawnCorpus{
		sessionWork: sessionWork{ctx: ctx},
		traces:      make(map[spawnTraceKey]struct{}),
		all:         make(map[spawnPairKey]*spawnCandidate),
		pending:     make(map[string]*spawnCandidate),
	}
}

func (p *spawnCorpus) addTrace(trace aftergo.Trace) {
	if trace.Instance <= 0 || len(trace.Sites) == 0 || !p.lock(&p.mu) {
		return
	}
	defer p.mu.Unlock()
	encoded := make([]byte, 0, 8*len(trace.Sites))
	for _, site := range trace.Sites {
		if p.canceled() || site == 0 {
			return
		}
		encoded = binary.LittleEndian.AppendUint64(encoded, site)
	}
	ownerPath := trace.Path
	if ownerPath != "" && (!ownerPath.Valid() || ownerPath.Site() != trace.Owner) {
		return
	}
	key := spawnTraceKey{trace.Owner, ownerPath, string(encoded)}
	if _, seen := p.traces[key]; seen {
		return
	}
	sequence := &spawnSequence{sites: trace.Sites, positions: make(map[uint64][]int), ownerPath: ownerPath}
	// Keep first occurrence order so dispatches see a consistent pool for
	// identical observations, including when the run contains a loop.
	var sites []uint64
	for index, site := range trace.Sites {
		if p.canceled() {
			return
		}
		if len(sequence.positions[site]) == 0 {
			sites = append(sites, site)
		}
		sequence.positions[site] = append(sequence.positions[site], index+1)
	}
	for _, afterSite := range sites {
		if p.canceled() {
			return
		}
		p.addCandidate(spawnPairKey{trace.Owner, afterSite, afterSite, false}, sequence)
		afterPositions := sequence.positions[afterSite]
		lastAfter := afterPositions[len(afterPositions)-1]
		for _, childSite := range sites {
			if p.canceled() {
				return
			}
			if sequence.positions[childSite][0] < lastAfter {
				p.addCandidate(spawnPairKey{trace.Owner, afterSite, childSite, true}, sequence)
			}
		}
	}
	p.traces[key] = struct{}{}
}

func (p *spawnCorpus) addCandidate(key spawnPairKey, sequence *spawnSequence) {
	candidate := p.all[key]
	if candidate == nil {
		candidate = &spawnCandidate{key: key, attempts: make(map[aftergo.Target]spawnAttempt)}
		p.all[key] = candidate
	}
	candidate.sequences = append(candidate.sequences, sequence)
	p.pending[key.String()] = candidate
}

func (p *spawnCorpus) count() int {
	if !p.rlock(&p.mu) {
		return 0
	}
	defer p.mu.RUnlock()
	return len(p.all)
}

func (p *spawnCorpus) get() *aftergo.Target {
	if !p.lock(&p.mu) {
		return nil
	}
	defer p.mu.Unlock()
	for len(p.pending) > 0 {
		selected, ok := selectPairs(&p.sessionWork, p.pending, 1, func(key string) float64 {
			candidate := p.pending[key]
			score := -float64(candidate.dispatch) * 0.25
			if candidate.boost {
				score += 1
			}
			return score
		})
		if !ok || len(selected) == 0 {
			return nil
		}
		candidate := selected[0].pair
		target, ok := p.chooseSelector(candidate)
		if p.canceled() {
			return nil
		}
		if !ok {
			delete(p.pending, selected[0].key)
			continue
		}
		attempt := candidate.attempts[target]
		attempt.tries++
		candidate.attempts[target] = attempt
		candidate.dispatch++
		candidate.boost = false
		return &target
	}
	return nil
}

func (p *spawnCorpus) chooseSelector(candidate *spawnCandidate) (aftergo.Target, bool) {
	key := candidate.key
	var best aftergo.Target
	var bestCost int
	for _, sequence := range candidate.sequences {
		for _, afterSeq := range sequence.positions[key.afterSite] {
			if p.canceled() {
				return aftergo.Target{}, false
			}
			children := sequence.positions[key.childSite]
			if !key.earlier {
				children = []int{afterSeq}
			}
			for _, childSeq := range children {
				if p.canceled() {
					return aftergo.Target{}, false
				}
				if key.earlier && childSeq >= afterSeq {
					break
				}
				target := aftergo.Target{Owner: key.owner, OwnerPath: sequence.ownerPath, ChildSite: key.childSite, ChildSeq: childSeq,
					AfterSite: key.afterSite, AfterSeq: afterSeq}
				attempt := candidate.attempts[target]
				if attempt.covered {
					continue
				}
				if attempt.tries == 0 {
					return target, true
				}
				cost := attempt.tries + 8*attempt.timeouts + attempt.misses
				if best.AfterSeq == 0 || cost < bestCost {
					best, bestCost = target, cost
				}
			}
		}
	}
	return best, best.AfterSeq > 0
}

func (p *spawnCorpus) apply(target aftergo.Target, status string) bool {
	if !p.lock(&p.mu) {
		return false
	}
	defer p.mu.Unlock()
	candidate := p.all[spawnKey(target)]
	if candidate == nil {
		return false
	}
	attempt := candidate.attempts[target]
	if attempt.tries == 0 || attempt.covered {
		return false
	}
	switch status {
	case aftergo.Covered:
		attempt.covered = true
		p.boostNeighbors(candidate, target)
	case aftergo.Timeout:
		attempt.timeouts++
	case aftergo.Unmatched:
		attempt.misses++
	}
	candidate.attempts[target] = attempt
	return attempt.covered
}

func (p *spawnCorpus) boostNeighbors(candidate *spawnCandidate, target aftergo.Target) {
	for _, sequence := range candidate.sequences {
		if p.canceled() {
			return
		}
		if sequence.ownerPath != target.OwnerPath || len(sequence.sites) < target.AfterSeq ||
			sequence.sites[target.ChildSeq-1] != target.ChildSite ||
			sequence.sites[target.AfterSeq-1] != target.AfterSite {
			continue
		}
		for index, site := range sequence.sites {
			if p.canceled() {
				return
			}
			seq := index + 1
			if seq <= target.AfterSeq {
				p.all[spawnPairKey{target.Owner, target.AfterSite, site, seq < target.AfterSeq}].boost = true
			}
			if seq > target.AfterSeq {
				p.all[spawnPairKey{target.Owner, site, target.ChildSite, true}].boost = true
			}
		}
	}
}
