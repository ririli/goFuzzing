package fuzzer

import (
	"fmt"
	"strings"

	"toolkit/internal/aftergo"
	"toolkit/pkg/analysis"
)

// Rejected is separate from generated/started/covered. Both overlap and
// structural products can enumerate the same ordered pair of paths.
type entryFilter struct {
	Mode              string
	reportDir, binary string
	Digest            string
	index             *analysis.Index
	Counts            map[string]int
	SameCounts        map[string]int
	SitePairs         map[[2]uint64]string
	Rejected          map[aftergo.EntryTarget]bool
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
	left, right := key.Left.Site(), key.Right.Site()
	group := [2]uint64{min(left, right), max(left, right)}
	reason, seen := f.SitePairs[group]
	if seen {
		return f.Mode == "prune" && reason == "independent"
	} else {
		reason = "missing"
		if f.index != nil {
			reason = analysis.Decision(f.index.Sites[left], f.index.Sites[right])
		}
		if f.SitePairs == nil {
			f.SitePairs = make(map[[2]uint64]string)
		}
		f.SitePairs[group] = reason
	}
	if left == right {
		if f.SameCounts == nil {
			f.SameCounts = make(map[string]int)
		}
		f.SameCounts[reason]++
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

// Count each cause once per unordered group, even when both endpoints
// report it. Cache by site so large summaries are scanned only once.
func (f *entryFilter) unknownCauses() (affected, sole map[string]int) {
	affected, sole = map[string]int{}, map[string]int{}
	cache := map[uint64]analysis.Set{}
	causes := func(site uint64) analysis.Set {
		if cached := cache[site]; cached != nil {
			return cached
		}
		set := analysis.Set{}
		for reason := range f.index.Sites[site].Unknown {
			kind, _, _ := strings.Cut(reason, ":")
			set[kind] = true
		}
		cache[site] = set
		return set
	}
	for pair, reason := range f.SitePairs {
		if reason != "unknown" {
			continue
		}
		left, right := causes(pair[0]), causes(pair[1])
		n, last := len(left), ""
		for kind := range left {
			affected[kind]++
			last = kind
		}
		for kind := range right {
			if !left[kind] {
				affected[kind]++
				last = kind
				n++
			}
		}
		if n == 1 {
			sole[last]++
		}
	}
	return affected, sole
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
	same, keptGroups := 0, 0
	cross := make(map[string]int)
	for reason, n := range f.Counts {
		same += f.SameCounts[reason]
		cross[reason] = n - f.SameCounts[reason]
	}
	for _, reason := range f.SitePairs {
		if f.Mode != "prune" || reason != "independent" {
			keptGroups++
		}
	}
	fmt.Printf("[GLOBAL_SSA_SITES] session=%d test=%q phase=%s same=%d cross=%d groups=%d kept_groups=%d same_reasons=%v cross_reasons=%v\n", id, test, phase, same, total-same, len(f.SitePairs), keptGroups, f.SameCounts, cross)
	if err := f.report(id, test, phase); err != nil {
		fmt.Printf("[GLOBAL_SSA_REPORT_ERROR] session=%d test=%q error=%q\n", id, test, err)
	}
	if f.Counts["unknown"] > 0 {
		affected, sole := f.unknownCauses()
		fmt.Printf("[GLOBAL_SSA_UNKNOWN] session=%d test=%q phase=%s affected=%v sole=%v\n", id, test, phase, affected, sole)
	}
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
		s.filter.reportDir, s.filter.binary = cfg.SSAReportDir, cfg.Bin
		s.filter.Digest = cfg.SSAIndex.Digest
	}
}
