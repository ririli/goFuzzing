package fuzzer

import (
	"context"

	"toolkit/internal/inference"
	"toolkit/pkg/feedback"
)

// ConcurrentPair 是并发实体对的公共接口。
// goroutine 对（GortPairInfo）与函数对（SuspiciousPairInfo）
// 均通过其访问器方法实现该接口。
type ConcurrentPair = feedback.ConcurrencyPair

// TopologyEdge 是拓扑边的公共接口。
type TopologyEdge = feedback.ConcurrencyEdge

// PairParser 将 stderr 文本解析为 ConcurrentPairs 与 OpInfos。
type PairParser func(stderr string) ([]ConcurrentPair, []*feedback.OpInfo, error)

// EdgeParser 将 stderr 文本解析为 TopologyEdges。
type EdgeParser func(stderr string) ([]TopologyEdge, error)

// GranularityAdapter 为 Monitor 聚合模式相关操作。
// 这是在 goroutine 级与函数级 fuzzing 颗粒度之间切换的主要抽象。
// 模式选择（parser 与语料库创建）必须仅通过该 adapter 进行。
type GranularityAdapter struct {
	Mode       GranularityMode
	ParsePairs PairParser
	ParseEdges EdgeParser
}

// ParsePairsContext 在 adapter 中统一选择支持取消的模式解析器。
func (a *GranularityAdapter) ParsePairsContext(ctx context.Context, stderr string) ([]ConcurrentPair, []*feedback.OpInfo, error) {
	if a.Mode == ModeFunction {
		return wrapFuncPairParserContext(ctx, stderr)
	}
	return wrapGortPairParserContext(ctx, stderr)
}

// ParseEdgesContext 在 adapter 中统一选择支持取消的拓扑解析器。
func (a *GranularityAdapter) ParseEdgesContext(ctx context.Context, stderr string) ([]TopologyEdge, error) {
	if a.Mode == ModeFunction {
		return wrapFuncEdgeParserContext(ctx, stderr)
	}
	return wrapGortEdgeParserContext(ctx, stderr)
}

// NewCorpus 创建与该 adapter 模式匹配的 PairCorpus 实现。
func (a *GranularityAdapter) NewCorpus(phase *uint32) PairCorpus {
	return a.NewCorpusContext(context.Background(), phase)
}

// NewCorpusContext 在启动 worker 前将会话取消信号绑定到对应语料库。
func (a *GranularityAdapter) NewCorpusContext(ctx context.Context, phase *uint32) PairCorpus {
	return a.newCorpusContext(ctx, phase, 0)
}

func (a *GranularityAdapter) newCorpusContext(ctx context.Context, phase *uint32, disabled inference.Disabled) PairCorpus {
	if a.Mode == ModeFunction {
		corpus := NewCorpusFunc(phase)
		corpus.disabledInference = disabled
		corpus.setContext(ctx)
		return corpus
	}
	corpus := NewCorpusGort(phase)
	corpus.disabledInference = disabled
	corpus.setContext(ctx)
	return corpus
}

// GetAdapter 返回给定模式的 GranularityAdapter。
func GetAdapter(mode GranularityMode) *GranularityAdapter {
	switch mode {
	case ModeFunction:
		return functionAdapter()
	default:
		return goroutineAdapter()
	}
}

func goroutineAdapter() *GranularityAdapter {
	return &GranularityAdapter{
		Mode:       ModeGoroutine,
		ParsePairs: wrapGortPairParser,
		ParseEdges: wrapGortEdgeParser,
	}
}

func functionAdapter() *GranularityAdapter {
	return &GranularityAdapter{
		Mode:       ModeFunction,
		ParsePairs: wrapFuncPairParser,
		ParseEdges: wrapFuncEdgeParser,
	}
}

// --- 解析器包装：将具体解析函数适配为 PairParser/EdgeParser 签名 ---

func wrapGortPairParser(stderr string) ([]ConcurrentPair, []*feedback.OpInfo, error) {
	return wrapGortPairParserContext(context.Background(), stderr)
}

func wrapGortPairParserContext(ctx context.Context, stderr string) ([]ConcurrentPair, []*feedback.OpInfo, error) {
	gortPairs, ops, err := feedback.ParseGortPairsContext(ctx, stderr)
	if err != nil {
		return nil, nil, err
	}
	pairs := make([]ConcurrentPair, len(gortPairs))
	for i, p := range gortPairs {
		if err := ctx.Err(); err != nil {
			return pairs[:i], ops, err
		}
		pairs[i] = p
	}
	return pairs, ops, nil
}

func wrapGortEdgeParser(stderr string) ([]TopologyEdge, error) {
	return wrapGortEdgeParserContext(context.Background(), stderr)
}

func wrapGortEdgeParserContext(ctx context.Context, stderr string) ([]TopologyEdge, error) {
	gortEdges, err := feedback.ParseGortEdgesContext(ctx, stderr)
	edges := make([]TopologyEdge, len(gortEdges))
	for i, e := range gortEdges {
		if err := ctx.Err(); err != nil {
			return edges[:i], err
		}
		edges[i] = e
	}
	return edges, err
}

func wrapFuncPairParser(stderr string) ([]ConcurrentPair, []*feedback.OpInfo, error) {
	return wrapFuncPairParserContext(context.Background(), stderr)
}

func wrapFuncPairParserContext(ctx context.Context, stderr string) ([]ConcurrentPair, []*feedback.OpInfo, error) {
	funcPairs, ops, err := feedback.ParseStdPairsContext(ctx, stderr)
	if err != nil {
		return nil, nil, err
	}
	pairs := make([]ConcurrentPair, len(funcPairs))
	for i, p := range funcPairs {
		if err := ctx.Err(); err != nil {
			return pairs[:i], ops, err
		}
		pairs[i] = p
	}
	return pairs, ops, nil
}

func wrapFuncEdgeParser(stderr string) ([]TopologyEdge, error) {
	return wrapFuncEdgeParserContext(context.Background(), stderr)
}

func wrapFuncEdgeParserContext(ctx context.Context, stderr string) ([]TopologyEdge, error) {
	funcEdges, err := feedback.ParseFuncEdgesContext(ctx, stderr)
	edges := make([]TopologyEdge, len(funcEdges))
	for i, e := range funcEdges {
		if err := ctx.Err(); err != nil {
			return edges[:i], err
		}
		edges[i] = e
	}
	return edges, err
}
