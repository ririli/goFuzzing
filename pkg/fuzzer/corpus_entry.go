package fuzzer

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"toolkit/internal/aftergo"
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
	next       int
	dispatches int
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

// addTrace validates parent links inside one execution. Exact targets are
// drawn from a single witness so unrelated executions cannot supply its sides.
func (p *entryCorpus) addTrace(edges []aftergo.EntryEdge) bool {
	if len(edges) == 0 || p.canceled() {
		return false
	}
	byInstance := make(map[int]aftergo.EntryEdge, len(edges))
	for _, edge := range edges {
		if p.canceled() {
			return false
		}
		parent := edge.Path.Parent()
		if edge.Parent > 0 && edge.Child > 0 && edge.Parent != edge.Child &&
			parent.Child(edge.Site, edge.Seq) == edge.Path && edge.Path != "" && edge.Path.Valid() {
			byInstance[edge.Child] = edge
		}
	}
	valid := make(map[int]bool, len(byInstance))
	var complete func(aftergo.EntryEdge) bool
	complete = func(edge aftergo.EntryEdge) bool {
		if p.canceled() {
			return false
		}
		if result, seen := valid[edge.Child]; seen {
			return result
		}
		parent := edge.Path.Parent()
		result := parent.Parent() == ""
		if !result {
			creator, ok := byInstance[edge.Parent]
			result = ok && creator.Path == parent && complete(creator)
		}
		valid[edge.Child] = result
		return result
	}
	paths := make(map[aftergo.Path]uint64, len(byInstance))
	for _, edge := range byInstance {
		if complete(edge) {
			paths[edge.Path] = edge.Site
		}
	}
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
		site := paths[aftergo.Path(path)]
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
			if p.addWitness(group, sites) {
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
	if len(group.witnesses) == 1 {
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
	groups := p.groups[ids.first]
	if groups == nil {
		groups = make(map[uint64]*entryGroup)
		p.groups[ids.first] = groups
	}
	if group := groups[ids.second]; group != nil {
		group.confidence = max(group.confidence, confidence)
		return
	}
	group := &entryGroup{ids: ids, confidence: confidence}
	groups[ids.second] = group
	for _, sites := range p.bySite[ids.first] {
		if p.canceled() {
			return
		}
		p.addWitness(group, sites)
	}
}

func (p *entryCorpus) count() int {
	return int(p.seenGroups.Load())
}

func (p *entryCorpus) legacyPairs(pairs map[string]*feedback.GortPairInfo) map[string]*feedback.GortPairInfo {
	if !p.rlock(&p.mu) {
		return nil
	}
	defer p.mu.RUnlock()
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
		if group == nil || len(group.witnesses) == 0 {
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
			return group.confidence*10 - float64(group.dispatches)*0.25
		})
		if !ok || len(selected) == 0 {
			return nil
		}
		group := selected[0].pair
		target := p.nextTarget(group)
		if p.canceled() {
			return nil
		}
		if target == (aftergo.EntryTarget{}) {
			delete(p.pending, selected[0].key)
			continue
		}
		attempt := p.tried[target]
		attempt.count++
		attempt.inFlight = true
		p.tried[target] = attempt
		group.dispatches++
		return &target
	}
	return nil
}

func (p *entryCorpus) nextTarget(group *entryGroup) aftergo.EntryTarget {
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
		if _, seen := p.tried[target]; seen {
			continue
		}
		if p.reduce && target.AncestorPair() {
			p.tried[target] = entryAttempt{}
			p.pruned.Add(1)
			if p.logPruned {
				fmt.Printf("[ENTRY_PRUNED] reason=ancestor input=%s\n", target)
			}
			continue
		}
		return target
	}
	var best aftergo.EntryTarget
	var bestCost int
	for target := range group.retries {
		if p.canceled() {
			return aftergo.EntryTarget{}
		}
		attempt := p.tried[target]
		cost := attempt.count + attempt.timeouts*2
		if !attempt.inFlight && (best.Left == "" || cost < bestCost || cost == bestCost &&
			(target.Left < best.Left || target.Left == best.Left && target.Right < best.Right)) {
			best, bestCost = target, cost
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
