package fuzzer

import (
	"fmt"
	"sync"
	"sync/atomic"

	"toolkit/internal/inference"
	"toolkit/pkg/feedback"
)

type gortEdgeKey struct {
	parent uint64
	child  uint64
}

// CorpusGort goroutine级别并发对语料库
type CorpusGort struct {
	global            *globalSearch
	disabledInference inference.Disabled
	coverage          *pairCoverage
	entry             *entryCorpus
	sessionWork
	mu              sync.RWMutex
	CoveredConPairs map[string]*feedback.GortPairInfo // 已覆盖的goroutine并发对 (Rule 0直接观测)
	SusConPairs     map[string]*feedback.GortPairInfo // 可疑的goroutine并发对 (Rule 1-4推测)
	TryPairs        map[string]*feedback.GortPairInfo // 本轮fuzzing输入的goroutine并发对
	attempts        map[string]uint64                 // dispatch count, including executions without signals
	selectNum       int                               // 从 SusConPairs 选取的数量，mu 每次选取一个目标
	parents         map[uint64]map[uint64]struct{}    // child gid -> observed parent gids
	children        map[uint64]map[uint64]struct{}    // parent gid -> observed child gids
	edgeHits        map[gortEdgeKey]uint64            // 边 -> 动态出现次数
	edgeRuns        map[gortEdgeKey]uint64            // 边 -> 观测到它的执行次数

	preExecRound  uint32 // 预执行当前轮次
	prevPairTotal int    // 上一轮 pair + topology edge 总数
	stableCount   int    // 连续不变轮数

	topologyExpanded bool    // first search-stage edge update still expands the full pre-exec topology
	phase            *uint32 // 指向 cfg.Phase，预执行→fuzzing 转换时写入
}

// NewCorpusGort 初始化CorpusGort
func NewCorpusGort(phase *uint32) *CorpusGort {
	p := CorpusGort{}
	p.CoveredConPairs = make(map[string]*feedback.GortPairInfo)
	p.SusConPairs = make(map[string]*feedback.GortPairInfo)
	p.TryPairs = make(map[string]*feedback.GortPairInfo)
	p.parents = make(map[uint64]map[uint64]struct{})
	p.children = make(map[uint64]map[uint64]struct{})
	p.edgeHits = make(map[gortEdgeKey]uint64)
	p.edgeRuns = make(map[gortEdgeKey]uint64)
	p.selectNum = 1
	p.preExecRound = 0
	p.prevPairTotal = 0
	p.stableCount = 0
	p.phase = phase
	return &p
}

// SetRandom makes RefillTryPairs draw uniformly from the candidate pool.
func (p *CorpusGort) SetRandom(seed int64) {
	p.setRandom(seed)
}

func (p *CorpusGort) GetInput() *PairInput {
	if p.InPreExec() || !p.lock(&p.mu) {
		return nil
	}
	defer p.mu.Unlock()

	return p.selectBatch()
}

// OnPreExecEnd 从已覆盖对生成 OP 种子。
func (p *CorpusGort) OnPreExecEnd(opCorpus *CorpusOp) {
	opCorpus.TryEndPreExec(p)
}

func (p *CorpusGort) InPreExec() bool {
	return atomic.LoadUint32(p.phase) == 0
}

// AddPair 添加goroutine并发对到对应集合
// IsObserved → CoveredConPairs（Rule 0直接观测）
// !IsObserved → SusConPairs（Rule 1-4推测）
func (p *CorpusGort) AddPair(feedPair []*feedback.GortPairInfo) {
	p.addPairs(feedPair)
}

func (p *CorpusGort) addPairs(feedPair []*feedback.GortPairInfo) []*feedback.GortPairInfo {
	if len(feedPair) == 0 {
		return nil
	}
	if !p.lock(&p.mu) {
		return nil
	}
	defer p.mu.Unlock()

	indexes, ok := p.indexPairsLocked()
	if !ok {
		return nil
	}

	suspectsChanged := false
	var newlyObserved []*feedback.GortPairInfo
	for _, pair := range feedPair {
		if p.canceled() {
			return newlyObserved
		}
		if pair == nil || pair.Gid1 == 0 || pair.Gid2 == 0 || pair.Gid1 == pair.Gid2 {
			continue
		}
		key := feedback.GortPairKey(pair)
		signalKey := unorderedPairIDs(pair.Gid1, pair.Gid2)
		if p.entry != nil {
			p.entry.addGroup(signalKey, pair.Confidence)
		}
		if pair.IsObserved {
			if len(indexes.covered.byIDs[signalKey]) > 0 {
				continue
			}
			indexes.suspects.remove(&p.sessionWork, signalKey, p.TryPairs)
			if p.canceled() {
				return newlyObserved
			}
			indexes.covered.add(key, pair)
			newlyObserved = append(newlyObserved, pair)
		} else {
			if p.global != nil {
				continue
			}
			if len(indexes.covered.byIDs[signalKey]) > 0 {
				continue
			}
			found := false
			for _, existing := range indexes.suspects.byIDs[signalKey] {
				if p.canceled() {
					return newlyObserved
				}
				found = true
				if pair.Confidence > existing.Confidence {
					existing.Confidence = pair.Confidence
					existing.SourceType = pair.SourceType
					suspectsChanged = true
				}
			}
			if !found {
				if p.canceled() {
					return newlyObserved
				}
				indexes.suspects.add(key, pair)
				suspectsChanged = true
			}
		}
	}

	if p.global == nil && atomic.LoadUint32(p.phase) == 1 {
		for _, pair := range newlyObserved {
			if p.canceled() {
				return newlyObserved
			}
			if p.inferFromAnchorIndexedLocked(indexes, pair) > 0 {
				suspectsChanged = true
			}
		}
	}
	if p.global == nil && (suspectsChanged || len(newlyObserved) > 0) && atomic.LoadUint32(p.phase) == 1 {
		p.RefillTryPairs()
	}
	return newlyObserved
}

// SnapshotCovered 返回当前已覆盖 goroutine 对的切片副本（持读锁，供外部安全读取）。
func (p *CorpusGort) SnapshotCovered() []*feedback.GortPairInfo {
	if !p.rlock(&p.mu) {
		return nil
	}
	defer p.mu.RUnlock()

	pairs := make([]*feedback.GortPairInfo, 0, len(p.CoveredConPairs))
	for _, pair := range p.CoveredConPairs {
		if p.canceled() {
			return nil
		}
		if pair != nil {
			pairs = append(pairs, pair)
		}
	}
	return pairs
}

// AddGortEdges 将单次执行的静态 goroutine 拓扑合并进语料库。
// 拓扑跨执行单调递增：缺失的边不会移除旧数据。
func (p *CorpusGort) AddGortEdges(edges []*feedback.GortEdge) int {
	if !p.lock(&p.mu) {
		return 0
	}
	defer p.mu.Unlock()

	runHits := make(map[gortEdgeKey]uint64)
	for _, edge := range edges {
		if p.canceled() {
			return 0
		}
		if edge == nil || edge.Count == 0 || edge.ChildGid == 0 || edge.ParentGid == edge.ChildGid {
			continue
		}
		key := gortEdgeKey{parent: edge.ParentGid, child: edge.ChildGid}
		runHits[key] += edge.Count
	}

	changedParents := make(map[uint64]struct{})
	newEdges := 0
	endpoints := make(map[uint64]struct{})
	for key, hits := range runHits {
		if p.canceled() {
			return 0
		}
		if _, exists := p.edgeHits[key]; !exists {
			newEdges++
			endpoints[key.parent] = struct{}{}
			endpoints[key.child] = struct{}{}
			changedParents[key.parent] = struct{}{}
			if p.parents[key.child] == nil {
				p.parents[key.child] = make(map[uint64]struct{})
			}
			p.parents[key.child][key.parent] = struct{}{}
			if p.children[key.parent] == nil {
				p.children[key.parent] = make(map[uint64]struct{})
			}
			p.children[key.parent][key.child] = struct{}{}
		}
		p.edgeHits[key] += hits
		p.edgeRuns[key]++
	}

	// Adding a child changes sibling expansion for every existing child of
	// that parent, including when several new edges arrive in this batch.
	for parent := range changedParents {
		for child := range p.children[parent] {
			if p.canceled() {
				return 0
			}
			endpoints[child] = struct{}{}
		}
	}
	if p.global == nil && newEdges > 0 && atomic.LoadUint32(p.phase) == 1 {
		p.inferAfterEdgesLocked(endpoints)
		p.RefillTryPairs()
	}
	return newEdges
}

const gortDefaultStableThreshold = 5

// TryEndPreExec 判断预执行是否结束
func (p *CorpusGort) TryEndPreExec(maxRounds int) {
	if !p.lock(&p.mu) {
		return
	}
	defer p.mu.Unlock()

	if atomic.LoadUint32(p.phase) == 1 {
		return
	}

	round := atomic.AddUint32(&p.preExecRound, 1)
	entryPairs := 0
	if p.entry != nil {
		entryPairs = p.entry.count()
	}
	total := len(p.CoveredConPairs) + len(p.SusConPairs) + len(p.edgeHits) + entryPairs
	if p.global != nil {
		total += len(p.global.traces) + len(p.global.overlapEvidence)
	}

	if total != p.prevPairTotal {
		p.prevPairTotal = total
		p.stableCount = 0
	} else {
		p.stableCount++
	}

	if p.stableCount >= gortDefaultStableThreshold || int(round) >= maxRounds {
		atomic.StoreUint32(p.phase, 1)
		if p.global == nil {
			p.RefillTryPairs()
		}
		fmt.Printf("[PRESTAGE] Pre-execution finished, total gort pairs: cover=%d, suspect=%d, topology_edges=%d, aftergo_pairs=%d, entry_groups=%d\n",
			len(p.CoveredConPairs), len(p.SusConPairs), len(p.edgeHits), 0, entryPairs)
	}
}

// RefillTryPairs 全量替换 TryPairs，从 SusConPairs 按优先级选取 selectNum 个
func (p *CorpusGort) RefillTryPairs() {
	if p.canceled() {
		return
	}
	p.TryPairs = make(map[string]*feedback.GortPairInfo)
	candidates, ok := p.selectSitePairs()
	if !ok {
		return
	}
	for _, candidate := range candidates {
		if p.canceled() {
			return
		}
		p.TryPairs[candidate.key] = candidate.pair
	}
}

func (p *CorpusGort) selectSitePairs() ([]scoredPair[*feedback.GortPairInfo], bool) {
	legacy := p.SusConPairs
	if p.entry != nil {
		legacy = p.entry.legacyPairs(legacy)
	}
	return selectPairs(&p.sessionWork, legacy, p.selectNum, p.gortScore)
}

// gortScore 计算goroutine pair的综合调度优先级
func (p *CorpusGort) gortScore(key string) float64 {
	pair, ok := p.SusConPairs[key]
	if !ok {
		return -1
	}
	return gortPairWeight(pair.Confidence, p.attempts[key])
}

func gortPairWeight(confidence float64, attempts uint64) float64 {
	return confidence*10 - float64(attempts)*0.25
}

func (p *CorpusGort) indexPairsLocked() (*pairIndexes, bool) {
	return newPairIndexes(&p.sessionWork, p.CoveredConPairs, p.SusConPairs)
}

func (p *CorpusGort) addInferredPairIndexedLocked(indexes *pairIndexes, gid1, gid2 uint64, confidence float64, sourceType string) bool {
	if p.canceled() {
		return false
	}
	if gid1 == 0 || gid2 == 0 || gid1 == gid2 {
		return false
	}

	signalKey := unorderedPairIDs(gid1, gid2)
	if p.entry != nil {
		p.entry.addGroup(signalKey, confidence)
	}
	if len(indexes.covered.byIDs[signalKey]) > 0 {
		return false
	}

	found := false
	changed := false
	for _, pair := range indexes.suspects.byIDs[signalKey] {
		if p.canceled() {
			return false
		}
		found = true
		if pair.Confidence < confidence {
			pair.Confidence = confidence
			pair.SourceType = sourceType
			changed = true
		}
	}
	if found {
		return changed
	}
	if p.canceled() {
		return false
	}

	if gid2 < gid1 {
		gid1, gid2 = gid2, gid1
	}
	pair := &feedback.GortPairInfo{
		Gid1:       gid1,
		Gid2:       gid2,
		Confidence: confidence,
		SourceType: sourceType,
		IsObserved: false,
	}
	indexes.suspects.add(feedback.GortPairKey(pair), pair)
	return true
}

func (p *CorpusGort) inferFromAnchorLocked(anchor *feedback.GortPairInfo) int {
	indexes, ok := p.indexPairsLocked()
	if !ok {
		return 0
	}
	return p.inferFromAnchorIndexedLocked(indexes, anchor)
}

func (p *CorpusGort) inferFromAnchorIndexedLocked(indexes *pairIndexes, anchor *feedback.GortPairInfo) int {
	if p.canceled() {
		return 0
	}
	if anchor == nil || anchor.Gid1 == 0 || anchor.Gid2 == 0 || anchor.Gid1 == anchor.Gid2 || anchor.SourceType == instanceCoverageSource {
		return 0
	}

	changed := 0
	evidence := p.coverage.anchor(unorderedPairIDs(anchor.Gid1, anchor.Gid2), anchor.SourceType)
	add := func(first, second uint64, confidence float64, source string, rule inference.Rule) {
		if first != second {
			p.coverage.generateSite(unorderedPairIDs(first, second), pairOrigin{rule, evidence})
		}
		if p.addInferredPairIndexedLocked(indexes, first, second, confidence, source) {
			changed++
		}
	}
	inferSide := func(gid, other uint64) {
		if !p.disabledInference.Has(inference.GParent) || !p.disabledInference.Has(inference.GSibling) {
			for parent := range p.parents[gid] {
				if p.canceled() {
					return
				}
				if !p.disabledInference.Has(inference.GParent) {
					add(parent, other, 0.5, "fuzz_inferred_adjacent", inference.GParent)
				}
				if !p.disabledInference.Has(inference.GSibling) {
					for sibling := range p.children[parent] {
						if p.canceled() {
							return
						}
						if sibling == gid {
							continue
						}
						add(sibling, other, 0.5, "fuzz_inferred_sibling", inference.GSibling)
					}
				}
			}
		}
		if !p.disabledInference.Has(inference.GChild) {
			for child := range p.children[gid] {
				if p.canceled() {
					return
				}
				add(child, other, 0.3, "fuzz_inferred_adjacent", inference.GChild)
			}
		}
	}

	inferSide(anchor.Gid1, anchor.Gid2)
	inferSide(anchor.Gid2, anchor.Gid1)
	return changed
}

const instanceCoverageSource = "fuzz_verified_instance"

// The first edge update after pre-execution retains the original full
// expansion (pre-execution itself does not expand the fuzzer-side topology).
// Later updates only change neighbors of the affected endpoints.
func (p *CorpusGort) inferAfterEdgesLocked(endpoints map[uint64]struct{}) {
	indexes, ok := p.indexPairsLocked()
	if !ok {
		return
	}
	anchors := p.CoveredConPairs
	if p.topologyExpanded {
		anchors, ok = coveredAtEndpoints(&p.sessionWork, anchors, endpoints)
		if !ok {
			return
		}
	}
	for _, pair := range anchors {
		if p.canceled() {
			return
		}
		p.inferFromAnchorIndexedLocked(indexes, pair)
	}
	if !p.canceled() {
		p.topologyExpanded = true
	}
}
