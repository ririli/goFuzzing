package fuzzer

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"toolkit/pkg/feedback"
)

// Cancel on an exact work checkpoint rather than waiting for wall-clock time.
// This lets the tests distinguish cancellation inside a scan from an entry check.
type corpusCheckpointContext struct {
	context.Context
	done     chan struct{}
	calls    int32
	cancelAt int32
}

func newCorpusCheckpointContext(cancelAt int32) *corpusCheckpointContext {
	return &corpusCheckpointContext{
		Context: context.Background(), done: make(chan struct{}), cancelAt: cancelAt,
	}
}

func (ctx *corpusCheckpointContext) Done() <-chan struct{} {
	if atomic.AddInt32(&ctx.calls, 1) == ctx.cancelAt {
		close(ctx.done)
	}
	return ctx.done
}

func (ctx *corpusCheckpointContext) Err() error {
	select {
	case <-ctx.done:
		return context.Canceled
	default:
		return nil
	}
}

type corpusWaitContext struct {
	context.Context
	calls   int32
	waiting chan struct{}
}

func (ctx *corpusWaitContext) Done() <-chan struct{} {
	// waitLock checks Done twice before TryLock; the third call is its wait.
	if atomic.AddInt32(&ctx.calls, 1) == 3 {
		close(ctx.waiting)
	}
	return ctx.Context.Done()
}

type corpusSessionFixture struct {
	work      *sessionWork
	mu        *sync.RWMutex
	get       func()
	add       func()
	scan      func() bool
	remove    func()
	infer     func() int
	covered   func() int
	suspected func() int
}

func newCorpusSessionFixture(mode string) corpusSessionFixture {
	phase := uint32(1)
	if mode == "function" {
		p := NewCorpusFunc(&phase)
		for i := 0; i < 1000; i++ {
			p.CoveredConPairs[strconv.Itoa(i)] = &feedback.SuspiciousPairInfo{FuncID1: 1, FuncID2: 2}
		}
		p.callers[3] = map[uint64]struct{}{5: {}}
		return corpusSessionFixture{
			work: &p.sessionWork, mu: &p.mu,
			get:    func() { p.Get() },
			add:    func() { p.AddPair([]*feedback.SuspiciousPairInfo{{FuncID1: 3, FuncID2: 4}}) },
			scan:   func() bool { return p.hasSignalPair(p.CoveredConPairs, funcSignalKey(3, 4)) },
			remove: func() { p.removeSignalPairs(p.CoveredConPairs, funcSignalKey(1, 2), nil, nil) },
			infer: func() int {
				return p.inferFromAnchorLocked(&feedback.SuspiciousPairInfo{FuncID1: 3, FuncID2: 4})
			},
			covered:   func() int { return len(p.CoveredConPairs) },
			suspected: func() int { return len(p.SusConPairs) },
		}
	}
	p := NewCorpusGort(&phase)
	for i := 0; i < 1000; i++ {
		p.CoveredConPairs[strconv.Itoa(i)] = &feedback.GortPairInfo{Gid1: 1, Gid2: 2}
	}
	p.parents[3] = map[uint64]struct{}{5: {}}
	return corpusSessionFixture{
		work: &p.sessionWork, mu: &p.mu,
		get:    func() { p.Get() },
		add:    func() { p.AddPair([]*feedback.GortPairInfo{{Gid1: 3, Gid2: 4}}) },
		scan:   func() bool { return p.hasSignalPair(p.CoveredConPairs, gortSignalKey(3, 4)) },
		remove: func() { p.removeSignalPairs(p.CoveredConPairs, gortSignalKey(1, 2), nil, nil) },
		infer: func() int {
			return p.inferFromAnchorLocked(&feedback.GortPairInfo{Gid1: 3, Gid2: 4})
		},
		covered:   func() int { return len(p.CoveredConPairs) },
		suspected: func() int { return len(p.SusConPairs) },
	}
}

func TestCorpusSessionCancelsInternalScans(t *testing.T) {
	for _, mode := range []string{"function", "goroutine"} {
		t.Run(mode, func(t *testing.T) {
			fixture := newCorpusSessionFixture(mode)
			ctx := newCorpusCheckpointContext(8)
			fixture.work.setContext(ctx)
			if fixture.scan() || ctx.calls != 8 {
				t.Fatalf("scan did not stop at its internal checkpoint: calls=%d", ctx.calls)
			}

			fixture = newCorpusSessionFixture(mode)
			ctx = newCorpusCheckpointContext(8)
			fixture.work.setContext(ctx)
			fixture.remove()
			if got := fixture.covered(); got != 993 {
				t.Fatalf("removal continued after cancellation: remaining=%d, want 993", got)
			}
		})
	}
}

func TestCorpusSessionCancelsNestedInference(t *testing.T) {
	for _, mode := range []string{"function", "goroutine"} {
		t.Run(mode, func(t *testing.T) {
			fixture := newCorpusSessionFixture(mode)
			ctx := newCorpusCheckpointContext(8)
			fixture.work.setContext(ctx)
			if fixture.infer() != 0 || fixture.suspected() != 0 {
				t.Fatal("inference added a candidate after its nested scan was canceled")
			}
			if ctx.calls < 8 || ctx.calls > 12 {
				t.Fatalf("nested inference did not stop promptly: calls=%d", ctx.calls)
			}
		})
	}
}

func TestCorpusSessionCancellationReleasesHeldLock(t *testing.T) {
	for _, mode := range []string{"function", "goroutine"} {
		t.Run(mode, func(t *testing.T) {
			fixture := newCorpusSessionFixture(mode)
			ctx := newCorpusCheckpointContext(8)
			fixture.work.setContext(ctx)
			fixture.add()
			if !fixture.mu.TryLock() {
				t.Fatal("corpus retained its lock after cancellation inside AddPair")
			}
			fixture.mu.Unlock()
			if ctx.calls < 8 || fixture.suspected() != 0 {
				t.Fatal("AddPair did not stop inside its scan")
			}
		})
	}
}

func TestCorpusSessionCancellationStopsLockWait(t *testing.T) {
	for _, mode := range []string{"function", "goroutine"} {
		t.Run(mode, func(t *testing.T) {
			fixture := newCorpusSessionFixture(mode)
			base, cancel := context.WithCancel(context.Background())
			defer cancel()
			ctx := &corpusWaitContext{Context: base, waiting: make(chan struct{})}
			fixture.work.setContext(ctx)
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			done := make(chan struct{})
			go func() {
				fixture.get()
				close(done)
			}()
			select {
			case <-ctx.waiting:
			case <-time.After(time.Second):
				t.Fatal("corpus did not begin waiting for its occupied lock")
			}
			cancel()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("corpus remained blocked on its lock after session cancellation")
			}
		})
	}
}
