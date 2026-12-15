package fuzzer

import (
	"fmt"
	"sync"
	"sync/atomic"

	"toolkit/internal/oporder"
	"toolkit/pkg/feedback"
)

// CorpusOp 管理从 [FB] 日志解析出的 OpInfo 操作集合
// 按 OpId 去重，按 Gid 与 FuncID 双索引，分别从 goroutine 并发对（gid 链路）
// 与函数并发对（funcID 链路）中匹配危险操作组合
// 对齐 CorpusGort 的四集合模式（CoveredConPairs / SusConPairs / InfeasiblePairs / TryPairs）
// 无独立的预执行阶段：OP 种子在并发对预执行结束后一次性生成，依赖各自的 CoveredConPairs
type CorpusOp struct {
	sessionWork
	mu sync.RWMutex

	// 原始 OpInfo 存储（保持现有逻辑）
	ops    map[uint64]*feedback.OpInfo    // OpId -> OpInfo，编译期唯一 ID 去重
	byGid  map[uint64]map[uint64]struct{} // Gid -> OpId 集合，按 goroutine 索引
	byFunc map[uint64]map[uint64]struct{} // FuncID -> OpId 集合，按函数索引（操作归属于栈上全部函数）

	// 四集合 — 存储 OpPair
	CoveredConPairs map[string]*feedback.OpPair // 已验证触发的危险操作对
	SusConPairs     map[string]*feedback.OpPair // 候选操作对（从 goroutine 对生成）
	InfeasiblePairs map[string]*feedback.OpPair // 不可行操作对（超时过多）
	TryPairs        map[string]*feedback.OpPair // 本轮 fuzzing 输入

	pairTimeouts map[oporder.Pair]int
	attempts     map[oporder.Pair]uint64
	inFlight     map[oporder.Pair]*feedback.InputOpPair
	terminal     map[oporder.Pair]string
	nextBatch    uint64
	selectNum    int  // OP batch capacity, independent of rendezvous timeouts
	generated    bool // 是否已从 goroutine 对生成过 OP 种子（只生成一次）
	collected    bool // 预执行阶段是否已成功收集过 OP 信息（只收集一次，避免跨运行 ObjAddr 不一致）

	phase *uint32 // 指向 cfg.Phase，读取预执行/fuzzing 阶段状态
}

var opWaitLevels = [...]int{100, 200, 400, 800, oporder.MaxWaitMS}

const opMaxTimeouts = len(opWaitLevels)
const opBatchSize = 4

// NewCorpusOp 创建并初始化 CorpusOp
func NewCorpusOp(phase *uint32) *CorpusOp {
	return &CorpusOp{
		ops:             make(map[uint64]*feedback.OpInfo),
		byGid:           make(map[uint64]map[uint64]struct{}),
		byFunc:          make(map[uint64]map[uint64]struct{}),
		CoveredConPairs: make(map[string]*feedback.OpPair),
		SusConPairs:     make(map[string]*feedback.OpPair),
		InfeasiblePairs: make(map[string]*feedback.OpPair),
		TryPairs:        make(map[string]*feedback.OpPair),
		pairTimeouts:    make(map[oporder.Pair]int),
		attempts:        make(map[oporder.Pair]uint64),
		inFlight:        make(map[oporder.Pair]*feedback.InputOpPair),
		terminal:        make(map[oporder.Pair]string),
		selectNum:       opBatchSize,
		generated:       false,
		phase:           phase,
	}
}

// Add 批量添加 OpInfo，按 OpId 自动去重，并建立 Gid 索引
// 预执行阶段只在首次成功收集后跳过后续调用，避免跨运行 ObjAddr 不一致导致 MatchOpPair 失败
func (co *CorpusOp) Add(opInfos []*feedback.OpInfo) {
	if !co.lock(&co.mu) {
		return
	}
	defer co.mu.Unlock()

	// 预执行阶段只收集一次：首次成功添加 OP 后，后续调用直接跳过
	if atomic.LoadUint32(co.phase) == 0 && co.collected {
		return
	}

	added := false
	for _, op := range opInfos {
		if co.canceled() {
			return
		}
		if op == nil {
			continue
		}
		// 按 OpId 去重：已存在则跳过
		if _, exists := co.ops[op.OpId]; exists {
			continue
		}
		co.ops[op.OpId] = op

		// 建立 Gid -> OpId 索引
		if co.byGid[op.Gid] == nil {
			co.byGid[op.Gid] = make(map[uint64]struct{})
		}
		co.byGid[op.Gid][op.OpId] = struct{}{}

		// 建立 FuncID -> OpId 索引（操作归属于函数栈上全部函数，funcID=0 不参与）
		for _, fid := range op.FuncIDs {
			if co.canceled() {
				return
			}
			if fid == 0 {
				continue
			}
			if co.byFunc[fid] == nil {
				co.byFunc[fid] = make(map[uint64]struct{})
			}
			co.byFunc[fid][op.OpId] = struct{}{}
		}
		added = true
	}

	// 预执行阶段首次成功添加 OP 后标记已收集
	if !co.canceled() && atomic.LoadUint32(co.phase) == 0 && added {
		co.collected = true
	}
}

// getOpsByGid 按 Gid 获取该协程下的所有 OpInfo
func (co *CorpusOp) getOpsByGid(gid uint64) []*feedback.OpInfo {
	if co.canceled() {
		return nil
	}
	opIds := co.byGid[gid]
	if len(opIds) == 0 {
		return nil
	}
	result := make([]*feedback.OpInfo, 0, len(opIds))
	for opId := range opIds {
		if co.canceled() {
			return nil
		}
		if op, ok := co.ops[opId]; ok {
			result = append(result, op)
		}
	}
	return result
}

// getOpsByFunc 按 FuncID 获取归属于该函数（含其调用栈外层函数）的所有 OpInfo
func (co *CorpusOp) getOpsByFunc(fid uint64) []*feedback.OpInfo {
	if co.canceled() {
		return nil
	}
	opIds := co.byFunc[fid]
	if len(opIds) == 0 {
		return nil
	}
	result := make([]*feedback.OpInfo, 0, len(opIds))
	for opId := range opIds {
		if co.canceled() {
			return nil
		}
		if op, ok := co.ops[opId]; ok {
			result = append(result, op)
		}
	}
	return result
}

// opPairKey 生成 OpPair 的去重键：Danger + 操作对象地址 + 两个 OpId
func opPairKey(p *feedback.OpPair) string {
	return fmt.Sprintf("%s-%d-%d-%d", p.Danger, p.Op1.ObjAddr, p.Op1.OpId, p.Op2.OpId)
}

// opSignalKey 生成 OP 调度信号的查找键（方向敏感：preId-nextId）
func opSignalKey(preID, nextID uint64) string {
	return fmt.Sprintf("%d-%d", preID, nextID)
}

func opSitePair(pair *feedback.OpPair) oporder.Pair {
	return oporder.Pair{Pre: pair.Op1.OpId, Next: pair.Op2.OpId}
}

// generateFromOps 从两组操作生成危险 OpPair（内部辅助函数）
// caller 负责持有 co.mu 写锁
func (co *CorpusOp) generateFromOps(ops1, ops2 []*feedback.OpInfo, seen map[string]struct{}) {
	group, ok := co.groupOps(ops2)
	if ok {
		co.generateFromGroupedOps(ops1, group, seen)
	}
}

// Standalone entry points share the same matching rules as batch generation.
func (co *CorpusOp) generateFromPair(pair *feedback.GortPairInfo, seen map[string]struct{}) {
	co.generateFromGortGroups(pair, seen, make(map[uint64]*opGroup))
}

// TryEndPreExec goroutine预执行结束时，一次性从 covered goroutine 对生成全部 OP 对
// 应在 monitor 循环中紧跟 corpusGort.TryEndPreExec 之后调用（经由 CorpusGort.OnPreExecEnd）
func (co *CorpusOp) TryEndPreExec(cg *CorpusGort) {
	if co.canceled() || atomic.LoadUint32(co.phase) == 0 {
		return
	}
	if !co.lock(&co.mu) {
		return
	}
	defer co.mu.Unlock()

	if co.generated {
		return
	}

	// 通过 SnapshotCovered 持读锁取快照，避免直接访问 CorpusGort 内部字段
	covered := cg.SnapshotCovered()
	if co.canceled() {
		return
	}
	seen := make(map[string]struct{})
	groups := make(map[uint64]*opGroup)
	for _, pair := range covered {
		if co.canceled() {
			return
		}
		if pair != nil {
			co.generateFromGortGroups(pair, seen, groups)
		}
	}

	if co.canceled() {
		return
	}
	co.RefillTryPairs()
	if co.canceled() {
		return
	}
	co.generated = true

	fmt.Printf("[OP_PRESTAGE] Generated %d op pairs from %d covered goroutine pairs\n",
		len(co.SusConPairs), len(covered))
}

// TryEndPreExecForFunc 是函数模式下的 TryEndPreExec 对应方法。
// 通过 [FB] 日志中的 fids 字段将操作归属到函数栈，
// 从 covered 函数对生成 OP 种子，与 goroutine 模式逻辑对齐。
func (co *CorpusOp) TryEndPreExecForFunc(cf *CorpusFunc) {
	if co.canceled() || atomic.LoadUint32(co.phase) == 0 {
		return
	}
	if !co.lock(&co.mu) {
		return
	}
	defer co.mu.Unlock()

	if co.generated {
		return
	}

	covered := cf.SnapshotCovered()
	if co.canceled() {
		return
	}
	seen := make(map[string]struct{})
	groups := make(map[uint64]*opGroup)
	for _, pair := range covered {
		if co.canceled() {
			return
		}
		if pair != nil {
			co.generateFromFuncGroups(pair, seen, groups)
		}
	}

	if co.canceled() {
		return
	}
	co.RefillTryPairs()
	if co.canceled() {
		return
	}
	co.generated = true

	fmt.Printf("[OP_PRESTAGE] Generated %d op pairs from %d covered function pairs\n",
		len(co.SusConPairs), len(covered))
}

func (co *CorpusOp) Get() *feedback.InputOpPair {
	return co.getInput(true)
}

func (co *CorpusOp) getInput(adaptive bool) *feedback.InputOpPair {
	if !co.lock(&co.mu) {
		return nil
	}
	defer co.mu.Unlock()
	if !co.generated {
		return nil
	}
	co.RefillTryPairs()
	if co.canceled() || len(co.TryPairs) == 0 {
		return nil
	}
	input := &feedback.InputOpPair{TryPair: make([]*feedback.OpPair, 0, len(co.TryPairs))}
	if adaptive {
		co.nextBatch++
		input.BatchID = co.nextBatch
	}
	for _, pair := range co.TryPairs {
		site := opSitePair(pair)
		input.TryPair = append(input.TryPair, pair)
		co.attempts[site]++
		if adaptive {
			input.Targets = append(input.Targets, oporder.Target{Pair: site, WaitMS: opWaitLevels[co.pairTimeouts[site]]})
			co.inFlight[site] = input
		}
	}
	return input
}

// OnGortCovered goroutine 对被 COVERED 时，增量生成对应 OP 对
func (co *CorpusOp) OnGortCovered(pairs []*feedback.GortPairInfo) {
	if co.canceled() || atomic.LoadUint32(co.phase) == 0 {
		return
	}
	if !co.lock(&co.mu) {
		return
	}
	defer co.mu.Unlock()

	if !co.generated {
		return
	}

	seen := make(map[string]struct{})
	groups := make(map[uint64]*opGroup)
	for _, pair := range pairs {
		if co.canceled() {
			return
		}
		if pair == nil {
			continue
		}
		co.generateFromGortGroups(pair, seen, groups)
	}
	if co.canceled() {
		return
	}

	if len(seen) > 0 {
		co.RefillTryPairs()
		if co.canceled() {
			return
		}
		fmt.Printf("[OP_INCREMENTAL] Generated %d new op pairs from %d newly covered goroutine pairs\n",
			len(seen), len(pairs))
	}
}

// OnFuncCovered 函数对被 COVERED 时，增量生成对应 OP 对（funcID 链路，对标 OnGortCovered）
func (co *CorpusOp) OnFuncCovered(pairs []*feedback.SuspiciousPairInfo) {
	if co.canceled() || atomic.LoadUint32(co.phase) == 0 {
		return
	}
	if !co.lock(&co.mu) {
		return
	}
	defer co.mu.Unlock()

	if !co.generated {
		return
	}

	seen := make(map[string]struct{})
	groups := make(map[uint64]*opGroup)
	for _, pair := range pairs {
		if co.canceled() {
			return
		}
		if pair == nil {
			continue
		}
		co.generateFromFuncGroups(pair, seen, groups)
	}
	if co.canceled() {
		return
	}

	if len(seen) > 0 {
		co.RefillTryPairs()
		if co.canceled() {
			return
		}
		fmt.Printf("[OP_INCREMENTAL] Generated %d new op pairs from %d newly covered function pairs\n",
			len(seen), len(pairs))
	}
}

// RefillTryPairs 全量替换 TryPairs，从 SusConPairs 按优先级选取 selectNum 个
func (co *CorpusOp) RefillTryPairs() {
	if co.canceled() {
		return
	}
	co.TryPairs = make(map[string]*feedback.OpPair)

	if len(co.SusConPairs) == 0 {
		return
	}

	type cand struct {
		key   string
		pair  *feedback.OpPair
		score float64
	}
	candidates := make([]cand, 0, len(co.SusConPairs))
	for key, pair := range co.SusConPairs {
		if co.canceled() {
			return
		}
		if pair == nil || pair.Op1 == nil || pair.Op2 == nil {
			continue
		}
		site := opSitePair(pair)
		if co.terminal[site] == "" && co.inFlight[site] == nil &&
			site.Pre != 0 && site.Next != 0 && site.Pre != site.Next {
			candidates = append(candidates, cand{key, pair, co.opScore(key)})
		}
	}

	if !co.sort(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		return candidates[i].key < candidates[j].key
	}) {
		return
	}

	predecessors := make(map[uint64]uint64, co.selectNum)
	for _, candidate := range candidates {
		if co.canceled() || len(co.TryPairs) == co.selectNum {
			return
		}
		site := opSitePair(candidate.pair)
		if addOpDependency(predecessors, site) {
			co.TryPairs[candidate.key] = candidate.pair
		}
	}
}

// opScore 计算 OP pair 的综合调度优先级
// 所有 OP 种子无置信度区分，统一使用基准分 0.5
func (co *CorpusOp) opScore(key string) float64 {
	pair := co.SusConPairs[key]
	if pair == nil {
		return -1
	}
	site := opSitePair(pair)
	return 0.5*10 - float64(co.pairTimeouts[site])*2 - float64(co.attempts[site])*0.25
}
