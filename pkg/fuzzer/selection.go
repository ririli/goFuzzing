package fuzzer

import "math"

type scoredPair[P any] struct {
	key   string
	pair  P
	score float64
}

func betterPair[P any](first, second scoredPair[P]) bool {
	if first.score == second.score {
		return first.key < second.key
	}
	return first.score > second.score
}

// Select the same prefix as score-descending/key-ascending full sorting. The
// worst selected candidate is the heap root; only K candidates are retained.
func topPairs[P any](work *sessionWork, pairs map[string]P, count int, score func(string) float64) ([]scoredPair[P], bool) {
	if work.canceled() {
		return nil, false
	}
	if count > len(pairs) {
		count = len(pairs)
	}
	if count <= 0 {
		return nil, true
	}
	selected := make([]scoredPair[P], 0, count)
	for key, pair := range pairs {
		if work.canceled() {
			return nil, false
		}
		candidate := scoredPair[P]{key: key, pair: pair, score: score(key)}
		// NaN does not define a total ranking. Keep the existing comparator
		// and full-sort behavior for this unusual input rather than prune it.
		if math.IsNaN(candidate.score) {
			return sortedPairs(work, pairs, count, score)
		}
		if len(selected) < count {
			selected = append(selected, candidate)
			for child := len(selected) - 1; child > 0; {
				parent := (child - 1) / 2
				if !betterPair(selected[parent], selected[child]) {
					break
				}
				selected[parent], selected[child] = selected[child], selected[parent]
				child = parent
			}
		} else if betterPair(candidate, selected[0]) {
			selected[0] = candidate
			for parent := 0; ; {
				child := parent*2 + 1
				if child >= len(selected) {
					break
				}
				if child+1 < len(selected) && betterPair(selected[child], selected[child+1]) {
					child++
				}
				if !betterPair(selected[parent], selected[child]) {
					break
				}
				selected[parent], selected[child] = selected[child], selected[parent]
				parent = child
			}
		}
	}
	if !work.sort(selected, func(i, j int) bool { return betterPair(selected[i], selected[j]) }) {
		return nil, false
	}
	return selected, true
}

func sortedPairs[P any](work *sessionWork, pairs map[string]P, count int, score func(string) float64) ([]scoredPair[P], bool) {
	candidates := make([]scoredPair[P], 0, len(pairs))
	for key, pair := range pairs {
		if work.canceled() {
			return nil, false
		}
		candidates = append(candidates, scoredPair[P]{key: key, pair: pair, score: score(key)})
	}
	if !work.sort(candidates, func(i, j int) bool { return betterPair(candidates[i], candidates[j]) }) {
		return nil, false
	}
	return candidates[:count], true
}
