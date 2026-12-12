package fuzzer

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"toolkit/internal/aftergo"
	"toolkit/internal/inference"
	"toolkit/pkg/feedback"
)

type anchorEvidence uint8

const (
	anchorUnknown anchorEvidence = iota
	anchorPreExec
	anchorObserved
	anchorRendezvous
	anchorStructure
)

func (a anchorEvidence) String() string {
	return [...]string{"unknown", "preexec_overlap", "search_overlap", "rendezvous", "structure"}[a]
}

type pairOrigin struct {
	rule   inference.Rule
	anchor anchorEvidence
}

type targetCoverage struct {
	origins    []pairOrigin
	hit        bool
	dispatched bool
	feedback   bool
}

func (t *targetCoverage) generate(origin pairOrigin) {
	if t.hit || slices.Contains(t.origins, origin) {
		return
	}
	t.origins = append(t.origins, origin)
}

type siteCoverage struct {
	targetCoverage
	overlaps uint8
	first    anchorEvidence
}

// Pair statistics belong to one monitor session and share the same unordered
// site key across static dispatches and instance entry selectors.
type pairCoverage struct {
	mu         sync.Mutex
	sites      map[pairIDs]*siteCoverage
	afterSites map[pairIDs]*targetCoverage
}

func newPairCoverage() *pairCoverage {
	return &pairCoverage{sites: make(map[pairIDs]*siteCoverage), afterSites: make(map[pairIDs]*targetCoverage)}
}

func (p *pairCoverage) site(ids pairIDs) *siteCoverage {
	site := p.sites[ids]
	if site == nil {
		site = &siteCoverage{}
		p.sites[ids] = site
	}
	return site
}

func entryPairIDs(target aftergo.EntryTarget) pairIDs {
	return unorderedPairIDs(target.Left.Site(), target.Right.Site())
}

// AfterGo and entry at the same go statement are distinct hooks. The
// ordered sites here identify an AfterGo hook followed by an entry hook.
func (p *pairCoverage) afterSite(target aftergo.Target) *targetCoverage {
	ids := pairIDs{target.AfterSite, target.EntryPath.Site()}
	if ids.second == 0 {
		ids.second = target.ChildSite
	}
	site := p.afterSites[ids]
	if site == nil {
		site = &targetCoverage{}
		p.afterSites[ids] = site
	}
	return site
}

func (p *pairCoverage) generateAfter(target aftergo.Target, rule inference.Rule) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.afterSite(target).generate(pairOrigin{rule, anchorRendezvous})
}

func (p *pairCoverage) generateGlobal(pair instancePair) {
	if p == nil {
		return
	}
	origin := pairOrigin{anchor: anchorStructure}
	if pair.first.seq == 0 {
		p.generateSite(entryPairIDs(pair.entryTarget()), origin)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.afterSite(pair.afterTarget()).generate(origin)
}

func (p *pairCoverage) generateSite(ids pairIDs, origin pairOrigin) {
	if p == nil || ids.first == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	site := p.site(ids)
	if site.overlaps == 0 {
		site.generate(origin)
	}
}

func (p *pairCoverage) anchor(ids pairIDs, source string) anchorEvidence {
	if p == nil {
		return anchorUnknown
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	site := p.sites[ids]
	if site == nil {
		return anchorUnknown
	}
	if source == "fuzz_verified" && site.hit {
		return anchorRendezvous
	}
	if source == "observed" {
		return site.first
	}
	return anchorUnknown
}

var gortCoverageRules = [...]inference.Rule{inference.GParent, inference.GChild, inference.GSibling, inference.GSiblingAll}

func readGortOrigins(ctx context.Context, trace string) map[pairIDs]inference.Rule {
	var result map[pairIDs]inference.Rule
	for line := range strings.SplitSeq(trace, "\n") {
		if ctx.Err() != nil {
			break
		}
		payload, ok := strings.CutPrefix(line, inference.GortRulesLine)
		if !ok {
			continue
		}
		first, rest, firstOK := strings.Cut(payload, ",")
		second, mask, secondOK := strings.Cut(rest, ",")
		if !firstOK || !secondOK {
			continue
		}
		a, errA := strconv.ParseUint(first, 10, 64)
		b, errB := strconv.ParseUint(second, 10, 64)
		rules, errRules := strconv.ParseUint(strings.TrimSpace(mask), 10, 8)
		if errA != nil || errB != nil || errRules != nil {
			continue
		}
		if result == nil {
			result = make(map[pairIDs]inference.Rule)
		}
		result[unorderedPairIDs(a, b)] |= inference.Rule(rules)
	}
	return result
}

func (p *pairCoverage) collect(ctx context.Context, pairs []feedback.ConcurrencyPair, mode GranularityMode, trace string, preExec bool) {
	anchor := anchorObserved
	if preExec {
		anchor = anchorPreExec
	}
	var gortOrigins map[pairIDs]inference.Rule
	if mode == ModeGoroutine {
		gortOrigins = readGortOrigins(ctx, trace)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, pair := range pairs {
		if ctx.Err() != nil {
			return
		}
		if pair.ID1() == 0 || pair.ID2() == 0 || !pair.GetObserved() {
			continue
		}
		site := p.site(unorderedPairIDs(pair.ID1(), pair.ID2()))
		if site.overlaps == 0 {
			site.first = anchor
		}
		site.overlaps |= 1 << anchor
	}
	for _, pair := range pairs {
		if ctx.Err() != nil {
			return
		}
		if pair.ID1() == 0 || pair.ID2() == 0 || pair.GetObserved() {
			continue
		}
		ids := unorderedPairIDs(pair.ID1(), pair.ID2())
		site := p.site(ids)
		if site.overlaps != 0 || site.hit {
			continue
		}
		if mode == ModeFunction && pair.GetSource() == "inferred_adjacent" {
			site.generate(pairOrigin{inference.FCaller, anchor})
			continue
		}
		mask := gortOrigins[ids]
		if mask == 0 {
			site.generate(pairOrigin{})
			continue
		}
		for _, rule := range gortCoverageRules {
			if mask&rule == 0 {
				continue
			}
			evidence := anchor
			if rule == inference.GSiblingAll {
				evidence = anchorStructure
			}
			site.generate(pairOrigin{rule, evidence})
		}
	}
}

func (p *pairCoverage) recordRun(run *RunContext, signals []*feedback.CoverageSignal) {
	if !run.Out.started || run.In.pairInput.IsEmpty() {
		return
	}
	matched := make(map[pairIDs]string)
	for _, signal := range signals {
		ids := unorderedPairIDs(signal.PreID, signal.NextID)
		if signal.Kind == feedback.SignalPairCovered && signal.Success {
			matched[ids] = aftergo.Covered
		} else if signal.Kind == feedback.SignalPairTimeout && !signal.Success && matched[ids] == "" {
			matched[ids] = aftergo.Timeout
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, result := range run.entryResults {
		p.site(entryPairIDs(result.Target)).record(result.Status)
	}
	for _, result := range run.spawnResults {
		p.afterSite(result.Target).record(result.Status)
	}
	for _, pair := range run.In.pairInput.Pairs {
		ids := unorderedPairIDs(pair.ID1(), pair.ID2())
		p.site(ids).record(matched[ids])
	}
}

func (item *targetCoverage) record(status string) {
	item.dispatched = true
	if status == aftergo.Covered || status == aftergo.Timeout {
		item.feedback = true
	}
	if status == aftergo.Covered {
		item.hit = true
	}
}

type pairCoverageCounts struct {
	Generated  uint64 `json:"generated"`
	Dispatched uint64 `json:"dispatched"`
	Hit        uint64 `json:"hit"`
	Unknown    uint64 `json:"unknown_feedback"`
}

func (c *pairCoverageCounts) add(item targetCoverage) {
	c.Generated++
	if item.dispatched {
		c.Dispatched++
		if !item.feedback {
			c.Unknown++
		}
	}
	if item.hit {
		c.Hit++
	}
}

type pairCoverageRow struct {
	Rule   string `json:"rule"`
	Anchor string `json:"anchor"`
	pairCoverageCounts
	NotDispatched uint64   `json:"not_dispatched"`
	HitGenerated  *float64 `json:"hit_per_generated"`
	HitDispatched *float64 `json:"hit_per_dispatched"`
}

type pairCoverageSession struct {
	Session      uint32          `json:"session"`
	Bin          string          `json:"binary"`
	Test         string          `json:"test"`
	Mode         GranularityMode `json:"granularity"`
	PairIdentity string          `json:"pair_identity"`
}

type pairCoverageSummary struct {
	pairCoverageSession
	PreExecOverlaps        uint64            `json:"preexec_overlap_pairs"`
	SearchOverlaps         uint64            `json:"search_overlap_pairs"`
	UnattributedDispatched uint64            `json:"unattributed_dispatched"`
	Rows                   []pairCoverageRow `json:"rows"`
}

type coverageBucket struct {
	rule, anchor string
}

func updateCounts(rows map[coverageBucket]pairCoverageCounts, bucket coverageBucket, item targetCoverage) {
	counts := rows[bucket]
	counts.add(item)
	rows[bucket] = counts
}

func (summary *pairCoverageSummary) addPair(rows map[coverageBucket]pairCoverageCounts, item targetCoverage) {
	if len(item.origins) == 0 {
		if item.dispatched {
			summary.UnattributedDispatched++
		}
		return
	}
	updateCounts(rows, coverageBucket{"all", "all"}, item)
	var counted inference.Rule
	countedUnknown := false
	for _, origin := range item.origins {
		rule := origin.rule.String()
		updateCounts(rows, coverageBucket{rule, origin.anchor.String()}, item)
		if origin.rule == 0 && !countedUnknown || origin.rule != 0 && counted&origin.rule == 0 {
			updateCounts(rows, coverageBucket{rule, "all"}, item)
			counted |= origin.rule
			countedUnknown = countedUnknown || origin.rule == 0
		}
	}
}

func (p *pairCoverage) summarize(session pairCoverageSession) pairCoverageSummary {
	summary := pairCoverageSummary{pairCoverageSession: session}
	rows := map[coverageBucket]pairCoverageCounts{{"all", "all"}: {}}
	rules := gortCoverageRules[:]
	if session.Mode == ModeFunction {
		rules = []inference.Rule{inference.FCaller, inference.FCallee}
	}
	for _, rule := range rules {
		rows[coverageBucket{rule.String(), "all"}] = pairCoverageCounts{}
	}
	for _, site := range p.sites {
		preExecObserved := site.overlaps&(1<<anchorPreExec) != 0
		if preExecObserved {
			summary.PreExecOverlaps++
		}
		if site.overlaps&(1<<anchorObserved) != 0 {
			summary.SearchOverlaps++
		}
		if !preExecObserved {
			summary.addPair(rows, site.targetCoverage)
		}
	}
	for _, site := range p.afterSites {
		summary.addPair(rows, *site)
	}
	for bucket, counts := range rows {
		summary.Rows = append(summary.Rows, pairCoverageRow{
			Rule: bucket.rule, Anchor: bucket.anchor, pairCoverageCounts: counts,
			NotDispatched: counts.Generated - counts.Dispatched,
			HitGenerated:  fraction(counts.Hit, counts.Generated), HitDispatched: fraction(counts.Hit, counts.Dispatched),
		})
	}
	slices.SortFunc(summary.Rows, func(a, b pairCoverageRow) int {
		if a.Rule == b.Rule {
			return strings.Compare(a.Anchor, b.Anchor)
		}
		return strings.Compare(a.Rule, b.Rule)
	})
	return summary
}

func fraction(numerator, denominator uint64) *float64 {
	if denominator == 0 {
		return nil
	}
	rate := float64(numerator) / float64(denominator)
	return &rate
}

func logPairCoverage(prefix string, value any) {
	data, err := json.Marshal(value)
	if err == nil {
		fmt.Printf("%s %s\n", prefix, data)
	}
}
