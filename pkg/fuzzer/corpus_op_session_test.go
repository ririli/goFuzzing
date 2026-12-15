package fuzzer

import (
	"context"
	"testing"

	"toolkit/pkg/feedback"
)

// opCancelOnCheck makes cancellation deterministic inside CPU work, without
// depending on scheduler timing or allocating a large Cartesian product.
type opCancelOnCheck struct {
	context.Context
	done         chan struct{}
	checks       int
	cancelAt     int
	shouldCancel func() bool
}

func newOpCancelOnCheck(cancelAt int) *opCancelOnCheck {
	return &opCancelOnCheck{
		Context: context.Background(), done: make(chan struct{}), cancelAt: cancelAt,
	}
}

func (c *opCancelOnCheck) Done() <-chan struct{} {
	c.checks++
	if c.checks == c.cancelAt || c.shouldCancel != nil && c.shouldCancel() {
		select {
		case <-c.done:
		default:
			close(c.done)
		}
	}
	return c.done
}

func (c *opCancelOnCheck) Err() error {
	select {
	case <-c.done:
		return context.Canceled
	default:
		return nil
	}
}

func TestCorpusOpSessionCancelDuringMatching(t *testing.T) {
	for _, tc := range []struct {
		name       string
		outerCount int
		innerCount int
		wantPairs  int
	}{
		{name: "inner loop", outerCount: 1, innerCount: 100, wantPairs: 5},
		{name: "outer loop", outerCount: 100, innerCount: 1, wantPairs: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			co := NewCorpusOp(new(uint32))
			ops1 := make([]*feedback.OpInfo, tc.outerCount)
			for i := range ops1 {
				ops1[i] = makeOpInfo(uint64(i+1), 10, 0x100, feedback.OpTypeClose, feedback.OpKindChannel)
			}
			ops2 := make([]*feedback.OpInfo, tc.innerCount)
			for i := range ops2 {
				ops2[i] = makeOpInfo(uint64(i+101), 20, 0x100, feedback.OpTypeSend, feedback.OpKindChannel)
			}

			ctx := newOpCancelOnCheck(0)
			ctx.shouldCancel = func() bool { return len(co.SusConPairs) >= tc.wantPairs }
			co.setContext(ctx)
			co.generateFromOps(ops1, ops2, make(map[string]struct{}))

			if ctx.Err() != context.Canceled {
				t.Fatal("enumeration did not reach the cancellation checkpoint")
			}
			if got := len(co.SusConPairs); got != tc.wantPairs {
				t.Fatalf("generated %d pairs, want %d before cancellation", got, tc.wantPairs)
			}
		})
	}
}

func TestCorpusOpSessionCanceledGenerationReleasesLock(t *testing.T) {
	phase := uint32(1)
	co := NewCorpusOp(&phase)
	closeOp := makeOpInfo(1, 10, 0x100, feedback.OpTypeClose, feedback.OpKindChannel)
	closeOp.FuncIDs = []uint64{11}
	ops := []*feedback.OpInfo{closeOp}
	for i := 0; i < 128; i++ {
		sendOp := makeOpInfo(uint64(i+2), 20, 0x100, feedback.OpTypeSend, feedback.OpKindChannel)
		sendOp.FuncIDs = []uint64{22}
		ops = append(ops, sendOp)
	}
	co.Add(ops)
	cf := NewCorpusFunc(&phase)
	pair := &feedback.SuspiciousPairInfo{FuncID1: 11, FuncID2: 22}
	cf.CoveredConPairs[pair.PairKey()] = pair
	ctx := newOpCancelOnCheck(0)
	ctx.shouldCancel = func() bool { return len(co.SusConPairs) >= 17 }
	co.setContext(ctx)

	co.TryEndPreExecForFunc(cf)

	if ctx.Err() != context.Canceled {
		t.Fatal("function OP generation did not reach cancellation")
	}
	if got := len(co.SusConPairs); got == 0 || got >= 128 {
		t.Fatalf("expected cancellation inside pair enumeration, got %d of 128 pairs", got)
	}
	if co.generated {
		t.Fatal("canceled generation must not be marked complete")
	}
	if len(co.TryPairs) != 0 {
		t.Fatal("canceled generation must not dispatch incomplete pairs")
	}
	if !co.mu.TryLock() {
		t.Fatal("canceled generation retained the corpus lock")
	}
	co.mu.Unlock()
}

func TestCorpusOpSessionRetainsFunctionAndSelectSemantics(t *testing.T) {
	phase := uint32(1)
	co := NewCorpusOp(&phase)
	co.setContext(context.Background())
	ops := []*feedback.OpInfo{
		{OpId: 1, Gid: 10, ObjAddr: 0x100, OpType: feedback.OpTypeClose, ObjKind: feedback.OpKindChannel, FuncIDs: []uint64{0, 11, 101}},
		{OpId: 2, Gid: 20, ObjAddr: 0x100, OpType: feedback.OpTypeClose, ObjKind: feedback.OpKindChannel, FuncIDs: []uint64{22, 202}},
		{OpId: 3, Gid: 20, ObjAddr: 0x100, OpType: feedback.OpTypeSend, ObjKind: feedback.OpKindChannel, FuncIDs: []uint64{22, 202}, IsSelect: true},
		{OpId: 4, Gid: 20, ObjAddr: 0x100, OpType: feedback.OpTypeSend, ObjKind: feedback.OpKindChannel, FuncIDs: []uint64{22, 202}},
		{OpId: 5, Gid: 10, ObjAddr: 0x200, OpType: feedback.OpTypeDone, ObjKind: feedback.OpKindWaitGroup, FuncIDs: []uint64{11, 101}},
		{OpId: 6, Gid: 20, ObjAddr: 0x200, OpType: feedback.OpTypeAdd, ObjKind: feedback.OpKindWaitGroup, FuncIDs: []uint64{22, 202}},
		{OpId: 7, Gid: 10, ObjAddr: 0x300, OpType: feedback.OpTypeClose, ObjKind: feedback.OpKindChannel, FuncIDs: []uint64{11, 101}, IsSelect: true},
		{OpId: 8, Gid: 20, ObjAddr: 0x300, OpType: feedback.OpTypeSend, ObjKind: feedback.OpKindChannel, FuncIDs: []uint64{22, 202}},
	}
	co.Add(ops)
	if len(co.byFunc[11]) != 3 || len(co.byFunc[101]) != 3 || len(co.byFunc[22]) != 5 || len(co.byFunc[202]) != 5 {
		t.Fatal("operations must remain indexed under every nonzero stack FuncID")
	}
	if _, exists := co.byFunc[0]; exists {
		t.Fatal("zero FuncID must remain excluded")
	}
	cf := NewCorpusFunc(&phase)
	for _, pair := range []*feedback.SuspiciousPairInfo{
		{FuncID1: 11, FuncID2: 22},
		{FuncID1: 101, FuncID2: 202},
	} {
		cf.CoveredConPairs[pair.PairKey()] = pair
	}
	co.selectNum = 5

	co.TryEndPreExecForFunc(cf)

	want := map[string]struct{}{
		"close-before-close-256-1-2": {},
		"close-before-close-256-2-1": {},
		"close-before-send-256-1-4":  {},
		"done-before-add-512-5-6":    {},
		"close-before-send-768-7-8":  {},
	}
	if len(co.SusConPairs) != len(want) {
		t.Fatalf("candidate count = %d, want %d", len(co.SusConPairs), len(want))
	}
	for key := range want {
		if _, found := co.SusConPairs[key]; !found {
			t.Errorf("missing original candidate %s", key)
		}
	}
	if !co.generated {
		t.Fatal("uncanceled generation must complete")
	}
	first, second := co.Get(), co.Get()
	if first == nil || second == nil || len(first.TryPair) != 4 || len(second.TryPair) != 1 {
		t.Fatal("reverse dependencies must be dispatched in separate child processes")
	}
}
