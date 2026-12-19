// Package analysis describes may-accesses of goroutines before instrumentation.
package analysis

import "maps"

type Set map[string]bool

type Summary struct {
	Reads, Writes         Set
	TreeReads, TreeWrites Set
	Sync, Unknown         Set
	Children              bool
	// Local is a positive proof, never inferred from empty sets alone.
	Local bool
}

func newSummary() *Summary {
	return &Summary{Reads: Set{}, Writes: Set{}, TreeReads: Set{}, TreeWrites: Set{}, Sync: Set{}, Unknown: Set{}, Local: true}
}

func (s *Summary) merge(t *Summary, child bool) {
	if !child {
		maps.Copy(s.Reads, t.Reads)
		maps.Copy(s.Writes, t.Writes)
	}
	maps.Copy(s.TreeReads, t.TreeReads)
	maps.Copy(s.TreeWrites, t.TreeWrites)
	maps.Copy(s.Unknown, t.Unknown)
	maps.Copy(s.Sync, t.Sync)
	s.Children = s.Children || child || t.Children
	s.Local = s.Local && !child && t.Local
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
	case conflict(a.TreeReads, a.TreeWrites, b.TreeReads, b.TreeWrites):
		return "subtree"
	case len(a.Unknown)+len(b.Unknown) > 0:
		return "unknown"
	case len(a.Sync)+len(b.Sync) > 0:
		return "sync"
	case a.Local && !a.Children && len(a.TreeReads)+len(a.TreeWrites) == 0,
		b.Local && !b.Children && len(b.TreeReads)+len(b.TreeWrites) == 0:
		return "local"
	default:
		return "indirect"
	}
}
