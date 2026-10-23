package feedback

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

const gortEdgePrefix = "[GORT_EDGE]"

// ParseSignals 从 stdout 中解析调度有效性信号（轻量，无需调用栈）
// 返回并发对（pair）和 op 两份独立的信号切片；
// {COVERED}/{TIMEOUT} 在 goroutine 与 function 两种粒度下共用，
// 具体语义由调用方所处的颗粒度模式决定。
//
// 支持格式：
//
//	{COVERED} {id1, id2}
//	{TIMEOUT} {id1, id2}
//	{COVERED_OP} {opId1, opId2}
//	{TIMEOUT_OP} {opId1, opId2}
func ParseSignals(s string) (pairSignals, opSignals []*CoverageSignal) {
	return ParseSignalsContext(context.Background(), s)
}

// ParseSignalsContext 保留原有解析规则，取消时返回已解析的信号。
func ParseSignalsContext(ctx context.Context, s string) (pairSignals, opSignals []*CoverageSignal) {
	if ctx.Err() != nil {
		return
	}
	lines := strings.SplitSeq(s, "\n")
	for line := range lines {
		if ctx.Err() != nil {
			return
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		sig := parseSignal(line)
		if sig == nil {
			continue
		}
		switch sig.Kind {
		case SignalPairCovered, SignalPairTimeout:
			pairSignals = append(pairSignals, sig)
		case SignalOpCovered, SignalOpTimeout:
			opSignals = append(opSignals, sig)
		}
	}
	return
}

// parseSignal 解析单行调度信号
// 格式: {PREFIX} {id1, id2}
func parseSignal(line string) *CoverageSignal {
	var success bool
	var kind SignalKind

	switch {
	case strings.HasPrefix(line, "{COVERED_OP}"):
		success = true
		kind = SignalOpCovered
		line = strings.TrimPrefix(line, "{COVERED_OP}")
	case strings.HasPrefix(line, "{TIMEOUT_OP}"):
		success = false
		kind = SignalOpTimeout
		line = strings.TrimPrefix(line, "{TIMEOUT_OP}")
	case strings.HasPrefix(line, "{COVERED}"):
		success = true
		kind = SignalPairCovered
		line = strings.TrimPrefix(line, "{COVERED}")
	case strings.HasPrefix(line, "{TIMEOUT}"):
		success = false
		kind = SignalPairTimeout
		line = strings.TrimPrefix(line, "{TIMEOUT}")
	default:
		return nil
	}

	// 解析 {id1, id2}
	line = strings.TrimSpace(line)
	line = strings.TrimPrefix(line, "{")
	line = strings.TrimSuffix(line, "}")

	ids := strings.Split(line, ",")
	if len(ids) != 2 {
		return nil
	}

	preID, err1 := strconv.ParseUint(strings.TrimSpace(ids[0]), 10, 64)
	nextID, err2 := strconv.ParseUint(strings.TrimSpace(ids[1]), 10, 64)
	if err1 != nil || err2 != nil {
		return nil
	}

	return &CoverageSignal{
		PreID:   preID,
		NextID:  nextID,
		Success: success,
		Kind:    kind,
	}
}

// ParseStdPairs 从字符串中解析可疑并发对信息和 [FB] 操作日志
// 支持的格式：
//
//	[COVERED] FuncID1,FuncID2|File1:Line1,File2:Line2|Confidence|SourceType;
//	[SUSPECT] FuncID1,FuncID2|File1:Line1,File2:Line2|Confidence|SourceType;
//	[FB]chan: obj=ADDR; opId=ID; gid=ID; op=TYPE;
//	[FB]wg: obj=ADDR; opId=ID; gid=ID; op=TYPE;
func ParseStdPairs(s string) ([]*SuspiciousPairInfo, []*OpInfo, error) {
	return ParseStdPairsContext(context.Background(), s)
}

// ParseStdPairsContext 取消时保留已经完整解析的并发对和操作。
func ParseStdPairsContext(ctx context.Context, s string) ([]*SuspiciousPairInfo, []*OpInfo, error) {
	var results []*SuspiciousPairInfo
	var ops []*OpInfo
	if err := ctx.Err(); err != nil {
		return results, ops, err
	}

	// 按行分割
	lines := strings.SplitSeq(s, "\n")

	for line := range lines {
		if err := ctx.Err(); err != nil {
			return results, ops, err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		// 先尝试解析 [FB] 操作日志
		if strings.HasPrefix(line, "[FB]") {
			if op, err := parseFBOp(line); err == nil && op != nil {
				ops = append(ops, op)
			}
			continue
		}

		if !strings.HasPrefix(line, "[COVERED]") && !strings.HasPrefix(line, "[SUSPECT]") {
			continue
		}
		pair, err := parseSinglePair(line)
		if err != nil {
			// 跳过无法解析的行
			continue
		}
		if pair != nil {
			results = append(results, pair)
		}
	}
	return results, ops, nil
}

// parseSinglePair 解析单行可疑对信息
func parseSinglePair(line string) (*SuspiciousPairInfo, error) {
	// 检查前缀
	var isObserved bool
	if strings.HasPrefix(line, "[COVERED]") {
		isObserved = true
		line = strings.TrimPrefix(line, "[COVERED]")
	} else if strings.HasPrefix(line, "[SUSPECT]") {
		isObserved = false
		line = strings.TrimPrefix(line, "[SUSPECT]")
	} else {
		return nil, fmt.Errorf("invalid prefix: %s", line)
	}

	// 去除前后空格和分号
	line = strings.TrimSpace(line)
	line = strings.TrimSuffix(line, ";")

	// 按 | 分割成三部分
	parts := strings.Split(line, "|")
	if len(parts) != 4 {
		return nil, fmt.Errorf("invalid format: expected 4 parts separated by '|', got %d", len(parts))
	}

	// 第一部分: FuncID1,FuncID2
	funcIDs := strings.Split(parts[0], ",")
	if len(funcIDs) != 2 {
		return nil, fmt.Errorf("invalid function IDs format: %s", parts[0])
	}

	funcID1, err := strconv.ParseUint(strings.TrimSpace(funcIDs[0]), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("invalid FuncID1: %v", err)
	}

	funcID2, err := strconv.ParseUint(strings.TrimSpace(funcIDs[1]), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("invalid FuncID2: %v", err)
	}

	// 第二部分: File1:Line1,File2:Line2
	locations := strings.Split(parts[1], ",")
	if len(locations) != 2 {
		return nil, fmt.Errorf("invalid locations format: %s", parts[1])
	}

	callLoc1, err := parseLocation(locations[0])
	if err != nil {
		return nil, fmt.Errorf("invalid CallLoc1: %v", err)
	}

	callLoc2, err := parseLocation(locations[1])
	if err != nil {
		return nil, fmt.Errorf("invalid CallLoc2: %v", err)
	}

	// 第三部分: Confidence
	confidence, err := strconv.ParseFloat(strings.TrimSpace(parts[2]), 64)
	if err != nil {
		return nil, fmt.Errorf("invalid confidence: %v", err)
	}

	// 第四部分: SourceType
	sourceType := strings.TrimSpace(parts[3])

	return &SuspiciousPairInfo{
		FuncID1:    funcID1,
		FuncID2:    funcID2,
		CallLoc1:   callLoc1,
		CallLoc2:   callLoc2,
		Confidence: confidence,
		SourceType: sourceType,
		IsObserved: isObserved,
	}, nil
}

// parseLocation 解析位置信息 "File:Line"
func parseLocation(locStr string) (CallLocationInfo, error) {
	locStr = strings.TrimSpace(locStr)

	// 找到最后一个冒号的位置（因为文件路径中可能包含盘符如 D:\...）
	lastColonIdx := strings.LastIndex(locStr, ":")
	if lastColonIdx == -1 {
		return CallLocationInfo{}, fmt.Errorf("invalid location format: %s", locStr)
	}

	file := locStr[:lastColonIdx]
	lineStr := locStr[lastColonIdx+1:]

	line, err := strconv.Atoi(lineStr)
	if err != nil {
		return CallLocationInfo{}, fmt.Errorf("invalid line number: %v", err)
	}

	return CallLocationInfo{
		File: file,
		Line: line,
	}, nil
}

// parseFBOp 解析 [FB] 格式的操作日志
// 格式: [FB]chan: obj=ADDR; opId=ID; gid=ID; op=TYPE;
//
//	[FB]wg: obj=ADDR; opId=ID; gid=ID; op=TYPE;
//
// select 中的操作额外带 select=1:
//
//	[FB]chan: obj=ADDR; opId=ID; gid=ID; op=TYPE; select=1;
//
// function 粒度下额外带 fids=外层,...,内层（操作发生时的函数栈）:
//
//	[FB]chan: obj=ADDR; opId=ID; gid=ID; op=TYPE; fids=3,7;
func parseFBOp(line string) (*OpInfo, error) {
	// 去除 [FB] 前缀
	content := strings.TrimPrefix(line, "[FB]")

	// 提取 objKind: "chan:" 或 "wg:"
	var objKind OpKind
	if strings.HasPrefix(content, "chan:") {
		objKind = OpKindChannel
		content = strings.TrimPrefix(content, "chan:")
	} else if strings.HasPrefix(content, "wg:") {
		objKind = OpKindWaitGroup
		content = strings.TrimPrefix(content, "wg:")
	} else {
		return nil, fmt.Errorf("unknown FB object kind: %s", content)
	}

	// 去除末尾分号
	content = strings.TrimSpace(content)
	content = strings.TrimSuffix(content, ";")

	// 按 ";" 分割 key=value 对
	pairs := strings.Split(content, ";")
	op := &OpInfo{ObjKind: objKind}

	for _, pair := range pairs {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		kv := strings.SplitN(pair, "=", 2)
		if len(kv) != 2 {
			continue
		}
		key := strings.TrimSpace(kv[0])
		val := strings.TrimSpace(kv[1])

		switch key {
		case "obj":
			v, err := strconv.ParseUint(val, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("invalid obj: %v", err)
			}
			op.ObjAddr = v
		case "opId":
			v, err := strconv.ParseUint(val, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("invalid opId: %v", err)
			}
			op.OpId = v
		case "gid":
			v, err := strconv.ParseUint(val, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("invalid gid: %v", err)
			}
			op.Gid = v
		case "op":
			op.OpType = OpType(val)
		case "select":
			op.IsSelect = val == "1"
		case "fids":
			for _, idStr := range strings.Split(val, ",") {
				idStr = strings.TrimSpace(idStr)
				if idStr == "" {
					continue
				}
				v, err := strconv.ParseUint(idStr, 10, 64)
				if err != nil {
					return nil, fmt.Errorf("invalid fids: %v", err)
				}
				op.FuncIDs = append(op.FuncIDs, v)
			}
		}
	}

	return op, nil
}

// ParseGortPairs 从stderr解析goroutine并发对信息和[FB]操作日志
// 对标 ParseStdPairs，但返回 GortPairInfo 而非 SuspiciousPairInfo
func ParseGortPairs(s string) ([]*GortPairInfo, []*OpInfo, error) {
	return ParseGortPairsContext(context.Background(), s)
}

// ParseGortPairsContext 取消时保留已经完整解析的并发对和操作。
func ParseGortPairsContext(ctx context.Context, s string) ([]*GortPairInfo, []*OpInfo, error) {
	var results []*GortPairInfo
	var ops []*OpInfo
	if err := ctx.Err(); err != nil {
		return results, ops, err
	}

	lines := strings.SplitSeq(s, "\n")

	for line := range lines {
		if err := ctx.Err(); err != nil {
			return results, ops, err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		if strings.HasPrefix(line, "[FB]") {
			if op, err := parseFBOp(line); err == nil && op != nil {
				ops = append(ops, op)
			}
			continue
		}

		if !strings.HasPrefix(line, "[COVERED]") && !strings.HasPrefix(line, "[SUSPECT]") {
			continue
		}
		pair, err := parseGortPair(line)
		if err != nil {
			continue
		}
		if pair != nil {
			results = append(results, pair)
		}
	}
	return results, ops, nil
}

// ParseGortEdges 从混合控制台输出中解析逐行JSON格式的goroutine父子边。
func ParseGortEdges(s string) ([]*GortEdge, error) {
	return ParseGortEdgesContext(context.Background(), s)
}

// ParseGortEdgesContext 取消时返回已解析的边以及取消原因。
func ParseGortEdgesContext(ctx context.Context, s string) ([]*GortEdge, error) {
	var edges []*GortEdge
	var firstErr error
	if err := ctx.Err(); err != nil {
		return edges, err
	}

	lineNumber := 0
	for line := range strings.SplitSeq(s, "\n") {
		lineNumber++
		if err := ctx.Err(); err != nil {
			return edges, err
		}
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, gortEdgePrefix) {
			continue
		}

		payload := strings.TrimSpace(strings.TrimPrefix(line, gortEdgePrefix))
		var edge GortEdge
		if err := json.Unmarshal([]byte(payload), &edge); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("parse goroutine edge on line %d: %w", lineNumber, err)
			}
			continue
		}
		edges = append(edges, &edge)
	}

	return edges, firstErr
}

const funcEdgePrefix = "[FUNC_EDGE]"

// ParseFuncEdges 从 stderr 解析 JSON 格式的函数调用者-被调用者边。
// 格式: [FUNC_EDGE] {"caller":...,"callee":...,"count":...}
func ParseFuncEdges(s string) ([]*FuncEdge, error) {
	return ParseFuncEdgesContext(context.Background(), s)
}

// ParseFuncEdgesContext 取消时返回已解析的边以及取消原因。
func ParseFuncEdgesContext(ctx context.Context, s string) ([]*FuncEdge, error) {
	var edges []*FuncEdge
	var firstErr error
	if err := ctx.Err(); err != nil {
		return edges, err
	}

	lineNumber := 0
	for line := range strings.SplitSeq(s, "\n") {
		lineNumber++
		if err := ctx.Err(); err != nil {
			return edges, err
		}
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, funcEdgePrefix) {
			continue
		}

		payload := strings.TrimSpace(strings.TrimPrefix(line, funcEdgePrefix))
		var edge FuncEdge
		if err := json.Unmarshal([]byte(payload), &edge); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("parse function edge on line %d: %w", lineNumber, err)
			}
			continue
		}
		edges = append(edges, &edge)
	}

	return edges, firstErr
}

// parseGortPair 解析单行goroutine对信息，返回 GortPairInfo
func parseGortPair(line string) (*GortPairInfo, error) {
	var isObserved bool
	if strings.HasPrefix(line, "[COVERED]") {
		isObserved = true
		line = strings.TrimPrefix(line, "[COVERED]")
	} else if strings.HasPrefix(line, "[SUSPECT]") {
		isObserved = false
		line = strings.TrimPrefix(line, "[SUSPECT]")
	} else {
		return nil, fmt.Errorf("invalid prefix: %s", line)
	}

	line = strings.TrimSpace(line)
	line = strings.TrimSuffix(line, ";")

	parts := strings.Split(line, "|")
	if len(parts) != 4 {
		return nil, fmt.Errorf("invalid format: expected 4 parts, got %d", len(parts))
	}

	ids := strings.Split(parts[0], ",")
	if len(ids) != 2 {
		return nil, fmt.Errorf("invalid goroutine IDs format: %s", parts[0])
	}

	gid1, _ := strconv.ParseUint(strings.TrimSpace(ids[0]), 10, 64)
	gid2, _ := strconv.ParseUint(strings.TrimSpace(ids[1]), 10, 64)

	locations := strings.Split(parts[1], ",")
	if len(locations) != 2 {
		return nil, fmt.Errorf("invalid locations format: %s", parts[1])
	}

	callLoc1, _ := parseLocation(locations[0])
	callLoc2, _ := parseLocation(locations[1])

	confidence, _ := strconv.ParseFloat(strings.TrimSpace(parts[2]), 64)
	sourceType := strings.TrimSpace(parts[3])

	return &GortPairInfo{
		Gid1:       gid1,
		Gid2:       gid2,
		CallLoc1:   callLoc1,
		CallLoc2:   callLoc2,
		Confidence: confidence,
		SourceType: sourceType,
		IsObserved: isObserved,
	}, nil
}
