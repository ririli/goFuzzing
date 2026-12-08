package fuzzer

import (
	"context"
	"sync"

	"toolkit/internal/aftergo"
)

type spawnCorpus struct {
	sessionWork
	mu       sync.RWMutex
	attempts map[aftergo.Target]entryAttempt
	pending  map[string]aftergo.Target
}

func newSpawnCorpus(ctx context.Context) *spawnCorpus {
	return &spawnCorpus{
		sessionWork: sessionWork{ctx: ctx},
		attempts:    make(map[aftergo.Target]entryAttempt),
		pending:     make(map[string]aftergo.Target),
	}
}

func (p *spawnCorpus) add(target aftergo.Target) {
	if target.EntryPath == "" || !p.lock(&p.mu) {
		return
	}
	defer p.mu.Unlock()
	if _, seen := p.attempts[target]; !seen {
		p.attempts[target] = entryAttempt{}
		p.pending[target.String()] = target
	}
}

func (p *spawnCorpus) count() int {
	if !p.rlock(&p.mu) {
		return 0
	}
	defer p.mu.RUnlock()
	return len(p.attempts)
}

func (p *spawnCorpus) get() *aftergo.Target {
	if !p.lock(&p.mu) {
		return nil
	}
	defer p.mu.Unlock()
	selected, ok := selectPairs(&p.sessionWork, p.pending, 1, func(key string) float64 {
		attempt := p.attempts[p.pending[key]]
		return -float64(attempt.count + 2*attempt.timeouts)
	})
	if !ok || len(selected) == 0 {
		return nil
	}
	target := selected[0].pair
	delete(p.pending, selected[0].key)
	attempt := p.attempts[target]
	attempt.count++
	attempt.inFlight = true
	p.attempts[target] = attempt
	return &target
}

func (p *spawnCorpus) apply(target aftergo.Target, status string) bool {
	if !p.lock(&p.mu) {
		return false
	}
	defer p.mu.Unlock()
	attempt := p.attempts[target]
	if !attempt.inFlight {
		return false
	}
	attempt.inFlight = false
	if status == aftergo.Timeout {
		attempt.timeouts++
	}
	p.attempts[target] = attempt
	if status != aftergo.Covered && attempt.count < gortMaxTimeouts {
		p.pending[target.String()] = target
	}
	return status == aftergo.Covered
}
