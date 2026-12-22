// Package analysis describes may-accesses of goroutines before instrumentation.
package analysis

import "strings"

type Set map[string]bool

// Summary covers one goroutine and its synchronous calls, excluding children.
type Summary struct {
	Reads, Writes, Unknown Set
	ReadKinds, WriteKinds  Set
	// Type projections are only compared with a receiver of unknown identity.
	// Two distinct known instances do not conflict just because their types match.
	ReadFields, WriteFields Set
}

func newSummary() *Summary {
	return &Summary{
		Reads: Set{}, Writes: Set{}, Unknown: Set{}, ReadFields: Set{}, WriteFields: Set{},
		ReadKinds: Set{}, WriteKinds: Set{},
	}
}

// A concrete location is a global/allocation followed by zero or more
// field components. A fallback location starts at a field with no root.
const fieldSep = "::"

// The hot path stops at the first conflict. Reports request a stable witness.
func conflictLocation(a, b *Summary, stable bool, ignore func(string) bool) string {
	var found string
	for _, check := range [][3]Set{
		{a.Writes, b.Reads, b.ReadFields}, {b.Reads, a.Writes, a.WriteFields},
		{b.Writes, a.Reads, a.ReadFields}, {a.Reads, b.Writes, b.WriteFields},
		{a.Writes, b.Writes, b.WriteFields}, {b.Writes, a.Writes, a.WriteFields},
	} {
		for original := range check[0] {
			loc := original
			for {
				if check[1][loc] || check[2][loc] {
					// A whole-object access against a field is always strong.
					if ignore != nil && loc == original && !check[2][loc] && ignore(loc) {
						break
					}
					if !stable {
						return loc
					}
					if found == "" || loc < found {
						found = loc
					}
					break
				}
				i := strings.LastIndex(loc, fieldSep)
				if i < 0 {
					break
				}
				loc = loc[:i]
			}
		}
	}
	return found
}

func ConflictWitness(a, b *Summary) string {
	if a == nil || b == nil {
		return ""
	}
	return conflictLocation(a, b, true, nil)
}

const (
	unknownRead  = "unresolved:read:"
	unknownWrite = "unresolved:write:"
)

// Distinct underlying scalar kinds cannot alias under ordinary Go semantics.
// Containers, whole structs, and incomplete type data may overlap anything.
func compatible(a, b Set) bool {
	if len(a) == 0 || len(b) == 0 || a["*"] || b["*"] {
		return true
	}
	for kind := range a {
		if b[kind] {
			return true
		}
	}
	return false
}

// Resolve only uncertainty about the address of a known operation.
// Incomplete control flow and truncated analysis remain opaque.
func uncertainConflict(a, b *Summary) bool {
	pair := [2]*Summary{a, b}
	var read, write [2]bool
	for i, s := range pair {
		for reason := range s.Unknown {
			switch {
			case strings.HasPrefix(reason, unknownRead):
				read[i] = true
			case strings.HasPrefix(reason, unknownWrite):
				write[i] = true
			default:
				return true
			}
		}
	}
	// Check every unlocated operation against the opposite footprint.
	for i, left := range pair {
		right := pair[1-i]
		mayWrite := write[1-i] || len(right.Writes) > 0
		mayRead := read[1-i] || len(right.Reads) > 0
		if read[i] && mayWrite && compatible(left.ReadKinds, right.WriteKinds) {
			return true
		}
		if write[i] && (mayRead && compatible(left.WriteKinds, right.ReadKinds) ||
			mayWrite && compatible(left.WriteKinds, right.WriteKinds)) {
			return true
		}
	}
	return false
}

func Decision(a, b *Summary) string {
	switch {
	case a == nil || b == nil:
		return "missing"
	case conflictLocation(a, b, false, nil) != "":
		return "direct"
	case uncertainConflict(a, b):
		return "unknown"
	default:
		// Only direct memory conflicts are considered, not schedule equivalence.
		return "independent"
	}
}
