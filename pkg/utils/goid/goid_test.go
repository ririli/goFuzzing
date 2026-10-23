package goid

import (
	"fmt"
	"runtime"
	"testing"
)

func TestCurrentMatchesStackHeader(t *testing.T) {
	type result struct{ current, scanned int }
	results := make(chan result, 8)
	for i := 0; i < 8; i++ {
		go func() {
			var buffer [64]byte
			n := runtime.Stack(buffer[:], false)
			var id int
			if _, err := fmt.Sscanf(string(buffer[:n]), "goroutine %d", &id); err != nil {
				results <- result{}
				return
			}
			results <- result{Current(), id}
		}()
	}
	seen := make(map[int]bool)
	for i := 0; i < 8; i++ {
		got := <-results
		if got.current == 0 || got.current != got.scanned || seen[got.current] {
			t.Fatalf("unexpected runtime ID: %+v", got)
		}
		seen[got.current] = true
	}
}
