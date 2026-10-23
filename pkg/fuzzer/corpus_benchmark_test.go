package fuzzer

import (
	"fmt"
	"testing"

	"toolkit/pkg/feedback"
)

// These fixtures deliberately use only APIs present before the optimization,
// so scripts/benchmark_fuzzer.sh can run them against both revisions.
func BenchmarkCorpusPerformance(b *testing.B) {
	for _, n := range []int{1000, 2000, 4000} {
		b.Run(fmt.Sprintf("AddFunctionPairs/%d", n), func(b *testing.B) {
			pairs := make([]*feedback.SuspiciousPairInfo, n)
			for i := range pairs {
				pairs[i] = &feedback.SuspiciousPairInfo{FuncID1: uint64(i + 1), FuncID2: uint64(n + 1), Confidence: 1, IsObserved: true}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				phase := uint32(0)
				corpus := NewCorpusFunc(&phase)
				corpus.AddPair(pairs)
				if len(corpus.CoveredConPairs) != n {
					b.Fatal("candidate count changed")
				}
			}
		})
	}
	for _, count := range []int{1, 64} {
		b.Run(fmt.Sprintf("SelectFunctionPairs/100000/top%d", count), func(b *testing.B) {
			phase := uint32(1)
			corpus := NewCorpusFunc(&phase)
			corpus.selectNum = count
			for i := 0; i < 100000; i++ {
				pair := &feedback.SuspiciousPairInfo{FuncID1: uint64(i + 1), FuncID2: 100001, Confidence: float64(i%10) / 10}
				corpus.SusConPairs[pair.PairKey()] = pair
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				corpus.RefillTryPairs()
				if len(corpus.TryPairs) != count {
					b.Fatal("selection count changed")
				}
			}
		})
	}
	for _, sameObject := range []bool{false, true} {
		b.Run(fmt.Sprintf("GenerateUnrelatedOps/10000/sameObject=%t", sameObject), func(b *testing.B) {
			ops := make([]*feedback.OpInfo, 10000)
			for i := range ops {
				address := uint64(i)
				if sameObject {
					address = 1
				}
				ops[i] = &feedback.OpInfo{OpId: uint64(i), ObjAddr: address, ObjKind: feedback.OpKindChannel, OpType: feedback.OpTypeSend}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				phase := uint32(1)
				corpus := NewCorpusOp(&phase)
				corpus.generateFromOps(ops, ops, make(map[string]struct{}))
				if len(corpus.SusConPairs) != 0 {
					b.Fatal("unrelated OPs created a candidate")
				}
			}
		})
	}
}
