package analysis

import (
	"strconv"
	"testing"
)

// Many facts flow through the same recursive component into two sites.
func sharedGraph(n int) (*analyzer, *Summary, *Summary) {
	a := &analyzer{callers: map[*Summary][]*Summary{}}
	first, left, right := newSummary(), newSummary(), newSummary()
	last := first
	for i := 0; i < n; i++ {
		next := newSummary()
		next.Reads[strconv.Itoa(i)] = true
		a.link(last, next)
		last = next
	}
	a.link(last, first)
	a.link(first, left)
	a.link(last, right)
	return a, left, right
}

func TestSharedGraph(t *testing.T) {
	a, left, right := sharedGraph(512)
	a.propagate()
	for i := 0; i < 512; i++ {
		key := strconv.Itoa(i)
		if !left.Reads[key] || !right.Reads[key] {
			t.Fatalf("lost fact %s", key)
		}
	}
}

func BenchmarkSharedGraph(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		a, _, _ := sharedGraph(512)
		a.propagate()
	}
}
