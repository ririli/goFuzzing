package goroutine

import (
	"sort"
	"sync"
	"time"
)

// GoroutineRecord 记录单个goroutine实例的生命周期
type GoroutineRecord struct {
	Gid       uint64           // 静态goroutine ID（来自插桩）
	GortID    int              // 运行时goroutine ID（来自runtime.Stack，用于调试）
	ParentGid uint64           // 父goroutine的静态ID（0=主goroutine，或创建此goroutine的goroutine）
	StartTime int64            // UnixNano
	EndTime   int64            // UnixNano（0表示尚未结束）
	CallLoc   CallLocationInfo // go语句的源位置
}

// goroutineEdge 表示一次执行中聚合后的静态goroutine父子边。
type goroutineEdge struct {
	ParentGid uint64 `json:"parent"`
	ChildGid  uint64 `json:"child"`
	Count     uint64 `json:"count"`
}

// GoroutineTracker 收集goroutine生命周期记录
type GoroutineTracker struct {
	mu       sync.RWMutex
	gortMap  map[uint64][]*GoroutineRecord // gid -> 实例列表
	childMap map[uint64][]uint64           // parentGid -> childGid 列表
}

// NewGoroutineTracker 创建新的goroutine追踪器
func NewGoroutineTracker() *GoroutineTracker {
	return &GoroutineTracker{
		gortMap:  make(map[uint64][]*GoroutineRecord),
		childMap: make(map[uint64][]uint64),
	}
}

// EnterGoroutineWithParent 记录goroutine开始并附带父goroutine ID
func (gt *GoroutineTracker) EnterGoroutineWithParent(gid uint64, parentGid uint64) {
	gt.enterGoroutineWithParent(gid, parentGid, getCurrentGoroutineID())
}

func (gt *GoroutineTracker) enterGoroutineWithParent(gid uint64, parentGid uint64, runtimeID int) {
	gt.mu.Lock()
	defer gt.mu.Unlock()

	rec := &GoroutineRecord{
		Gid:       gid,
		GortID:    runtimeID,
		ParentGid: parentGid,
		StartTime: time.Now().UnixNano(),
	}
	gt.gortMap[gid] = append(gt.gortMap[gid], rec)
	if gid != parentGid {
		gt.childMap[parentGid] = append(gt.childMap[parentGid], gid)
	}
}

// ExitGoroutine 记录goroutine结束
// 找到最近一个未结束的实例并记录其结束时间
func (gt *GoroutineTracker) ExitGoroutine(gid uint64) {
	gt.mu.Lock()
	defer gt.mu.Unlock()

	instances := gt.gortMap[gid]
	if len(instances) == 0 {
		return
	}
	// 找到最近一个未结束的实例
	for i := len(instances) - 1; i >= 0; i-- {
		if instances[i].EndTime == 0 {
			instances[i].EndTime = time.Now().UnixNano()
			return
		}
	}
}

// getParentGid 从gortMap中获取指定gid的父gid。
// 取第一个实例的ParentGid。假设同一gid的所有实例有相同父节点——
// 在静态gid机制下此假设成立（同一go语句处编译期分配同一gid）。
// 调用方需持有mu读锁。
func (gt *GoroutineTracker) getParentGid(gid uint64) uint64 {
	instances := gt.gortMap[gid]
	if len(instances) == 0 {
		return 0
	}
	return instances[0].ParentGid
}

// snapshotEdges 返回当前执行中去重并计数的父子边快照。
func (gt *GoroutineTracker) snapshotEdges() []goroutineEdge {
	gt.mu.RLock()
	defer gt.mu.RUnlock()

	type edgeKey struct {
		parent uint64
		child  uint64
	}

	counts := make(map[edgeKey]uint64)
	for gid, instances := range gt.gortMap {
		for _, instance := range instances {
			if instance.ParentGid == gid {
				continue
			}
			counts[edgeKey{parent: instance.ParentGid, child: gid}]++
		}
	}

	edges := make([]goroutineEdge, 0, len(counts))
	for key, count := range counts {
		edges = append(edges, goroutineEdge{
			ParentGid: key.parent,
			ChildGid:  key.child,
			Count:     count,
		})
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].ParentGid != edges[j].ParentGid {
			return edges[i].ParentGid < edges[j].ParentGid
		}
		return edges[i].ChildGid < edges[j].ChildGid
	})
	return edges
}
