package fuzzer

import (
	"fmt"
	"toolkit/internal/aftergo"
	"toolkit/pkg/analysis"
)

// Rejected is separate from generated/started/covered. Both overlap and
// structural products can enumerate the same ordered pair of paths.
type entryFilter struct {
	Mode     string
	Digest   string
	index    *analysis.Index
	Counts   map[string]int
	Rejected map[aftergo.EntryTarget]bool
}

func (f *entryFilter) skip(p instancePair) bool {
	if p.first.seq != 0 {
		return false
	}
	key := p.entryTarget()
	if f.Rejected[key] {
		return true
	}
	if f.Mode == "" || f.Mode == "off" {
		return false
	}
	reason := "missing"
	if f.index != nil {
		reason = analysis.Decision(f.index.Sites[key.Left.Site()], f.index.Sites[key.Right.Site()])
	}
	if f.Counts == nil {
		f.Counts = make(map[string]int)
	}
	f.Counts[reason]++
	if reason == "independent" && f.Mode == "prune" {
		f.reject(key)
		return true
	}
	return false
}

func (f *entryFilter) reject(key aftergo.EntryTarget) {
	if f.Rejected == nil {
		f.Rejected = make(map[aftergo.EntryTarget]bool)
	}
	f.Rejected[key] = true
}

func (f *entryFilter) log(id uint32, test, phase string) {
	if f.Mode == "" || f.Mode == "off" {
		return
	}
	total := 0
	for _, n := range f.Counts {
		total += n
	}
	pruned := 0
	if f.Mode == "prune" {
		pruned = f.Counts["independent"]
	}
	fmt.Printf("[GLOBAL_SSA] session=%d test=%q phase=%s mode=%s digest=%s raw=%d kept=%d pruned=%d reasons=%v\n", id, test, phase, f.Mode, f.Digest, total, total-pruned, pruned, f.Counts)
}

func (s *globalSearch) configure(cfg *Config) {
	if cfg.TimeoutPolicy != "" {
		s.timeoutPolicy = cfg.TimeoutPolicy
	}
	if cfg.RandomSelect {
		s.timeoutPolicy = "off"
	}
	if cfg.SSAIndex != nil && cfg.SSAMode != "off" {
		s.filter.Mode = cfg.SSAMode
		if s.filter.Mode == "" {
			s.filter.Mode = DefaultSSAMode
		}
		s.filter.index = cfg.SSAIndex
		s.filter.Digest = cfg.SSAIndex.Digest
	}
}
