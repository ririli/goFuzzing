package feedback

import (
	"strings"
	"testing"
)

func TestParseFBOp_ChannelSend(t *testing.T) {
	line := "[FB]chan: obj=1234; opId=5; gid=10; op=send;"
	op, err := parseFBOp(line)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if op.ObjKind != OpKindChannel {
		t.Errorf("ObjKind = %q, want %q", op.ObjKind, OpKindChannel)
	}
	if op.ObjAddr != 1234 {
		t.Errorf("ObjAddr = %d, want %d", op.ObjAddr, 1234)
	}
	if op.OpId != 5 {
		t.Errorf("OpId = %d, want %d", op.OpId, 5)
	}
	if op.Gid != 10 {
		t.Errorf("Gid = %d, want %d", op.Gid, 10)
	}
	if op.OpType != OpTypeSend {
		t.Errorf("OpType = %q, want %q", op.OpType, OpTypeSend)
	}
}

func TestParseFBOp_ChannelClose(t *testing.T) {
	line := "[FB]chan: obj=42; opId=1; gid=2; op=close;"
	op, err := parseFBOp(line)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if op.ObjKind != OpKindChannel {
		t.Errorf("ObjKind = %q, want %q", op.ObjKind, OpKindChannel)
	}
	if op.OpType != OpTypeClose {
		t.Errorf("OpType = %q, want %q", op.OpType, OpTypeClose)
	}
}

func TestParseFBOp_WaitGroupAdd(t *testing.T) {
	line := "[FB]wg: obj=5678; opId=8; gid=12; op=add;"
	op, err := parseFBOp(line)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if op.ObjKind != OpKindWaitGroup {
		t.Errorf("ObjKind = %q, want %q", op.ObjKind, OpKindWaitGroup)
	}
	if op.ObjAddr != 5678 {
		t.Errorf("ObjAddr = %d, want %d", op.ObjAddr, 5678)
	}
	if op.OpId != 8 {
		t.Errorf("OpId = %d, want %d", op.OpId, 8)
	}
	if op.Gid != 12 {
		t.Errorf("Gid = %d, want %d", op.Gid, 12)
	}
	if op.OpType != OpTypeAdd {
		t.Errorf("OpType = %q, want %q", op.OpType, OpTypeAdd)
	}
}

func TestParseFBOp_WaitGroupDone(t *testing.T) {
	line := "[FB]wg: obj=7777; opId=9; gid=15; op=done;"
	op, err := parseFBOp(line)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if op.ObjKind != OpKindWaitGroup {
		t.Errorf("ObjKind = %q, want %q", op.ObjKind, OpKindWaitGroup)
	}
	if op.OpType != OpTypeDone {
		t.Errorf("OpType = %q, want %q", op.OpType, OpTypeDone)
	}
}

func TestParseFBOp_LargeIDs(t *testing.T) {
	line := "[FB]chan: obj=987842478084; opId=987842478097; gid=987842478084; op=send;"
	op, err := parseFBOp(line)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if op.ObjAddr != 987842478084 {
		t.Errorf("ObjAddr = %d, want %d", op.ObjAddr, 987842478084)
	}
	if op.OpId != 987842478097 {
		t.Errorf("OpId = %d, want %d", op.OpId, 987842478097)
	}
	if op.Gid != 987842478084 {
		t.Errorf("Gid = %d, want %d", op.Gid, 987842478084)
	}
	if op.OpType != OpTypeSend {
		t.Errorf("OpType = %q, want %q", op.OpType, OpTypeSend)
	}
}

func TestParseFBOp_NoTrailingSemicolon(t *testing.T) {
	// 无尾部分号，容许解析
	line := "[FB]chan: obj=100; opId=1; gid=2; op=send"
	op, err := parseFBOp(line)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if op.OpType != OpTypeSend {
		t.Errorf("OpType = %q, want %q", op.OpType, OpTypeSend)
	}
	if op.OpId != 1 {
		t.Errorf("OpId = %d, want %d", op.OpId, 1)
	}
}

func TestParseFBOp_InvalidObjKind(t *testing.T) {
	line := "[FB]unknown: obj=100; opId=1; gid=2; op=send;"
	_, err := parseFBOp(line)
	if err == nil {
		t.Error("expected error for unknown object kind, got nil")
	}
}

func TestParseFBOp_NotFBPrefix(t *testing.T) {
	line := "[COVERED] 1,2|a.go:10,b.go:20|1.00|observed;"
	_, err := parseFBOp(line)
	if err == nil {
		t.Error("expected error for non-FB line, got nil")
	}
}

func TestParseFBOpIgnoresLegacyFields(t *testing.T) {
	op, err := parseFBOp("[FB]chan: obj=42; opId=1; gid=10; op=send; select=1; fids=3,7;")
	if err != nil || op.Gid != 10 || op.OpId != 1 || !op.IsSelect {
		t.Fatalf("%+v: %v", op, err)
	}
}
func TestParseGortEdges_MixedOutput(t *testing.T) {
	input := strings.Join([]string{
		"test log before protocol output",
		`[GORT_EDGE] {"parent":0,"child":10,"count":2}`,
		"[COVERED] 10,20|a.go:1,b.go:2|1.00|observed;",
		`[GORT_EDGE] {"parent":10,"child":20,"count":1}`,
	}, "\n")

	edges, err := ParseGortEdges(input)
	if err != nil {
		t.Fatalf("ParseGortEdges() error = %v", err)
	}
	if len(edges) != 2 {
		t.Fatalf("len(edges) = %d, want 2", len(edges))
	}
	if got := *edges[0]; got != (GortEdge{ParentGid: 0, ChildGid: 10, Count: 2}) {
		t.Errorf("edges[0] = %+v", got)
	}
	if got := *edges[1]; got != (GortEdge{ParentGid: 10, ChildGid: 20, Count: 1}) {
		t.Errorf("edges[1] = %+v", got)
	}
}

func TestParseGortEdges_ReturnsValidEdgesWithProtocolError(t *testing.T) {
	input := strings.Join([]string{
		`[GORT_EDGE] {"parent":0,"child":10,"count":2}`,
		"[GORT_EDGE] not-json",
		`[GORT_EDGE] {"parent":10,"child":20,"count":1}`,
	}, "\n")

	edges, err := ParseGortEdges(input)
	if err == nil {
		t.Fatal("ParseGortEdges() error = nil, want protocol error")
	}
	if len(edges) != 2 {
		t.Fatalf("len(edges) = %d, want 2", len(edges))
	}
	if edges[0].ChildGid != 10 || edges[1].ChildGid != 20 {
		t.Fatalf("edges = %+v", edges)
	}
}

func TestParseGortEdges_NoEdges(t *testing.T) {
	edges, err := ParseGortEdges("ordinary output\n[COVERED] 1,2|a.go:1,b.go:2|1.00|observed;")
	if err != nil {
		t.Fatalf("ParseGortEdges() error = %v", err)
	}
	if len(edges) != 0 {
		t.Fatalf("len(edges) = %d, want 0", len(edges))
	}
}

// ---------- ParseGortPairs ----------

func TestParseGortPairs_Mixed(t *testing.T) {
	input := strings.Join([]string{
		"[COVERED] 10,20|main.go:5,main.go:9|1.00|observed;",
		"[SUSPECT] 10,30|main.go:5,main.go:12|0.50|inferred_sibling;",
		"[FB]chan: obj=1234; opId=5; gid=10; op=send;",
		"noise line",
	}, "\n")

	pairs, ops, err := ParseGortPairs(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(pairs) != 2 {
		t.Fatalf("len(pairs) = %d, want 2", len(pairs))
	}
	if pairs[0].Gid1 != 10 || pairs[0].Gid2 != 20 || !pairs[0].IsObserved {
		t.Errorf("pairs[0] = %+v", pairs[0])
	}
	if pairs[1].SourceType != "inferred_sibling" || pairs[1].IsObserved {
		t.Errorf("pairs[1] = %+v", pairs[1])
	}
	if len(ops) != 1 || ops[0].OpId != 5 || ops[0].Gid != 10 {
		t.Fatalf("ops = %+v, want one op with opId=5 gid=10", ops)
	}
}

func TestParseGortPairs_Empty(t *testing.T) {
	pairs, ops, err := ParseGortPairs("")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(pairs) != 0 || len(ops) != 0 {
		t.Fatalf("ParseGortPairs(\"\") = %d pairs, %d ops; want 0, 0", len(pairs), len(ops))
	}
}

// ---------- ParseSignals ----------

func TestParseSignals_PairAndOpSplits(t *testing.T) {
	input := strings.Join([]string{
		"{COVERED} {10, 20}",
		"{TIMEOUT} {30, 40}",
		"{COVERED_OP} {5, 6}",
		"{TIMEOUT_OP} {7, 8}",
		"noise",
	}, "\n")

	pairSignals, opSignals := ParseSignals(input)
	if len(pairSignals) != 2 || len(opSignals) != 2 {
		t.Fatalf("ParseSignals() = %d pair, %d op signals; want 2, 2", len(pairSignals), len(opSignals))
	}
	if pairSignals[0].Kind != SignalPairCovered || !pairSignals[0].Success {
		t.Errorf("pairSignals[0] = %+v", pairSignals[0])
	}
	if pairSignals[1].Kind != SignalPairTimeout || pairSignals[1].Success {
		t.Errorf("pairSignals[1] = %+v", pairSignals[1])
	}
	if pairSignals[0].PreID != 10 || pairSignals[0].NextID != 20 {
		t.Errorf("pairSignals[0] ids = (%d,%d), want (10,20)", pairSignals[0].PreID, pairSignals[0].NextID)
	}
	if opSignals[0].Kind != SignalOpCovered || opSignals[1].Kind != SignalOpTimeout {
		t.Errorf("op signal kinds = %q/%q", opSignals[0].Kind, opSignals[1].Kind)
	}
}
