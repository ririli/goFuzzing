package fuzzer

import (
	"context"
	"math/rand"
	"sort"
	"sync"
	"time"
)

// sessionWork only interrupts work after the session has ended. It does not
// limit candidates or change their ordering. Bind it before starting workers;
// its zero value keeps the existing standalone corpus APIs unlimited.
type sessionWork struct {
	ctx context.Context
	rng *rand.Rand
}

// setRandom switches candidate selection from feedback ranking to a uniform
// draw. A fixed seed makes the selected set reproducible.
func (w *sessionWork) setRandom(seed int64) {
	w.rng = rand.New(rand.NewSource(seed))
}

// selectPairs is the single selection entry point for both pair corpora.
func selectPairs[P any](work *sessionWork, pairs map[string]P, count int, score func(string) float64) ([]scoredPair[P], bool) {
	if work.rng != nil {
		return randomPairs(work, pairs, count)
	}
	return topPairs(work, pairs, count, score)
}

func randomPairs[P any](work *sessionWork, pairs map[string]P, count int) ([]scoredPair[P], bool) {
	if work.canceled() {
		return nil, false
	}
	if count > len(pairs) {
		count = len(pairs)
	}
	if count <= 0 {
		return nil, true
	}
	keys := make([]string, 0, len(pairs))
	for key := range pairs {
		if work.canceled() {
			return nil, false
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	order := work.rng.Perm(len(keys))
	selected := make([]scoredPair[P], 0, count)
	for _, index := range order[:count] {
		key := keys[index]
		selected = append(selected, scoredPair[P]{key: key, pair: pairs[key]})
	}
	return selected, true
}

func (w *sessionWork) setContext(ctx context.Context) {
	w.ctx = ctx
}

func (w *sessionWork) canceled() bool {
	if w.ctx == nil {
		return false
	}
	select {
	case <-w.ctx.Done():
		return true
	default:
		return false
	}
}

func (w *sessionWork) lock(mu *sync.RWMutex) bool {
	return w.waitLock(mu.Lock, mu.TryLock)
}

func (w *sessionWork) rlock(mu *sync.RWMutex) bool {
	return w.waitLock(mu.RLock, mu.TryRLock)
}

func (w *sessionWork) waitLock(lock func(), tryLock func() bool) bool {
	if w.ctx == nil || w.ctx.Done() == nil {
		lock()
		return true
	}
	if w.canceled() {
		return false
	}
	if tryLock() {
		return true
	}
	// Mutex waits cannot select on cancellation. Retry only when contended;
	// never leave a goroutine behind to acquire a lock after the session exits.
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-w.ctx.Done():
			return false
		case <-tick.C:
			if w.canceled() {
				return false
			}
			if tryLock() {
				return true
			}
		}
	}
}

type canceledSort struct{}

// sort uses the original sort.Slice algorithm and comparison. A private
// sentinel unwinds only this sort when canceled; all other panics propagate.
// Callers discard the unfinished refill and release their locks on return.
func (w *sessionWork) sort(values interface{}, less func(i, j int) bool) (complete bool) {
	if w.canceled() {
		return false
	}
	if w.ctx == nil || w.ctx.Done() == nil {
		sort.Slice(values, less)
		return true
	}
	defer func() {
		if value := recover(); value != nil {
			if _, canceled := value.(canceledSort); !canceled {
				panic(value)
			}
		}
	}()
	sort.Slice(values, func(i, j int) bool {
		if w.canceled() {
			panic(canceledSort{})
		}
		return less(i, j)
	})
	return !w.canceled()
}

func newFuzzSession(start time.Time, maxFuzzTime int) (context.Context, context.CancelFunc) {
	if maxFuzzTime > 0 {
		return context.WithDeadline(context.Background(), start.Add(time.Duration(maxFuzzTime)*time.Second))
	}
	return context.WithCancel(context.Background())
}
