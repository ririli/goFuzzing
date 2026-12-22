package analysis

import "strings"

// PolicyVersion changes when the filter changes, independently of the
// on-disk SSA schema. The strict verdict always remains available.
const PolicyVersion = 7

const (
	DisjointObserved = "observed_disjoint"
	CommonAllocation = "common_alloc"
)

// File keys include the module and the quoted relative path. Only the last
// colon separates the byte offset, even on Windows.
func sourceFile(key string) string {
	i := strings.LastIndexByte(key, ':')
	if i <= 0 || i == len(key)-1 {
		return ""
	}
	return key[:i]
}

// A bare allocation site written from many launch sites can be a per-call
// scratch object. Count distinct mapped source sites, never GID aliases.
// Commonness alone cannot prove that storage is private.
func commonAllocations(sites map[uint64]*Summary) map[string]string {
	seen := map[*Summary]bool{}
	counts := map[string]int{}
	for _, s := range sites {
		if s == nil || seen[s] {
			continue
		}
		seen[s] = true
		for loc := range s.Writes {
			if strings.HasPrefix(loc, "alloc:") && !strings.Contains(loc, fieldSep) && !strings.Contains(loc, "@") {
				counts[loc]++
			}
		}
	}
	common := map[string]string{}
	for loc, n := range counts {
		if n >= 8 && n*10 >= len(seen) {
			if file := sourceFile(strings.TrimPrefix(loc, "alloc:")); file != "" {
				common[loc] = file
			}
		}
	}
	return common
}

// Require two distinct known locations on a partially resolved side.
// In particular a worker that only loads a callback is too opaque to skip.
func usableFootprint(s *Summary) bool {
	if s == nil || len(s.Reads)+len(s.Writes) == 0 {
		return false
	}
	if len(s.Unknown) == 0 {
		return true
	}
	for reason := range s.Unknown {
		kind, _, _ := strings.Cut(reason, ":")
		switch kind {
		case "unresolved", "dynamic-or-builtin", "closure":
		default:
			return false
		}
	}
	if len(s.Reads) > 1 || len(s.Writes) > 1 {
		return true
	}
	for loc := range s.Reads {
		return len(s.Writes) > 0 && !s.Writes[loc]
	}
	return false
}

func hasOtherLocation(s *Summary, common func(string) bool) bool {
	for _, locations := range []Set{s.Reads, s.Writes} {
		for loc := range locations {
			if !common(loc) {
				return true
			}
		}
	}
	return false
}

// Assess returns the V6 verdict plus a separate, speculative skip reason.
// Never replace direct/unknown by independent: omitted effects may race.
func (idx *Index) Assess(left, right uint64) (string, string) {
	a, b := idx.Sites[left], idx.Sites[right]
	base := Decision(a, b)
	if base == "independent" || base == "missing" || left == right || idx.Sources[left] == idx.Sources[right] {
		return base, ""
	}
	lf, rf := sourceFile(idx.Sources[left]), sourceFile(idx.Sources[right])
	if lf == "" || rf == "" || !usableFootprint(a) || !usableFootprint(b) {
		return base, ""
	}
	if base == "unknown" {
		return base, DisjointObserved
	}
	if len(idx.commonAlloc) == 0 {
		return base, ""
	}
	// Recheck every overlap, including field projections and parent objects.
	// A single global, field, rare allocation or local conflict vetoes the skip.
	common := func(loc string) bool {
		file := idx.commonAlloc[loc]
		return file != "" && file != lf && file != rf
	}
	// If removing the common sites would erase an entire footprint, the
	// overlap is our only evidence about that side. Keep it.
	if conflictLocation(a, b, false, common) == "" && hasOtherLocation(a, common) && hasOtherLocation(b, common) {
		return base, CommonAllocation
	}
	return base, ""
}
