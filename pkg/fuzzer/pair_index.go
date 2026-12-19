package fuzzer

import "toolkit/pkg/feedback"

type pairIDs struct{ first, second uint64 }

func unorderedPairIDs(first, second uint64) pairIDs {
	if second < first {
		first, second = second, first
	}
	return pairIDs{first, second}
}

// A lookup belongs to one locked batch. Rebuilding at the batch boundary also
// respects callers that populate the public corpus maps directly. Full keys
// (including locations) and all entries sharing a signal remain intact.
type pairIndex struct {
	pairs map[string]*feedback.GortPairInfo
	byIDs map[pairIDs]map[string]*feedback.GortPairInfo
}

func newPairIndex(work *sessionWork, pairs map[string]*feedback.GortPairInfo) (*pairIndex, bool) {
	index := &pairIndex{pairs: pairs, byIDs: make(map[pairIDs]map[string]*feedback.GortPairInfo, len(pairs))}

	for key, pair := range pairs {
		if work.canceled() {
			return nil, false
		}
		if pair != nil {
			index.index(key, pair)
		}
	}
	return index, !work.canceled()
}

func (index *pairIndex) index(key string, pair *feedback.GortPairInfo) {
	ids := unorderedPairIDs(pair.Gid1, pair.Gid2)
	if index.byIDs[ids] == nil {
		index.byIDs[ids] = make(map[string]*feedback.GortPairInfo)
	}
	index.byIDs[ids][key] = pair
}

func (index *pairIndex) add(key string, pair *feedback.GortPairInfo) {
	index.pairs[key] = pair
	index.index(key, pair)
}

func (index *pairIndex) remove(work *sessionWork, ids pairIDs, tried map[string]*feedback.GortPairInfo) {
	for key := range index.byIDs[ids] {
		if work.canceled() {
			return
		}
		delete(index.pairs, key)
		delete(index.byIDs[ids], key)

		delete(tried, key)
	}
	delete(index.byIDs, ids)
}

type pairIndexes struct {
	covered, suspects *pairIndex
}

func newPairIndexes(work *sessionWork, covered, suspects map[string]*feedback.GortPairInfo) (*pairIndexes, bool) {
	result := &pairIndexes{}
	var ok bool
	if result.covered, ok = newPairIndex(work, covered); !ok {
		return nil, false
	}
	if result.suspects, ok = newPairIndex(work, suspects); !ok {
		return nil, false
	}

	return result, true
}

// Anchors are indexed independently of topology, so an edge update can visit
// just the covered pairs whose endpoints gained a parent, child or sibling.
func coveredAtEndpoints(work *sessionWork, covered map[string]*feedback.GortPairInfo, endpoints map[uint64]struct{}) (map[string]*feedback.GortPairInfo, bool) {
	affected := make(map[string]*feedback.GortPairInfo)

	for key, pair := range covered {
		if work.canceled() {
			return nil, false
		}
		if pair == nil {
			continue
		}
		_, first := endpoints[pair.Gid1]
		_, second := endpoints[pair.Gid2]
		if first || second {
			affected[key] = pair
		}
	}
	return affected, true
}
