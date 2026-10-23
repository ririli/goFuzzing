package goroutine

import (
	"fmt"
	"testing"
)

func BenchmarkSiblingPerformance(b *testing.B) {
	for _, n := range []int{256, 1024, 4096} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			tracker := NewGoroutineTracker()
			for i := 0; i < n; i++ {
				tracker.childMap[0] = append(tracker.childMap[0], uint64(i%2+1))
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if len(tracker.InferAllSiblingPairs()) != 3 {
					b.Fatal("original repeated-child output changed")
				}
			}
		})
	}
}
