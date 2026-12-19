package fuzzer

import (
	"fmt"

	"toolkit/internal/aftergo"
	"toolkit/pkg/feedback"
)

// PairInput holds the site and instance targets for one execution.
type PairInput struct {
	Pairs []*feedback.GortPairInfo
	aftergo.Batch
}

// pairSignalKey 生成方向无关的信号匹配键（较小 ID 在前）。
func pairSignalKey(id1, id2 uint64) string {
	if id1 <= id2 {
		return fmt.Sprintf("%d-%d", id1, id2)
	}
	return fmt.Sprintf("%d-%d", id2, id1)
}

// ToString 将配对序列化为 Input 环境变量的输入。
// Format: (id1,id2)(id3,id4)...
func (pi *PairInput) ToString() string {
	if pi == nil || len(pi.Pairs) == 0 {
		return ""
	}
	var result string
	for _, p := range pi.Pairs {
		result += fmt.Sprintf("(%d,%d)", p.Gid1, p.Gid2)
	}
	return result
}

// IsEmpty 在没有配对时返回 true。
func (pi *PairInput) IsEmpty() bool {
	return pi == nil || len(pi.Pairs) == 0 && pi.Batch.Empty()
}

func (pi *PairInput) description() string {
	sites := pi.ToString()
	if pi == nil || pi.Batch.Empty() {
		return sites
	}
	return sites + pi.Batch.String()
}
