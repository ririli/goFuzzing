package fuzzer

import (
	"container/heap"

	"toolkit/internal/aftergo"
	"toolkit/pkg/feedback"
)

type gortDispatch struct {
	key   string
	site  *feedback.GortPairInfo
	entry *entryGroup
}

type gortDispatchQueue []scoredPair[gortDispatch]

func (q gortDispatchQueue) Len() int           { return len(q) }
func (q gortDispatchQueue) Less(i, j int) bool { return betterPair(q[i], q[j]) }
func (q gortDispatchQueue) Swap(i, j int)      { q[i], q[j] = q[j], q[i] }
func (q *gortDispatchQueue) Push(value any)    { *q = append(*q, value.(scoredPair[gortDispatch])) }
func (q *gortDispatchQueue) Pop() any {
	last := len(*q) - 1
	value := (*q)[last]
	(*q)[last] = scoredPair[gortDispatch]{}
	*q = (*q)[:last]
	return value
}

// selectBatch combines dispatch ranking while retaining each corpus's
// selector and feedback state. The caller holds the Gort corpus lock.
func (p *CorpusGort) selectBatch() *PairInput {
	sites := p.SusConPairs
	if p.entry != nil {
		if !p.lock(&p.entry.mu) {
			return nil
		}
		defer p.entry.mu.Unlock()
		sites = p.entry.legacyPairsLocked(sites)
	}
	if p.spawn != nil {
		if !p.lock(&p.spawn.mu) {
			return nil
		}
		defer p.spawn.mu.Unlock()
	}
	var queue gortDispatchQueue
	for key, site := range sites {
		if p.canceled() {
			return nil
		}
		queue = append(queue, scoredPair[gortDispatch]{key: "site:" + key,
			pair: gortDispatch{key: key, site: site}, score: p.gortScore(key)})
	}
	if p.entry != nil {
		for key, group := range p.entry.pending {
			if p.canceled() {
				return nil
			}
			queue = append(queue, scoredPair[gortDispatch]{key: "entry:" + key,
				pair: gortDispatch{key: key, entry: group}, score: p.entry.groupWeight(group)})
		}
	}
	if p.spawn != nil {
		for key, target := range p.spawn.pending {
			if p.canceled() {
				return nil
			}
			queue = append(queue, scoredPair[gortDispatch]{key: "after:" + key,
				pair: gortDispatch{key: key}, score: p.spawn.weight(target)})
		}
	}
	if p.rng != nil {
		if !p.sort(queue, func(i, j int) bool { return queue[i].key < queue[j].key }) {
			return nil
		}
	} else {
		heap.Init(&queue)
	}

	if p.attempts == nil {
		p.attempts = make(map[string]uint64)
	}
	input := &PairInput{}
	for count := 0; count < p.selectNum && len(queue) > 0 && !p.canceled(); {
		var candidate scoredPair[gortDispatch]
		if p.rng != nil {
			index := p.rng.Intn(len(queue))
			candidate = queue[index]
			queue.Swap(index, len(queue)-1)
			queue.Pop()
		} else {
			candidate = heap.Pop(&queue).(scoredPair[gortDispatch])
		}
		item := candidate.pair
		switch {
		case item.site != nil:
			p.attempts[item.key]++
			input.Pairs = append(input.Pairs, item.site)
		case item.entry != nil:
			target := p.entry.peek(item.entry)
			if target == (aftergo.EntryTarget{}) {
				delete(p.entry.pending, item.key)
				continue
			}
			// Before expansion the group is ranked at its untried weight.
			// A retry may have a lower score and must compete again.
			weight := p.entry.groupWeight(item.entry)
			if p.rng == nil && weight < candidate.score {
				candidate.score = weight
				heap.Push(&queue, candidate)
				continue
			}
			p.entry.dispatch(item.entry)
			input.Entries = append(input.Entries, target)
			if p.rng != nil {
				queue = append(queue, candidate)
			} else {
				candidate.score = p.entry.groupWeight(item.entry)
				heap.Push(&queue, candidate)
			}
		default:
			target := p.spawn.pending[item.key]
			p.spawn.dispatch(item.key, target)
			input.Spawns = append(input.Spawns, target)
		}
		count++
	}
	if input.IsEmpty() {
		return nil
	}
	return input
}
