package fuzzer

import (
	"fmt"
	"sync"
	"sync/atomic"

	"toolkit/internal/inference"
	"toolkit/pkg/feedback"
)

// gortSignalKey 生成goroutine调度信号的查找键（仅基于 Gid，不含 CallLoc）
func gortSignalKey(preID, nextID uint64) string {
	return pairSignalKey(preID, nextID)
}

type gortEdgeKey struct {
	parent uint64
	child  uint64
}

// CorpusGort goroutine级别并发对语料库
// 对标 CorpusPair，但使用 GortPairInfo 替代 SuspiciousPairInfo
type CorpusGort struct {
	global            *globalSearch
	disabledInference inference.Disabled
	coverage          *pairCoverage
	spawn             *spawnCorpus
	entry             *entryCorpus
	sessionWork
	mu              sync.RWMutex
	CoveredConPairs map[string]*feedback.GortPairInfo // 已覆盖的goroutine并发对 (Rule 0直接观测)
	SusConPairs     map[string]*feedback.GortPairInfo // 可疑的goroutine并发对 (Rule 1-4推测)
	InfeasiblePairs map[string]*feedback.GortPairInfo // 无法覆盖的goroutine并发对 (超时过多或已完成)
	TryPairs        map[string]*feedback.GortPairInfo // 本轮fuzzing输入的goroutine并发对
	pairTimeouts    map[string]int                    // pairKey -> 累计超时次数
	attempts        map[string]uint64                 // dispatch count, including executions without signals
	selectNum       int                               // 从 SusConPairs 选取的数量，初始=1，自适应调整（上限64）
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
	p.InfeasiblePairs = make(map[string]*feedback.GortPairInfo)
	p.TryPairs = make(map[string]*feedback.GortPairInfo)
	p.pairTimeouts = make(map[string]int)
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

// Get 获取 TryPairs 作为 InputGortPair 返回
func (p *CorpusGort) Get() *feedback.InputGortPair {
	if atomic.LoadUint32(p.phase) == uint32(0) {
		return nil
	}
	if !p.lock(&p.mu) {
		return nil
	}
	defer p.mu.Unlock()

	if p.attempts == nil {
		p.attempts = make(map[string]uint64)
	}
	if len(p.SusConPairs) > 0 {
		p.RefillTryPairs()
	}
	result := make([]*feedback.GortPairInfo, 0, len(p.TryPairs))
	for key, pair := range p.TryPairs {
		if p.canceled() {
			return nil
		}
		result = append(result, pair)
		p.attempts[key]++
	}

	return &feedback.InputGortPair{
		TryPair: result,
	}
}

// --- PairCorpus 接口方法 ---

// SetRandom makes RefillTryPairs draw uniformly from the candidate pool.
func (p *CorpusGort) SetRandom(seed int64) {
	p.setRandom(seed)
}

// GetInput 实现了 PairCorpus 接口。
func (p *CorpusGort) GetInput() *PairInput {
	if p.entry == nil && p.spawn == nil {
		gp := p.Get()
		if gp == nil || len(gp.TryPair) == 0 {
			return nil
		}
		return &PairInput{Pairs: gortToConcurrencyPairsContext(p.ctx, gp.TryPair)}
	}
	if p.InPreExec() || !p.lock(&p.mu) {
		return nil
	}
	defer p.mu.Unlock()

	return p.selectBatch()
}

// AddConcurrencyPairs 实现了 PairCorpus 接口。转换后委托给 AddPair。
func (p *CorpusGort) AddConcurrencyPairs(pairs []feedback.ConcurrencyPair) {
	p.AddPair(toGortPairsContext(p.ctx, pairs))
}

// AddConcurrencyEdges 实现了 PairCorpus 接口。转换后委托给 AddGortEdges。
func (p *CorpusGort) AddConcurrencyEdges(edges []feedback.ConcurrencyEdge) int {
	gortEdges := make([]*feedback.GortEdge, 0, len(edges))
	for _, e := range edges {
		if p.canceled() {
			return 0
		}
		if ge, ok := e.(*feedback.GortEdge); ok {
			gortEdges = append(gortEdges, ge)
		}
	}
	return p.AddGortEdges(gortEdges)
}

// OnCoveredByOp 实现了 PairCorpus 接口。
func (p *CorpusGort) OnCoveredByOp(opCorpus *CorpusOp, pairs []feedback.ConcurrencyPair) {
	opCorpus.OnGortCovered(toGortPairsContext(p.ctx, pairs))
}

// OnPreExecEnd 实现了 PairCorpus 接口：goroutine 模式从已覆盖对生成 OP 种子。
func (p *CorpusGort) OnPreExecEnd(opCorpus *CorpusOp) {
	opCorpus.TryEndPreExec(p)
}

// InPreExec 实现了 PairCorpus 接口。
func (p *CorpusGort) InPreExec() bool {
	return atomic.LoadUint32(p.phase) == 0
}

// ModeName 实现了 PairCorpus 接口。
func (p *CorpusGort) ModeName() string {
	return "goroutine"
}

// ApplyConcurrencySignals 实现了 PairCorpus 接口。封装 ApplySignals。
func (p *CorpusGort) ApplyConcurrencySignals(signals []*feedback.CoverageSignal) []feedback.ConcurrencyPair {
	return gortToConcurrencyPairsContext(p.ctx, p.ApplySignals(signals))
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
			indexes.suspects.remove(&p.sessionWork, signalKey, p.pairTimeouts, p.TryPairs)
			indexes.infeasible.remove(&p.sessionWork, signalKey, nil, nil)
			if p.canceled() {
				return newlyObserved
			}
			indexes.covered.add(key, pair)
			newlyObserved = append(newlyObserved, pair)
		} else {
			if p.global != nil {
				continue
			}
			if len(indexes.covered.byIDs[signalKey]) > 0 ||
				len(indexes.infeasible.byIDs[signalKey]) > 0 {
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
	spawnPairs := 0
	if p.spawn != nil {
		spawnPairs = p.spawn.count()
	}
	entryPairs := 0
	if p.entry != nil {
		entryPairs = p.entry.count()
	}
	total := len(p.CoveredConPairs) + len(p.SusConPairs) + len(p.edgeHits) + spawnPairs + entryPairs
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
			len(p.CoveredConPairs), len(p.SusConPairs), len(p.edgeHits), spawnPairs, entryPairs)
	}
}

const (
	gortMaxTimeouts  = 5
	gortMaxSelectNum = 64
)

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
	return gortPairWeight(pair.Confidence, p.attempts[key], p.pairTimeouts[key])
}

func gortPairWeight(confidence float64, attempts uint64, timeouts int) float64 {
	return confidence*10 - float64(timeouts)*2 - float64(attempts)*0.25
}

func hasGortSignalPair(pairs map[string]*feedback.GortPairInfo, signalKey string) bool {
	return (&CorpusGort{}).hasSignalPair(pairs, signalKey)
}

func (p *CorpusGort) hasSignalPair(pairs map[string]*feedback.GortPairInfo, signalKey string) bool {
	for _, pair := range pairs {
		if p.canceled() {
			return false
		}
		if pair != nil && gortSignalKey(pair.Gid1, pair.Gid2) == signalKey {
			return true
		}
	}
	return false
}

func removeGortSignalPairs(
	pairs map[string]*feedback.GortPairInfo,
	signalKey string,
	timeouts map[string]int,
	tryPairs map[string]*feedback.GortPairInfo,
) {
	(&CorpusGort{}).removeSignalPairs(pairs, signalKey, timeouts, tryPairs)
}

func (p *CorpusGort) removeSignalPairs(
	pairs map[string]*feedback.GortPairInfo,
	signalKey string,
	timeouts map[string]int,
	tryPairs map[string]*feedback.GortPairInfo,
) {
	for key, pair := range pairs {
		if p.canceled() {
			return
		}
		if pair == nil || gortSignalKey(pair.Gid1, pair.Gid2) != signalKey {
			continue
		}
		delete(pairs, key)
		if timeouts != nil {
			delete(timeouts, key)
		}
		if tryPairs != nil {
			delete(tryPairs, key)
		}
	}
}

// addInferredPairLocked 添加候选对，除非其无序 gid 对已被覆盖
// 或已声明不可行。已有可疑对就地升级，
// 使其调用位置键保持稳定。
func (p *CorpusGort) indexPairsLocked() (*pairIndexes[*feedback.GortPairInfo], bool) {
	return newPairIndexes(&p.sessionWork, p.CoveredConPairs, p.SusConPairs, p.InfeasiblePairs)
}

func (p *CorpusGort) addInferredPairLocked(gid1, gid2 uint64, confidence float64, sourceType string) bool {
	indexes, ok := p.indexPairsLocked()
	if !ok {
		return false
	}
	return p.addInferredPairIndexedLocked(indexes, gid1, gid2, confidence, sourceType)
}

func (p *CorpusGort) addInferredPairIndexedLocked(indexes *pairIndexes[*feedback.GortPairInfo], gid1, gid2 uint64, confidence float64, sourceType string) bool {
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
	if len(indexes.covered.byIDs[signalKey]) > 0 || len(indexes.infeasible.byIDs[signalKey]) > 0 {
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

func (p *CorpusGort) inferFromAnchorIndexedLocked(indexes *pairIndexes[*feedback.GortPairInfo], anchor *feedback.GortPairInfo) int {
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

func (p *CorpusGort) inferFromAllCoveredLocked() int {
	indexes, ok := p.indexPairsLocked()
	if !ok {
		return 0
	}
	changed := 0
	for _, pair := range p.CoveredConPairs {
		if p.canceled() {
			return 0
		}
		changed += p.inferFromAnchorIndexedLocked(indexes, pair)
	}
	return changed
}

// ApplySignals 应用goroutine调度有效性信号
// 返回本轮新覆盖的 goroutine 对（从 SusConPairs → CoveredConPairs）
func (p *CorpusGort) ApplySignals(signals []*feedback.CoverageSignal) []*feedback.GortPairInfo {
	return p.applySignals(signals, nil, false, false)
}

const instanceCoverageSource = "fuzz_verified_instance"

// Instance coverage is shared with the legacy bookkeeping and operation
// search, but its mutation uses the matching execution's tree.
func (p *CorpusGort) applySignals(signals []*feedback.CoverageSignal, instancePairs []pairIDs, instanceHit, instanceTimeout bool) []*feedback.GortPairInfo {
	if !p.lock(&p.mu) {
		return nil
	}
	defer p.mu.Unlock()

	indexes, ok := p.indexPairsLocked()
	if !ok {
		return nil
	}

	coveredSigKeys := make(map[pairIDs]string)
	for _, ids := range instancePairs {
		coveredSigKeys[ids] = instanceCoverageSource
	}
	timeoutSigKeys := make(map[pairIDs]struct{})
	for _, sig := range signals {
		if p.canceled() {
			return nil
		}
		if sig == nil {
			continue
		}
		if sig.Kind != feedback.SignalPairCovered && sig.Kind != feedback.SignalPairTimeout {
			continue
		}
		sk := unorderedPairIDs(sig.PreID, sig.NextID)
		if sig.Success {
			coveredSigKeys[sk] = "fuzz_verified"
		} else {
			timeoutSigKeys[sk] = struct{}{}
		}
	}

	// 超时计数
	for sk := range timeoutSigKeys {
		if p.canceled() {
			return nil
		}
		if _, covered := coveredSigKeys[sk]; covered {
			continue
		}
		for tryKey, tryPair := range indexes.suspects.byIDs[sk] {
			if p.canceled() {
				return nil
			}
			p.pairTimeouts[tryKey]++
			if p.pairTimeouts[tryKey] >= gortMaxTimeouts {
				indexes.infeasible.add(tryKey, tryPair)
				delete(p.SusConPairs, tryKey)
				delete(indexes.suspects.byIDs[sk], tryKey)
				delete(p.pairTimeouts, tryKey)
				fmt.Printf("[gort_signal] pair %v-%v|%s:%d-%s:%d infeasible after %d timeouts\n",
					tryPair.Gid1, tryPair.Gid2,
					tryPair.CallLoc1.File, tryPair.CallLoc1.Line,
					tryPair.CallLoc2.File, tryPair.CallLoc2.Line,
					gortMaxTimeouts)
			}
		}
	}

	// Match pending candidates: another worker may have replaced TryPairs.
	intersection := make(map[string]*feedback.GortPairInfo)
	for sk := range coveredSigKeys {
		if p.canceled() {
			return nil
		}
		for key, pair := range indexes.suspects.byIDs[sk] {
			if p.canceled() {
				return nil
			}
			intersection[key] = pair
		}
	}

	if len(coveredSigKeys) == 0 && !instanceHit && (len(timeoutSigKeys) > 0 || instanceTimeout) {
		p.selectNum *= 2
		if p.selectNum > gortMaxSelectNum {
			p.selectNum = gortMaxSelectNum
		}
	}
	var newlyCovered []*feedback.GortPairInfo
	for key, pair := range intersection {
		if p.canceled() {
			return nil
		}
		pair.Confidence = 1.0
		pair.IsObserved = true
		signalKey := unorderedPairIDs(pair.Gid1, pair.Gid2)
		pair.SourceType = coveredSigKeys[signalKey]
		indexes.suspects.remove(&p.sessionWork, signalKey, p.pairTimeouts, p.TryPairs)
		indexes.infeasible.remove(&p.sessionWork, signalKey, nil, nil)
		if p.canceled() {
			return nil
		}
		indexes.covered.add(key, pair)
		newlyCovered = append(newlyCovered, pair)
	}
	for _, pair := range newlyCovered {
		if p.canceled() {
			return nil
		}
		p.inferFromAnchorIndexedLocked(indexes, pair)
	}

	p.RefillTryPairs()
	return newlyCovered
}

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
