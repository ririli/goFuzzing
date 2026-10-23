package fuzzer

import "toolkit/pkg/feedback"

type pairIDs struct{ first, second uint64 }

func unorderedPairIDs(first, second uint64) pairIDs {
	if second < first {
		first, second = second, first
	}
	return pairIDs{first, second}
}

type indexedPair interface {
	feedback.ConcurrencyPair
	comparable
}

// A lookup belongs to one locked batch. Rebuilding at the batch boundary also
// respects callers that populate the public corpus maps directly. Full keys
// (including locations) and all entries sharing a signal remain intact.
type pairIndex[P indexedPair] struct {
	pairs map[string]P
	byIDs map[pairIDs]map[string]P
}

func newPairIndex[P indexedPair](work *sessionWork, pairs map[string]P) (*pairIndex[P], bool) {
	index := &pairIndex[P]{pairs: pairs, byIDs: make(map[pairIDs]map[string]P, len(pairs))}
	var zero P
	for key, pair := range pairs {
		if work.canceled() {
			return nil, false
		}
		if pair != zero {
			index.index(key, pair)
		}
	}
	return index, !work.canceled()
}

func (index *pairIndex[P]) index(key string, pair P) {
	ids := unorderedPairIDs(pair.ID1(), pair.ID2())
	if index.byIDs[ids] == nil {
		index.byIDs[ids] = make(map[string]P)
	}
	index.byIDs[ids][key] = pair
}

func (index *pairIndex[P]) add(key string, pair P) {
	index.pairs[key] = pair
	index.index(key, pair)
}

func (index *pairIndex[P]) remove(work *sessionWork, ids pairIDs, timeouts map[string]int, tried map[string]P) {
	for key := range index.byIDs[ids] {
		if work.canceled() {
			return
		}
		delete(index.pairs, key)
		delete(index.byIDs[ids], key)
		delete(timeouts, key)
		delete(tried, key)
	}
	delete(index.byIDs, ids)
}

type pairIndexes[P indexedPair] struct {
	covered, suspects, infeasible *pairIndex[P]
}

func newPairIndexes[P indexedPair](work *sessionWork, covered, suspects, infeasible map[string]P) (*pairIndexes[P], bool) {
	result := &pairIndexes[P]{}
	var ok bool
	if result.covered, ok = newPairIndex(work, covered); !ok {
		return nil, false
	}
	if result.suspects, ok = newPairIndex(work, suspects); !ok {
		return nil, false
	}
	if result.infeasible, ok = newPairIndex(work, infeasible); !ok {
		return nil, false
	}
	return result, true
}

// Anchors are indexed independently of topology, so an edge update can visit
// just the covered pairs whose endpoints gained a parent, child or sibling.
func coveredAtEndpoints[P indexedPair](work *sessionWork, covered map[string]P, endpoints map[uint64]struct{}) (map[string]P, bool) {
	affected := make(map[string]P)
	var zero P
	for key, pair := range covered {
		if work.canceled() {
			return nil, false
		}
		if pair == zero {
			continue
		}
		_, first := endpoints[pair.ID1()]
		_, second := endpoints[pair.ID2()]
		if first || second {
			affected[key] = pair
		}
	}
	return affected, true
}
