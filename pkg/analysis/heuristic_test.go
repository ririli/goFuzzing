package analysis

import (
	"fmt"
	"testing"
)

const scratch = `alloc:"mod":"internal/log.go":100`

func commonIndex() *Index {
	idx := &Index{Sources: map[uint64]string{}, Sites: map[uint64]*Summary{}}
	for i := uint64(1); i <= 8; i++ {
		idx.Sources[i] = fmt.Sprintf(`"mod":"launch.go":%d`, i)
		idx.Sites[i] = &Summary{Writes: Set{scratch: true}, Reads: Set{fmt.Sprintf("input%d", i): true}}
	}
	idx.commonAlloc = commonAllocations(idx.Sites)
	return idx
}

func checkAssessment(t *testing.T, idx *Index, base, rule string) {
	t.Helper()
	for _, pair := range [][2]uint64{{1, 2}, {2, 1}} {
		got, extra := idx.Assess(pair[0], pair[1])
		if got != base || extra != rule {
			t.Errorf("%v: got (%q,%q), want (%q,%q)", pair, got, extra, base, rule)
		}
	}
}

func TestCommonAllocationRequiresAllConflictsToBeWeak(t *testing.T) {
	idx := commonIndex()
	checkAssessment(t, idx, "direct", CommonAllocation)
	if base, rule := idx.Assess(1, 1); base != "direct" || rule != "" {
		t.Error("same launch discarded")
	}
	for name, alter := range map[string]func(*Index){
		"global": func(i *Index) { i.Sites[1].Writes["global:count"] = true; i.Sites[2].Reads["global:count"] = true },
		"field": func(i *Index) {
			i.Sites[1].Writes["field:state.x"] = true
			i.Sites[2].ReadFields = Set{"field:state.x": true}
		},
		"parent":        func(i *Index) { i.Sites[1].Reads[scratch+"::field:state.x"] = true },
		"rare":          func(i *Index) { i.Sites[1].Writes["alloc:rare"] = true; i.Sites[2].Writes["alloc:rare"] = true },
		"same source":   func(i *Index) { i.Sources[1] = i.Sources[2] },
		"inside helper": func(i *Index) { i.Sources[1] = `"mod":"internal/log.go":44` },
		"only evidence": func(i *Index) { i.Sites[1].Reads = nil },
		"budget":        func(i *Index) { i.Sites[2].Unknown = Set{"budget": true} },
	} {
		t.Run(name, func(t *testing.T) { i := commonIndex(); alter(i); checkAssessment(t, i, "direct", "") })
	}
}

func TestCommonAllocationFrequency(t *testing.T) {
	idx := commonIndex()
	idx.Sites[8] = idx.Sites[7]
	if len(commonAllocations(idx.Sites)) != 0 {
		t.Fatal("GID alias inflated prevalence")
	}
	idx = commonIndex()
	for i := uint64(9); i <= 81; i++ {
		idx.Sites[i] = newSummary()
	}
	if len(commonAllocations(idx.Sites)) != 0 {
		t.Fatal("under 10%")
	}
	delete(idx.Sites, 81)
	for _, s := range idx.Sites {
		s.Writes[scratch+"::field:item.x"] = true
		s.Writes[scratch+"@call"] = true
		s.Writes["global:root"] = true
	}
	if common := commonAllocations(idx.Sites); len(common) != 1 || common[scratch] == "" {
		t.Fatalf("wrong common allocation set %v", common)
	}
}

func TestPartialSummaryHeuristic(t *testing.T) {
	idx := commonIndex()
	a, b := idx.Sites[1], idx.Sites[2]
	delete(a.Writes, scratch)
	a.Writes["other"] = true
	for _, reason := range []string{"closure", "dynamic-or-builtin:f", "unresolved:read:p", "unresolved:write:p"} {
		a.Unknown = Set{reason: true}
		checkAssessment(t, idx, "unknown", DisjointObserved)
	}
	for _, reason := range []string{"unsafe-conversion", "pointer-reinterpretation", "budget", "recursion-or-budget", "missing-body:f", "arguments", "new-reason"} {
		a.Unknown = Set{reason: true, "closure": true}
		checkAssessment(t, idx, "unknown", "")
	}
	a.Unknown = Set{"closure": true}
	a.Reads = Set{"other": true}
	checkAssessment(t, idx, "unknown", "")
	a.Reads["third"] = true
	b.Writes = nil
	b.Reads = nil
	checkAssessment(t, idx, "unknown", "")
	delete(idx.Sites, 2)
	checkAssessment(t, idx, "missing", "")
}
