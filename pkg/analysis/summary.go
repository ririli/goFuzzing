// Package analysis describes may-accesses of goroutines before instrumentation.
package analysis

import "maps"

type Set map[string]bool

// Summary covers one goroutine and its synchronous calls, excluding children.
type Summary struct {
	Reads, Writes, Unknown Set
}

func newSummary() *Summary {
	return &Summary{Reads: Set{}, Writes: Set{}, Unknown: Set{}}
}

func (s *Summary) merge(t *Summary) {
	maps.Copy(s.Reads, t.Reads)
	maps.Copy(s.Writes, t.Writes)
	maps.Copy(s.Unknown, t.Unknown)
}

func intersects(a, b Set) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	for k := range a {
		if b[k] {
			return true
		}
	}
	return false
}
func conflict(r, w, r2, w2 Set) bool {
	return intersects(w, r2) || intersects(r, w2) || intersects(w, w2)
}

func Decision(a, b *Summary) string {
	switch {
	case a == nil || b == nil:
		return "missing"
	case conflict(a.Reads, a.Writes, b.Reads, b.Writes):
		return "direct"
	case len(a.Unknown)+len(b.Unknown) > 0:
		return "unknown"
	default:
		// Only direct memory conflicts are considered, not schedule equivalence.
		return "independent"
	}
}
