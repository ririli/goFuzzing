package fuzzer

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"math/big"
	"slices"

	"toolkit/internal/aftergo"
	"toolkit/pkg/feedback"
)

// A zero sequence denotes a goroutine entry. An AfterGo control point
// identifies the owner path and the particular launch it follows.
type instancePoint struct {
	path aftergo.Path
	site uint64
	seq  int
}

type instancePair struct {
	first, second instancePoint
}

func (p instancePair) entryTarget() aftergo.EntryTarget {
	return aftergo.NewEntryTarget(p.first.path, p.second.path)
}

func (p instancePair) afterTarget() aftergo.Target {
	return aftergo.Target{
		OwnerPath: p.first.path, Owner: p.first.path.Site(),
		AfterSite: p.first.site, AfterSeq: p.first.seq, EntryPath: p.second.path,
	}
}

func (p instancePair) valid() bool {
	if p.first.seq != 0 {
		return p.afterTarget().ValidGlobal()
	}
	return p.first != p.second && !p.first.path.AncestorOf(p.second.path) &&
		!p.second.path.AncestorOf(p.first.path)
}

type globalLane uint8

const (
	overlapEntries globalLane = iota
	structuralEntries
	structuralAfterGo
	globalLaneCount
)

// Products are scoped to a single witness and enumerated lazily. Large
// goroutine traces need linear storage before the first target can be tried.
type instanceProduct struct {
	left, right []instancePoint
	triangular  bool
	row, column int
	// Nonzero for a product of site representatives (one-based pool index).
	witness int
}

func (p *instanceProduct) next() (instancePair, bool) {
	offset := 1
	if p.witness != 0 {
		offset = 0
	}
	if p.triangular && p.column < p.row+offset {
		p.column = p.row + offset
	}
	if p.column >= len(p.right) {
		p.row++
		p.column = 0
		if p.triangular {
			p.column = p.row + offset
		}
	}
	if p.row >= len(p.left) || p.column >= len(p.right) {
		return instancePair{}, false
	}
	pair := instancePair{p.left[p.row], p.right[p.column]}
	p.column++
	if pair.first.seq == 0 && pair.second.path < pair.first.path {
		pair.first, pair.second = pair.second, pair.first
	}
	return pair, true
}

type overlapWitness struct {
	left, right []instancePoint
}

type overlapEvidenceKey struct {
	trace [sha256.Size]byte
	sites pairIDs
}

func instanceWitness(tree instanceTree) (fingerprint [sha256.Size]byte, entries, hooks []instancePoint) {
	if len(tree.edges) == 0 || tree.canceled() {
		return fingerprint, nil, nil
	}
	entries = make([]instancePoint, 0, len(tree.edges))
	for path := range tree.edges {
		entries = append(entries, instancePoint{path: path})
	}
	owners := make([]aftergo.Path, 0, len(tree.launches))
	for path := range tree.launches {
		owners = append(owners, path)
	}
	if !tree.sort(entries, func(i, j int) bool { return entries[i].path < entries[j].path }) ||
		!tree.sort(owners, func(i, j int) bool { return owners[i] < owners[j] }) {
		return fingerprint, nil, nil
	}
	hasher := sha256.New()
	for _, entry := range entries {
		if tree.canceled() {
			return fingerprint, nil, nil
		}
		fmt.Fprintf(hasher, "%s\n", entry.path)
	}
	for _, owner := range owners {
		for index, site := range tree.launches[owner] {
			if tree.canceled() {
				return fingerprint, nil, nil
			}
			if site == 0 {
				continue
			}
			point := instancePoint{path: owner, site: site, seq: index + 1}
			hooks = append(hooks, point)
			fmt.Fprintf(hasher, "%s %d %d\n", owner, site, point.seq)
		}
	}
	copy(fingerprint[:], hasher.Sum(nil))
	return fingerprint, entries, hooks
}

func (s *globalSearch) observe(tree instanceTree, pairs []*feedback.GortPairInfo, natural bool) bool {
	fingerprint, entries, hooks := instanceWitness(tree)
	if len(entries) == 0 || s.canceled() {
		return false
	}
	changed := !s.traces[fingerprint]
	if changed {
		s.traces[fingerprint] = true
		var previous instancePoint
		for _, point := range hooks {
			if previous.path == point.path && previous.seq+1 == point.seq {
				s.hookNeighbors[[2]instancePoint{previous, point}] = true
			}
			previous = point
		}
		w, sites := groupEntries(entries)
		s.pool = append(s.pool, w)
		s.products[structuralEntries] = append(s.products[structuralEntries],
			instanceProduct{left: sites, right: sites, triangular: true, witness: len(s.pool)})
		if len(hooks) > 0 {
			s.products[structuralAfterGo] = append(s.products[structuralAfterGo],
				instanceProduct{left: hooks, right: entries})
		}
	}
	if !natural || len(pairs) == 0 {
		return changed
	}
	bySite := make(map[uint64][]instancePoint)
	for _, entry := range entries {
		site := entry.path.Site()
		bySite[site] = append(bySite[site], entry)
	}
	var overlaps []pairIDs
	for _, pair := range pairs {
		if s.canceled() {
			return changed
		}
		if pair.IsObserved && pair.SourceType == "observed" {
			overlaps = append(overlaps, unorderedPairIDs(pair.Gid1, pair.Gid2))
		}
	}
	slices.SortFunc(overlaps, func(a, b pairIDs) int {
		if order := cmp.Compare(a.first, b.first); order != 0 {
			return order
		}
		return cmp.Compare(a.second, b.second)
	})
	for _, sites := range overlaps {
		evidence := overlapEvidenceKey{fingerprint, sites}
		left, right := bySite[sites.first], bySite[sites.second]
		if s.overlapEvidence[evidence] || len(left) == 0 || len(right) == 0 {
			continue
		}
		changed = true
		s.overlapEvidence[evidence] = true
		s.overlaps[sites] = append(s.overlaps[sites], overlapWitness{left, right})
		// Natural overlap changes priority, not the number of targets.
		var it instanceCursor
		if pair, ok := it.pick(s.ctx, []siteWitness{bySite}, sites, instancePair{}, nil); ok {
			s.products[overlapEntries] = append(s.products[overlapEntries],
				instanceProduct{left: []instancePoint{pair.first}, right: []instancePoint{pair.second}})
		}
	}
	return changed
}

func (s *globalSearch) prior(pair instancePair) float64 {
	if pair.first.seq == 0 {
		left, right := pair.first.path, pair.second.path
		if left.Site() > right.Site() {
			left, right = right, left
		}
		contains := func(points []instancePoint, path aftergo.Path) bool {
			_, found := slices.BinarySearchFunc(points, path, func(point instancePoint, path aftergo.Path) int {
				return cmp.Compare(point.path, path)
			})
			return found
		}
		for _, witness := range s.overlaps[unorderedPairIDs(left.Site(), right.Site())] {
			if contains(witness.left, left) && contains(witness.right, right) {
				return 1.5
			}
		}
	}
	return 1
}

// blocks reports whether waiting at p prevents a future arrival at q.
func (p instancePoint) blocks(q instancePoint) bool {
	if p.seq == 0 {
		return p.path.AncestorOf(q.path) || p.path == q.path && q.seq != 0
	}
	if p.path == q.path {
		return q.seq > p.seq
	}
	branch := p.path.BranchTo(q.path)
	return branch != "" && branch.Seq() > p.seq
}

func (p instancePair) blocks(q instancePair) bool {
	return p.first.blocks(q.first) || p.first.blocks(q.second) ||
		p.second.blocks(q.first) || p.second.blocks(q.second)
}

type instanceBatchGraph struct {
	pairs []instancePair
	waits []*big.Int // variable-length bit sets of transitive dependencies
	// Reuse scratch space while checking candidates for the same batch.
	blocked, dependencies, intersection big.Int
}

func (g *instanceBatchGraph) accepts(pair instancePair) bool {
	g.blocked.SetInt64(0)
	g.dependencies.SetInt64(0)
	for i, existing := range g.pairs {
		if pair.blocks(existing) {
			g.blocked.SetBit(&g.blocked, i, 1)
		}
		if existing.blocks(pair) {
			g.dependencies.SetBit(&g.dependencies, i, 1)
			g.dependencies.Or(&g.dependencies, g.waits[i])
		}
	}
	return g.intersection.And(&g.dependencies, &g.blocked).Sign() == 0
}

func (g *instanceBatchGraph) add(pair instancePair) bool {
	if !g.accepts(pair) {
		return false
	}
	for i, waits := range g.waits {
		if g.blocked.Bit(i) != 0 || g.intersection.And(waits, &g.blocked).Sign() != 0 {
			waits.Or(waits, &g.dependencies)
			waits.SetBit(waits, len(g.pairs), 1)
		}
	}
	g.waits = append(g.waits, new(big.Int).Set(&g.dependencies))
	g.pairs = append(g.pairs, pair)
	return true
}

// pointStep returns the relation from the old endpoint to a same-kind neighbor.
type pointStep uint8

const (
	unrelatedPoint pointStep = iota
	samePoint
	earlierPoint
	laterPoint
	siblingPoint
)

func (s *globalSearch) step(from, to instancePoint) pointStep {
	switch {
	case from == to:
		return samePoint
	case (from.seq == 0) != (to.seq == 0):
		return unrelatedPoint
	case from.seq != 0:
		if s.hookNeighbors[[2]instancePoint{from, to}] {
			return laterPoint
		}
		if s.hookNeighbors[[2]instancePoint{to, from}] {
			return earlierPoint
		}
	case from.path == to.path.Parent():
		return laterPoint
	case to.path == from.path.Parent():
		return earlierPoint
	case from.path.Parent() == to.path.Parent():
		return siblingPoint
	}
	return unrelatedPoint
}

func (s *globalSearch) neighborWeight(pair instancePair) float64 {
	weight := 1.0
	for _, source := range s.retired {
		if s.canceled() || weight == 0.75 {
			break
		}
		old := source.pair
		if !source.stableDirection || (old.first.seq == 0) != (pair.first.seq == 0) {
			continue
		}
		for _, target := range [2]instancePair{pair, {pair.second, pair.first}} {
			// A neighbor must keep exactly one endpoint of the retired pair.
			if (old.first == target.first) == (old.second == target.second) {
				continue
			}
			waiting, missing := s.step(old.first, target.first), s.step(old.second, target.second)
			if source.waiter == secondSide {
				waiting, missing = missing, waiting
			}
			if waiting == unrelatedPoint || missing == unrelatedPoint {
				continue
			}
			if (waiting == samePoint || waiting == laterPoint) &&
				(missing == samePoint || missing == earlierPoint) {
				continue
			}
			if waiting == samePoint && missing == laterPoint {
				weight = 0.75
			} else {
				weight = min(weight, 0.90)
			}
		}
	}
	return weight
}
