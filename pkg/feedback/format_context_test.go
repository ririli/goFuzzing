package feedback

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

type parserCancelContext struct {
	context.Context
	cancel context.CancelFunc
	checks int
	limit  int
}

func (c *parserCancelContext) Err() error {
	c.checks++
	if c.checks > c.limit {
		c.cancel()
	}
	return c.Context.Err()
}

func cancelParserAfter(checks int) *parserCancelContext {
	ctx, cancel := context.WithCancel(context.Background())
	return &parserCancelContext{Context: ctx, cancel: cancel, limit: checks}
}

func TestFeedbackParsersContextEquivalent(t *testing.T) {
	input := strings.Join([]string{
		"noise",
		"[COVERED] 10,20|D:/work/a.go:1,b.go:2|1.0|observed;",
		"[SUSPECT] 20,30|:2,:3|0.5|inferred;",
		"[FB]chan: obj=42; opId=1; gid=10; op=send; select=1; fids=3,7;",
		"{COVERED} {10, 20}",
		"{TIMEOUT_OP} {1, 2}",
		`[GORT_EDGE] {"parent":0,"child":10,"count":2}`,
		"[GORT_EDGE] invalid-json",
		`[FUNC_EDGE] {"caller":3,"callee":7,"count":1}`,
		"[FUNC_EDGE] invalid-json",
	}, "\n")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	wantSignals, wantOpSignals := ParseSignals(input)
	gotSignals, gotOpSignals := ParseSignalsContext(ctx, input)
	if !reflect.DeepEqual(gotSignals, wantSignals) || !reflect.DeepEqual(gotOpSignals, wantOpSignals) {
		t.Fatal("context changed signal parsing")
	}
	wantStd, wantOps, wantErr := ParseStdPairs(input)
	gotStd, gotOps, gotErr := ParseStdPairsContext(ctx, input)
	if !reflect.DeepEqual(gotStd, wantStd) || !reflect.DeepEqual(gotOps, wantOps) || !reflect.DeepEqual(gotErr, wantErr) {
		t.Fatal("context changed function pair/operation parsing")
	}
	wantGort, wantOps, wantErr := ParseGortPairs(input)
	gotGort, gotOps, gotErr := ParseGortPairsContext(ctx, input)
	if !reflect.DeepEqual(gotGort, wantGort) || !reflect.DeepEqual(gotOps, wantOps) || !reflect.DeepEqual(gotErr, wantErr) {
		t.Fatal("context changed goroutine pair/operation parsing")
	}
	wantGortEdges, wantErr := ParseGortEdges(input)
	gotGortEdges, gotErr := ParseGortEdgesContext(ctx, input)
	if !reflect.DeepEqual(gotGortEdges, wantGortEdges) || gotErr.Error() != wantErr.Error() {
		t.Fatal("context changed goroutine edge/error parsing")
	}
	wantFuncEdges, wantErr := ParseFuncEdges(input)
	gotFuncEdges, gotErr := ParseFuncEdgesContext(ctx, input)
	if !reflect.DeepEqual(gotFuncEdges, wantFuncEdges) || gotErr.Error() != wantErr.Error() {
		t.Fatal("context changed function edge/error parsing")
	}
}

func TestFeedbackParsersCancelDuringLineScan(t *testing.T) {
	// Cancellation is deterministic: entry and first-line checks pass,
	// then the second-line check cancels before scanning the long suffix.
	suffix := strings.Repeat("ordinary output\n", 10000)
	t.Run("signals", func(t *testing.T) {
		ctx := cancelParserAfter(2)
		defer ctx.cancel()
		pairs, ops := ParseSignalsContext(ctx, "{COVERED} {1, 2}\n"+suffix)
		if len(pairs) != 1 || len(ops) != 0 || !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatalf("got %d pairs, %d ops, cancellation=%v", len(pairs), len(ops), ctx.Err())
		}
	})
	t.Run("function pairs", func(t *testing.T) {
		ctx := cancelParserAfter(2)
		defer ctx.cancel()
		pairs, ops, err := ParseStdPairsContext(ctx, "[COVERED] 1,2|:1,:2|1|observed;\n"+suffix)
		if len(pairs) != 1 || len(ops) != 0 || !errors.Is(err, context.Canceled) {
			t.Fatalf("got %d pairs, %d ops, error=%v", len(pairs), len(ops), err)
		}
	})
	t.Run("goroutine pairs", func(t *testing.T) {
		ctx := cancelParserAfter(2)
		defer ctx.cancel()
		pairs, ops, err := ParseGortPairsContext(ctx, "[COVERED] 1,2|a.go:1,b.go:2|1|observed;\n"+suffix)
		if len(pairs) != 1 || len(ops) != 0 || !errors.Is(err, context.Canceled) {
			t.Fatalf("got %d pairs, %d ops, error=%v", len(pairs), len(ops), err)
		}
	})
	t.Run("goroutine edges", func(t *testing.T) {
		ctx := cancelParserAfter(2)
		defer ctx.cancel()
		edges, err := ParseGortEdgesContext(ctx, "[GORT_EDGE] {\"parent\":0,\"child\":1,\"count\":1}\n"+suffix)
		if len(edges) != 1 || !errors.Is(err, context.Canceled) {
			t.Fatalf("got %d edges, error=%v", len(edges), err)
		}
	})
	t.Run("function edges", func(t *testing.T) {
		ctx := cancelParserAfter(2)
		defer ctx.cancel()
		edges, err := ParseFuncEdgesContext(ctx, "[FUNC_EDGE] {\"caller\":1,\"callee\":2,\"count\":1}\n"+suffix)
		if len(edges) != 1 || !errors.Is(err, context.Canceled) {
			t.Fatalf("got %d edges, error=%v", len(edges), err)
		}
	})
}
