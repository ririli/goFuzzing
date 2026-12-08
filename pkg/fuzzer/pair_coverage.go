package fuzzer

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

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

type generatedBy struct {
	pairOrigin
	at uint64
}

type targetCoverage struct {
	origins    []generatedBy
	hit        uint64
	dispatched bool
	feedback   bool
}

func (t *targetCoverage) generate(origin pairOrigin, at uint64) {
	if t.hit != 0 && t.hit <= at {
		return
	}
	for _, existing := range t.origins {
		if existing.pairOrigin == origin {
			return
		}
	}
	t.origins = append(t.origins, generatedBy{origin, at})
}

type siteCoverage struct {
	targetCoverage
	overlaps uint8
	first    anchorEvidence
	exact    map[aftergo.EntryTarget]*targetCoverage
}

// Pair statistics belong to one monitor session. The clock orders generation
// and matched feedback, including feedback from workers finishing at shutdown.
type pairCoverage struct {
	mu    sync.Mutex
	clock atomic.Uint64
	sites map[pairIDs]*siteCoverage
}

func newPairCoverage() *pairCoverage {
	return &pairCoverage{sites: make(map[pairIDs]*siteCoverage)}
}

func (p *pairCoverage) tick() uint64 {
	if p == nil {
		return 0
	}
	return p.clock.Add(1)
}

func (p *pairCoverage) site(ids pairIDs) *siteCoverage {
	site := p.sites[ids]
	if site == nil {
		site = &siteCoverage{}
		p.sites[ids] = site
	}
	return site
}

func (s *siteCoverage) instance(target aftergo.EntryTarget) *targetCoverage {
	if s.exact == nil {
		s.exact = make(map[aftergo.EntryTarget]*targetCoverage)
	}
	item := s.exact[target]
	if item == nil {
		item = &targetCoverage{}
		s.exact[target] = item
	}
	return item
}

func entryPairIDs(target aftergo.EntryTarget) pairIDs {
	return unorderedPairIDs(target.Left.Site(), target.Right.Site())
}

func (p *pairCoverage) generateSite(ids pairIDs, origin pairOrigin) {
	if p == nil || ids.first == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	site := p.site(ids)
	if site.overlaps == 0 {
		site.generate(origin, p.tick())
	}
}

func (p *pairCoverage) generateEntry(target aftergo.EntryTarget, rule inference.Rule) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.site(entryPairIDs(target)).instance(target).generate(pairOrigin{rule, anchorRendezvous}, p.tick())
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
	if source == "fuzz_verified" && site.hit != 0 {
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
		if site.overlaps != 0 || site.hit != 0 {
			continue
		}
		at := p.tick()
		if mode == ModeFunction && pair.GetSource() == "inferred_adjacent" {
			site.generate(pairOrigin{inference.FCaller, anchor}, at)
			continue
		}
		mask := gortOrigins[ids]
		if mask == 0 {
			site.generate(pairOrigin{}, at)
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
			site.generate(pairOrigin{rule, evidence}, at)
		}
	}
}

func (p *pairCoverage) recordRun(run *RunContext, signals []*feedback.CoverageSignal) {
	if !run.Out.started {
		return
	}
	if target := run.In.entryInput; target != nil {
		p.mu.Lock()
		defer p.mu.Unlock()
		item := p.site(entryPairIDs(*target)).instance(*target)
		p.record(item, run.entryResult.Status)
		return
	}
	if run.In.spawnInput != nil || run.In.pairInput.IsEmpty() {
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
	for _, pair := range run.In.pairInput.Pairs {
		ids := unorderedPairIDs(pair.ID1(), pair.ID2())
		p.record(&p.site(ids).targetCoverage, matched[ids])
	}
}

func (p *pairCoverage) record(item *targetCoverage, status string) {
	item.dispatched = true
	if status == aftergo.Covered || status == aftergo.Timeout {
		item.feedback = true
	}
	if status == aftergo.Covered && item.hit == 0 {
		item.hit = p.tick()
	}
}

type pairCoverageCounts struct {
	Generated  uint64 `json:"generated"`
	Dispatched uint64 `json:"dispatched"`
	Hit        uint64 `json:"hit"`
	Unknown    uint64 `json:"unknown_feedback"`
}

func (c *pairCoverageCounts) add(item targetCoverage, count uint64) {
	c.Generated += count
	if item.dispatched {
		c.Dispatched += count
		if !item.feedback {
			c.Unknown += count
		}
	}
	if item.hit != 0 {
		c.Hit += count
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
	Session uint32          `json:"session"`
	Bin     string          `json:"binary"`
	Test    string          `json:"test"`
	Mode    GranularityMode `json:"granularity"`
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

func updateCounts(rows map[coverageBucket]pairCoverageCounts, bucket coverageBucket, item targetCoverage, count uint64) {
	counts := rows[bucket]
	counts.add(item, count)
	rows[bucket] = counts
}

func (summary *pairCoverageSummary) addTargets(rows map[coverageBucket]pairCoverageCounts, item targetCoverage, count uint64) {
	if count == 0 {
		return
	}
	if len(item.origins) == 0 {
		if item.dispatched {
			summary.UnattributedDispatched += count
		}
		return
	}
	updateCounts(rows, coverageBucket{"all", "all"}, item, count)
	var counted inference.Rule
	countedUnknown := false
	for _, origin := range item.origins {
		rule := origin.rule.String()
		updateCounts(rows, coverageBucket{rule, origin.anchor.String()}, item, count)
		if origin.rule == 0 && !countedUnknown || origin.rule != 0 && counted&origin.rule == 0 {
			updateCounts(rows, coverageBucket{rule, "all"}, item, count)
			counted |= origin.rule
			countedUnknown = countedUnknown || origin.rule == 0
		}
	}
}

type witnessMembership map[aftergo.Path][]int

func firstCommonWitness(left, right []int) int {
	i, j := 0, 0
	for i < len(left) && j < len(right) {
		switch {
		case left[i] == right[j]:
			return left[i]
		case left[i] < right[j]:
			i++
		default:
			j++
		}
	}
	return -1
}

type witnessBucket struct {
	indices []int
	count   uint64
}

func (paths witnessMembership) buckets() map[string]witnessBucket {
	groups := make(map[string]witnessBucket)
	var buffer []byte
	for _, indices := range paths {
		buffer = buffer[:0]
		for _, index := range indices {
			buffer = binary.AppendUvarint(buffer, uint64(index))
		}
		key := string(buffer)
		bucket := groups[key]
		bucket.indices = indices
		bucket.count++
		groups[key] = bucket
	}
	return groups
}

func witnessedAncestors(descendants, possibleAncestors witnessMembership) uint64 {
	var count uint64
	for path, indices := range descendants {
		for parent := path.Parent(); parent != ""; parent = parent.Parent() {
			if firstCommonWitness(indices, possibleAncestors[parent]) >= 0 {
				count++
			}
		}
	}
	return count
}

// Count the union of the lazy witness products without allocating one record
// per pair. Paths with the same witness membership have the same partners.
func witnessedSelectors(group *entryGroup, reduce bool) (witnessMembership, witnessMembership, uint64) {
	left, right := make(witnessMembership), make(witnessMembership)
	sameSite := group.ids.first == group.ids.second
	for index, witness := range group.witnesses {
		for _, path := range witness.left {
			left[path] = append(left[path], index)
		}
		if !sameSite {
			for _, path := range witness.right {
				right[path] = append(right[path], index)
			}
		}
	}
	leftGroups := left.buckets()
	rightGroups := leftGroups
	if sameSite {
		right = left
	} else {
		rightGroups = right.buckets()
	}
	var count uint64
	for _, a := range leftGroups {
		for _, b := range rightGroups {
			if firstCommonWitness(a.indices, b.indices) >= 0 {
				count += a.count * b.count
			}
		}
	}
	if sameSite {
		count = (count - uint64(len(left))) / 2
	}
	if reduce {
		count -= witnessedAncestors(left, right)
		if !sameSite {
			count -= witnessedAncestors(right, left)
		}
	}
	return left, right, count
}

func (p *pairCoverage) summarize(session pairCoverageSession, entry *entryCorpus) pairCoverageSummary {
	summary := pairCoverageSummary{pairCoverageSession: session}
	rows := map[coverageBucket]pairCoverageCounts{{"all", "all"}: {}}
	rules := gortCoverageRules[:]
	if session.Mode == ModeFunction {
		rules = []inference.Rule{inference.FCaller, inference.FCallee}
	}
	for _, rule := range rules {
		rows[coverageBucket{rule.String(), "all"}] = pairCoverageCounts{}
	}
	for ids, site := range p.sites {
		if site.overlaps&(1<<anchorPreExec) != 0 {
			summary.PreExecOverlaps++
		}
		if site.overlaps&(1<<anchorObserved) != 0 {
			summary.SearchOverlaps++
		}
		var group *entryGroup
		if entry != nil {
			group = entry.groups[ids.first][ids.second]
		}
		hasWitnesses := group != nil && len(group.witnesses) > 0
		if !hasWitnesses || site.dispatched {
			summary.addTargets(rows, site.targetCoverage, 1)
		}
		var leftPaths, rightPaths witnessMembership
		var remaining uint64
		if hasWitnesses && len(site.origins) != 0 {
			leftPaths, rightPaths, remaining = witnessedSelectors(group, entry.reduce)
		}
		for target, recorded := range site.exact {
			item := *recorded
			left, right := target.Left, target.Right
			if left.Site() != ids.first {
				left, right = right, left
			}
			if index := firstCommonWitness(leftPaths[left], rightPaths[right]); index >= 0 && (!entry.reduce || !target.AncestorPair()) {
				remaining--
				item.origins = slices.Clone(item.origins)
				for _, origin := range site.origins {
					item.generate(origin.pairOrigin, max(origin.at, group.witnesses[index].at))
				}
			}
			summary.addTargets(rows, item, 1)
		}
		summary.addTargets(rows, targetCoverage{origins: site.origins}, remaining)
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
