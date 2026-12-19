package feedback

import "fmt"

// GortEdge 表示一次执行中观测到的静态goroutine父子边。
type GortEdge struct {
	ParentGid uint64 `json:"parent"`
	ChildGid  uint64 `json:"child"`
	Count     uint64 `json:"count"`
}

// GortPairInfo 表示一对并发goroutine的信息（用于序列化/反序列化）
type GortPairInfo struct {
	Gid1       uint64           // 第一个goroutine的ID
	Gid2       uint64           // 第二个goroutine的ID
	CallLoc1   CallLocationInfo // 第一个go语句的位置
	CallLoc2   CallLocationInfo // 第二个go语句的位置
	Confidence float64          // 置信度 (0.0-1.0)
	SourceType string           // 来源类型: "observed", "inferred_parent_child", "inferred_shared_obj", "inferred_self_pair"
	IsObserved bool             // 是否为直接观测到的（Confidence == 1.0）
}

// PairKey 返回归一化的去重键（较小 GID 在前，包含调用位置）。
func (g *GortPairInfo) PairKey() string { return GortPairKey(g) }

// GortPairKey 生成 goroutine 并发对的唯一去重键（基于 Gid 和 CallLoc）。
func GortPairKey(pair *GortPairInfo) string {
	var gid1, gid2 uint64
	var loc1, loc2 CallLocationInfo

	if pair.Gid1 <= pair.Gid2 {
		gid1, gid2 = pair.Gid1, pair.Gid2
		loc1, loc2 = pair.CallLoc1, pair.CallLoc2
	} else {
		gid1, gid2 = pair.Gid2, pair.Gid1
		loc1, loc2 = pair.CallLoc2, pair.CallLoc1
	}

	return fmt.Sprintf("%d-%d|%s:%d-%s:%d",
		gid1, gid2,
		loc1.File, loc1.Line,
		loc2.File, loc2.Line)
}

// String 返回字符串表示（与 callstack 包中的格式一致）
func (g *GortPairInfo) String() string {
	if g.IsObserved {
		return fmt.Sprintf("[COVERED] %d,%d|%s:%d,%s:%d|%.2f|%s;\n",
			g.Gid1, g.Gid2,
			g.CallLoc1.File, g.CallLoc1.Line,
			g.CallLoc2.File, g.CallLoc2.Line,
			g.Confidence,
			g.SourceType)
	}
	return fmt.Sprintf("[SUSPECT] %d,%d|%s:%d,%s:%d|%.2f|%s;\n",
		g.Gid1, g.Gid2,
		g.CallLoc1.File, g.CallLoc1.Line,
		g.CallLoc2.File, g.CallLoc2.Line,
		g.Confidence,
		g.SourceType)
}
