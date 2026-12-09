package fuzzer

import (
	"context"
	"sync"

	"toolkit/internal/aftergo"
	"toolkit/internal/inference"
)

type spawnCorpus struct {
	sessionWork
	mu         sync.RWMutex
	coverage   *pairCoverage
	attempts   map[aftergo.Target]entryAttempt
	pending    map[string]aftergo.Target
	confidence map[aftergo.Target]float64
}

func newSpawnCorpus(ctx context.Context) *spawnCorpus {
	return &spawnCorpus{
		sessionWork: sessionWork{ctx: ctx},
		attempts:    make(map[aftergo.Target]entryAttempt),
		pending:     make(map[string]aftergo.Target),
		confidence:  make(map[aftergo.Target]float64),
	}
}

func (p *spawnCorpus) add(target aftergo.Target, confidence float64, rule inference.Rule) {
	if target.EntryPath == "" || !p.lock(&p.mu) {
		return
	}
	defer p.mu.Unlock()
	p.coverage.generateAfter(target, rule)
	p.confidence[target] = max(p.confidence[target], confidence)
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
		return p.weight(p.pending[key])
	})
	if !ok || len(selected) == 0 {
		return nil
	}
	target := selected[0].pair
	p.dispatch(selected[0].key, target)
	return &target
}

func (p *spawnCorpus) weight(target aftergo.Target) float64 {
	attempt := p.attempts[target]
	return gortPairWeight(p.confidence[target], uint64(attempt.count), attempt.timeouts)
}

func (p *spawnCorpus) dispatch(key string, target aftergo.Target) {
	delete(p.pending, key)
	attempt := p.attempts[target]
	attempt.count++
	attempt.inFlight = true
	p.attempts[target] = attempt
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
