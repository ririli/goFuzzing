package fuzzer

import (
	"testing"

	"toolkit/pkg/feedback"
)

// ---------- ParsePairs ----------

const gortStderrSample = "" +
	"[COVERED] 10,20|main.go:5,main.go:9|1.00|observed;\n" +
	"[SUSPECT] 10,30|main.go:5,main.go:12|0.50|inferred_sibling;\n" +
	"[FB]chan: obj=1234; opId=5; gid=10; op=send;\n"

func TestParsePairs_Goroutine(t *testing.T) {
	pairs, ops, err := feedback.ParseGortPairs(gortStderrSample)
	if err != nil {
		t.Fatalf("ParsePairs() error = %v", err)
	}
	if len(pairs) != 2 || len(ops) != 1 {
		t.Fatalf("ParsePairs() = %d pairs, %d ops; want 2, 1", len(pairs), len(ops))
	}
	gp := pairs[0]
	if gp.Gid1 != 10 || gp.Gid2 != 20 || !gp.IsObserved {
		t.Errorf("parsed gort pair = (%d,%d observed=%v), want (10,20,true)",
			gp.Gid1, gp.Gid2, gp.IsObserved)
	}
	if ops[0].OpId != 5 || ops[0].Gid != 10 {
		t.Errorf("parsed op = opId:%d gid:%d, want 5/10", ops[0].OpId, ops[0].Gid)
	}
}

func TestParseEdges_Goroutine(t *testing.T) {
	stderr := "[GORT_EDGE] {\"parent\":0,\"child\":10,\"count\":2}\n" +
		"some noise line\n"
	edges, err := feedback.ParseGortEdges(stderr)
	if err != nil {
		t.Fatalf("ParseEdges() error = %v", err)
	}
	if len(edges) != 1 {
		t.Fatalf("ParseEdges() = %d edges, want 1", len(edges))
	}
	if edges[0].ParentGid != 0 || edges[0].ChildGid != 10 || edges[0].Count != 2 {
		t.Errorf("parsed edge = (%d->%d x%d), want (0->10 x2)",
			edges[0].ParentGid, edges[0].ChildGid, edges[0].Count)
	}
}

func TestOnPreExecEnd_GoroutineGeneratesOpPairs(t *testing.T) {
	var phase uint32 = 1
	cg := NewCorpusGort(&phase)
	co := NewCorpusOp(&phase)

	// gid=1 上有 close，gid=2 上有 send，操作同一对象 → close-before-send 危险对
	co.Add([]*feedback.OpInfo{
		{OpId: 1, Gid: 1, ObjAddr: 0x100, OpType: feedback.OpTypeClose, ObjKind: feedback.OpKindChannel},
		{OpId: 2, Gid: 2, ObjAddr: 0x100, OpType: feedback.OpTypeSend, ObjKind: feedback.OpKindChannel},
	})

	covered := &feedback.GortPairInfo{Gid1: 1, Gid2: 2, Confidence: 1, IsObserved: true}
	cg.CoveredConPairs[feedback.GortPairKey(covered)] = covered

	cg.OnPreExecEnd(co)

	if !co.generated {
		t.Fatal("goroutine mode should mark OP corpus as generated")
	}
	if len(co.SusConPairs) != 1 {
		t.Fatalf("SusConPairs = %d, want 1 close-before-send pair", len(co.SusConPairs))
	}
	for _, p := range co.SusConPairs {
		if p.Danger != feedback.DangerCloseBeforeSend {
			t.Errorf("danger = %q, want %q", p.Danger, feedback.DangerCloseBeforeSend)
		}
	}
}

func TestOnPreExecEnd_PhaseZeroIsNoop(t *testing.T) {
	var phase uint32 = 0
	cg := NewCorpusGort(&phase)
	co := NewCorpusOp(&phase)

	cg.OnPreExecEnd(co)

	if co.generated {
		t.Error("OnPreExecEnd must not generate before phase transition")
	}
}
