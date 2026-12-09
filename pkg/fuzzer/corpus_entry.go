package fuzzer

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"toolkit/internal/aftergo"
	"toolkit/internal/inference"
	"toolkit/pkg/feedback"
)

type entryWitness struct {
	left, right []aftergo.Path
	i, j        int
}

type entryGroup struct {
	ids        pairIDs
	confidence float64
	witnesses  []entryWitness
	exact      []aftergo.EntryTarget
	hasExact   bool
	seeded     bool
	next       int
	dispatches uint64
	ready      aftergo.EntryTarget
	retries    map[aftergo.EntryTarget]struct{}
}

type entryAttempt struct {
	count, timeouts int
	inFlight        bool
}

type entryCorpus struct {
	sessionWork
	mu         sync.RWMutex
	reduce     bool
	logPruned  bool
	pruned     atomic.Uint64
	seenGroups atomic.Uint64
	coverage   *pairCoverage
	seen       map[string]struct{}
	bySite     map[uint64][]map[uint64][]aftergo.Path
	groups     map[uint64]map[uint64]*entryGroup // sorted first GID -> second GID -> group
	pending    map[string]*entryGroup
	tried      map[aftergo.EntryTarget]entryAttempt
}

func newEntryCorpus(ctx context.Context, reduce bool) *entryCorpus {
	return &entryCorpus{
		sessionWork: sessionWork{ctx: ctx}, reduce: reduce,
		seen: make(map[string]struct{}), bySite: make(map[uint64][]map[uint64][]aftergo.Path),
		groups: make(map[uint64]map[uint64]*entryGroup), pending: make(map[string]*entryGroup),
		tried: make(map[aftergo.EntryTarget]entryAttempt),
	}
}

// All paths in a witness come from the same observed execution.
func (p *entryCorpus) addTrace(tree instanceTree) bool {
	paths := tree.edges
	if len(paths) < 2 || p.canceled() {
		return false
	}
	ordered := make([]string, 0, len(paths))
	for path := range paths {
		ordered = append(ordered, string(path))
	}
	if !p.sort(ordered, func(i, j int) bool { return ordered[i] < ordered[j] }) || !p.lock(&p.mu) {
		return false
	}
	defer p.mu.Unlock()
	key := strings.Join(ordered, ",")
	if _, seen := p.seen[key]; seen {
		return false
	}
	p.seen[key] = struct{}{}
	sites := make(map[uint64][]aftergo.Path)
	for _, path := range ordered {
		site := paths[aftergo.Path(path)].Site
		sites[site] = append(sites[site], aftergo.Path(path))
	}
	changed := false
	for site, instances := range sites {
		if p.canceled() {
			return false
		}
		if len(instances) > 1 {
			p.addGroupLocked(unorderedPairIDs(site, site), 0.5)
		}
		p.bySite[site] = append(p.bySite[site], sites)
		for _, group := range p.groups[site] {
			if group.seeded && p.addWitness(group, sites) {
				changed = true
			}
		}
	}
	return changed
}

func (p *entryCorpus) addWitness(group *entryGroup, sites map[uint64][]aftergo.Path) bool {
	if !group.addWitness(sites) {
		return false
	}
	if p.coverage != nil && group.ids.first == group.ids.second {
		paths := sites[group.ids.first]
		// Sorted same-site paths admit a pair unless they form one ancestor
		// chain with direct-lineage reduction enabled.
		for i := 1; i < len(paths); i++ {
			if !p.reduce || !paths[i-1].AncestorOf(paths[i]) {
				p.coverage.generateSite(group.ids, pairOrigin{anchor: anchorStructure})
				break
			}
		}
	}
	if len(group.witnesses) == 1 && !group.hasExact {
		p.seenGroups.Add(1)
	}
	p.pending[pairSignalKey(group.ids.first, group.ids.second)] = group
	return true
}

func (g *entryGroup) addWitness(sites map[uint64][]aftergo.Path) bool {
	left, right := sites[g.ids.first], sites[g.ids.second]
	if len(left) == 0 || len(right) == 0 || g.ids.first == g.ids.second && len(left) < 2 {
		return false
	}
	witness := entryWitness{left: left, right: right}
	if g.ids.first == g.ids.second {
		witness.j = 1
	}
	g.witnesses = append(g.witnesses, witness)
	return true
}

func (p *entryCorpus) addGroup(ids pairIDs, confidence float64) {
	if !p.lock(&p.mu) {
		return
	}
	defer p.mu.Unlock()
	p.addGroupLocked(ids, confidence)
}

func (p *entryCorpus) addGroupLocked(ids pairIDs, confidence float64) {
	group := p.group(ids, confidence)
	if group.seeded {
		return
	}
	group.seeded = true
	for _, sites := range p.bySite[ids.first] {
		if p.canceled() {
			return
		}
		p.addWitness(group, sites)
	}
}

func (p *entryCorpus) group(ids pairIDs, confidence float64) *entryGroup {
	groups := p.groups[ids.first]
	if groups == nil {
		groups = make(map[uint64]*entryGroup)
		p.groups[ids.first] = groups
	}
	if group := groups[ids.second]; group != nil {
		group.confidence = max(group.confidence, confidence)
		return group
	}
	group := &entryGroup{ids: ids, confidence: confidence}
	groups[ids.second] = group
	return group
}

func (p *entryCorpus) addTarget(target aftergo.EntryTarget, confidence float64, rule inference.Rule) {
	if !target.Valid() || !p.lock(&p.mu) {
		return
	}
	defer p.mu.Unlock()
	_, seen := p.tried[target]
	if p.reduce && target.AncestorPair() {
		if !seen {
			p.prune(target)
		}
		return
	}
	p.coverage.generateSite(entryPairIDs(target), pairOrigin{rule, anchorRendezvous})
	if seen {
		return
	}
	ids := unorderedPairIDs(target.Left.Site(), target.Right.Site())
	group := p.group(ids, confidence)
	if !group.hasExact && len(group.witnesses) == 0 {
		p.seenGroups.Add(1)
	}
	group.hasExact = true
	group.exact = append(group.exact, target)
	p.tried[target] = entryAttempt{}
	p.pending[pairSignalKey(ids.first, ids.second)] = group
}

func (p *entryCorpus) prune(target aftergo.EntryTarget) bool {
	if !p.reduce || !target.AncestorPair() {
		return false
	}
	p.tried[target] = entryAttempt{}
	p.pruned.Add(1)
	if p.logPruned {
		fmt.Printf("[ENTRY_PRUNED] reason=ancestor input=%s\n", target)
	}
	return true
}

func (p *entryCorpus) count() int {
	return int(p.seenGroups.Load())
}

func (p *entryCorpus) legacyPairs(pairs map[string]*feedback.GortPairInfo) map[string]*feedback.GortPairInfo {
	if !p.rlock(&p.mu) {
		return nil
	}
	defer p.mu.RUnlock()
	return p.legacyPairsLocked(pairs)
}

func (p *entryCorpus) legacyPairsLocked(pairs map[string]*feedback.GortPairInfo) map[string]*feedback.GortPairInfo {
	if len(p.seen) == 0 {
		return pairs
	}
	legacy := make(map[string]*feedback.GortPairInfo)
	for key, pair := range pairs {
		if p.canceled() {
			return nil
		}
		ids := unorderedPairIDs(pair.Gid1, pair.Gid2)
		group := p.groups[ids.first][ids.second]
		if group == nil || len(group.witnesses) == 0 && !group.hasExact {
			legacy[key] = pair
		}
	}
	return legacy
}

func (p *entryCorpus) get() *aftergo.EntryTarget {
	if !p.lock(&p.mu) {
		return nil
	}
	defer p.mu.Unlock()
	for len(p.pending) > 0 {
		selected, ok := selectPairs(&p.sessionWork, p.pending, 1, func(key string) float64 {
			group := p.pending[key]
			return p.groupWeight(group)
		})
		if !ok || len(selected) == 0 {
			return nil
		}
		group := selected[0].pair
		target := p.peek(group)
		if p.canceled() {
			return nil
		}
		if target == (aftergo.EntryTarget{}) {
			delete(p.pending, selected[0].key)
			continue
		}
		p.dispatch(group)
		return &target
	}
	return nil
}

// Cache the next selector while it competes for a batch slot.
func (p *entryCorpus) peek(group *entryGroup) aftergo.EntryTarget {
	if group.ready == (aftergo.EntryTarget{}) {
		group.ready = p.nextTarget(group)
	}
	return group.ready
}

func (p *entryCorpus) groupWeight(group *entryGroup) float64 {
	attempt := p.tried[group.ready]
	return gortPairWeight(group.confidence, group.dispatches, attempt.timeouts)
}

func (p *entryCorpus) dispatch(group *entryGroup) {
	target := group.ready
	group.ready = aftergo.EntryTarget{}
	group.dispatches++
	attempt := p.tried[target]
	attempt.count++
	attempt.inFlight = true
	p.tried[target] = attempt
}

func (p *entryCorpus) nextTarget(group *entryGroup) aftergo.EntryTarget {
	if len(group.exact) > 0 {
		target := group.exact[0]
		group.exact[0] = aftergo.EntryTarget{}
		group.exact = group.exact[1:]
		return target
	}
	for group.next < len(group.witnesses) {
		if p.canceled() {
			return aftergo.EntryTarget{}
		}
		w := &group.witnesses[group.next]
		if w.i == len(w.left) {
			group.next++
			continue
		}
		if w.j >= len(w.right) {
			w.i++
			w.j = 0
			if group.ids.first == group.ids.second {
				w.j = w.i + 1
			}
			continue
		}
		target := aftergo.NewEntryTarget(w.left[w.i], w.right[w.j])
		w.j++
		if _, seen := p.tried[target]; seen || p.prune(target) {
			continue
		}
		return target
	}
	var best aftergo.EntryTarget
	var bestWeight float64
	for target := range group.retries {
		if p.canceled() {
			return aftergo.EntryTarget{}
		}
		attempt := p.tried[target]
		weight := gortPairWeight(group.confidence, uint64(attempt.count), attempt.timeouts)
		if !attempt.inFlight && (best.Left == "" || weight > bestWeight || weight == bestWeight &&
			(target.Left < best.Left || target.Left == best.Left && target.Right < best.Right)) {
			best, bestWeight = target, weight
		}
	}
	return best
}

func (p *entryCorpus) apply(target aftergo.EntryTarget, status string, learn bool) bool {
	if !p.lock(&p.mu) {
		return false
	}
	defer p.mu.Unlock()
	attempt, ok := p.tried[target]
	if !ok || !attempt.inFlight {
		return false
	}
	attempt.inFlight = false
	if !learn {
		status = ""
	}
	if status == aftergo.Timeout {
		attempt.timeouts++
	}
	p.tried[target] = attempt
	ids := unorderedPairIDs(target.Left.Site(), target.Right.Site())
	group := p.groups[ids.first][ids.second]
	delete(group.retries, target)
	if status != aftergo.Covered && attempt.count < gortMaxTimeouts {
		if group.retries == nil {
			group.retries = make(map[aftergo.EntryTarget]struct{})
		}
		group.retries[target] = struct{}{}
		p.pending[pairSignalKey(ids.first, ids.second)] = group
	}
	return status == aftergo.Covered
}
