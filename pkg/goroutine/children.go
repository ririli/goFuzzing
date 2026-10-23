package goroutine

type childOccurrence struct {
	id            uint64
	first, second int
}

// Keep first-occurrence order and the first duplicate position. Structural
// inference does not need to enumerate every dynamic spawn, while childMap
// itself is retained for lifecycle records and edge counts.
func indexChildren(childrenByParent map[uint64][]uint64) map[uint64][]childOccurrence {
	result := make(map[uint64][]childOccurrence, len(childrenByParent))
	for parent, children := range childrenByParent {
		positions := make(map[uint64]int)
		var unique []childOccurrence
		for position, id := range children {
			if index, exists := positions[id]; exists {
				if unique[index].second < 0 {
					unique[index].second = position
				}
			} else {
				positions[id] = len(unique)
				unique = append(unique, childOccurrence{id: id, first: position, second: -1})
			}
		}
		result[parent] = unique
	}
	return result
}
