// Package analysis describes may-accesses of goroutines before instrumentation.
package analysis

import "strings"

type Set map[string]bool

// Summary covers one goroutine and its synchronous calls, excluding children.
type Summary struct {
	Reads, Writes, Unknown Set
	// Type projections are only compared with a receiver of unknown identity.
	// Two distinct known instances do not conflict just because their types match.
	ReadFields, WriteFields Set
}

func newSummary() *Summary {
	return &Summary{Reads: Set{}, Writes: Set{}, Unknown: Set{}, ReadFields: Set{}, WriteFields: Set{}}
}

// A concrete location is a global/allocation followed by zero or more
// field components. A fallback location starts at a field with no root.
const fieldSep = "::"

func overlaps(a, b, bFields Set) bool {
	for loc := range a {
		if b[loc] || bFields[loc] {
			return true
		}
		for i := strings.LastIndex(loc, fieldSep); i >= 0; i = strings.LastIndex(loc, fieldSep) {
			loc = loc[:i]
			if b[loc] || bFields[loc] {
				return true
			}
		}
	}
	return false
}

func conflict(a, b *Summary) bool {
	return overlaps(a.Writes, b.Reads, b.ReadFields) || overlaps(b.Reads, a.Writes, a.WriteFields) ||
		overlaps(b.Writes, a.Reads, a.ReadFields) || overlaps(a.Reads, b.Writes, b.WriteFields) ||
		overlaps(a.Writes, b.Writes, b.WriteFields) || overlaps(b.Writes, a.Writes, a.WriteFields)
}

func Decision(a, b *Summary) string {
	switch {
	case a == nil || b == nil:
		return "missing"
	case conflict(a, b):
		return "direct"
	case len(a.Unknown)+len(b.Unknown) > 0:
		return "unknown"
	default:
		// Only direct memory conflicts are considered, not schedule equivalence.
		return "independent"
	}
}
