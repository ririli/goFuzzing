package fuzzer

import "context"

// Keep each witness separate: two paths from different executions are not
// evidence that those instances can coexist. The product over sites includes
// its diagonal; the product inside a site excludes identical instances.
type siteWitness map[uint64][]instancePoint

func groupEntries(entries []instancePoint) (siteWitness, []instancePoint) {
	w := make(siteWitness)
	var sites []instancePoint
	for _, point := range entries {
		id := point.path.Site()
		if len(w[id]) == 0 {
			sites = append(sites, point)
		}
		w[id] = append(w[id], point)
	}
	return w, sites
}

type instanceCursor struct {
	witness     int
	row, column int
}

// Visit diagonals instead of holding the first endpoint fixed across
// retries. For a self-pair use only one orientation of each circular chord.
func (it *instanceCursor) next(w siteWitness, ids pairIDs) (instancePair, bool) {
	left, right := w[ids.first], w[ids.second]
	n, m := len(left), len(right)
	if n == 0 || m == 0 {
		return instancePair{}, false
	}
	rounds, offset := m, 0
	if ids.first == ids.second {
		rounds, offset = m/2, 1
	}
	if it.row >= rounds {
		return instancePair{}, false
	}
	i, j := it.column, (it.column+it.row+offset)%m
	it.column++
	if it.column == n || (offset == 1 && 2*(it.row+1) == m && it.column == n/2) {
		it.column = 0
		it.row++
	}
	a, b := left[i], right[j]
	if a.path > b.path {
		a, b = b, a
	}
	return instancePair{a, b}, true
}

func (it *instanceCursor) first(ctx context.Context, pool []siteWitness, witness int, ids pairIDs) (instancePair, bool) {
	// Only the current witness may introduce a new group.
	pair, ok := it.pick(ctx, pool[witness-1:witness], ids, instancePair{}, nil)
	it.witness = witness - 1
	return pair, ok
}

// Take the next legal instance from the same static group without storing
// the Cartesian product. Wrap only after exhausting all observed witnesses.
func (it *instanceCursor) pick(ctx context.Context, pool []siteWitness, ids pairIDs, avoid instancePair, prune *timeoutGraph) (instancePair, bool) {
	if len(pool) == 0 {
		return instancePair{}, false
	}
	start := *it
	wrapped := false
	for {
		if it.witness == len(pool) {
			*it = instanceCursor{}
			wrapped = true
		}
		if wrapped && *it == start {
			return instancePair{}, false
		}
		if ctx != nil && ctx.Err() != nil {
			return instancePair{}, false
		}
		pair, ok := it.next(pool[it.witness], ids)
		if !ok {
			*it = instanceCursor{witness: it.witness + 1}
			continue
		}
		if pair == avoid || !pair.valid() || prune != nil && prune.hint(pair).side != 0 {
			continue
		}
		return pair, true
	}
}

// The representative is stable for accounting. Only the path pair submitted
// to a worker changes, and only after that worker has returned its feedback.
func (s *globalSearch) selectInstance(t *globalCandidate) {
	if t.pair.first.seq != 0 || len(s.pool) == 0 {
		return
	}
	var prune *timeoutGraph
	if s.timeoutPolicy == "prune" && s.rng == nil {
		prune = &s.graph
	}
	if !t.rotate && (prune == nil || prune.hint(t.pair).side == 0) {
		return
	}
	t.rotate = false
	cursor := t.cursor
	if pair, ok := cursor.pick(s.ctx, s.pool, entryPairIDs(t.pair.entryTarget()), t.pair, prune); ok {
		t.cursor = cursor
		t.pair = pair
		t.waiter = 0
	}
}
