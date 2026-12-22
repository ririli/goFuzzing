package analysis

import (
	"maps"

	"golang.org/x/tools/go/ssa"
)

type query struct {
	v        ssa.Value
	env      bindings
	contents bool
}

func (a *analyzer) locations(v ssa.Value, env bindings, depth int) Set {
	return a.resolve(query{v, env, false}, depth)
}
func (a *analyzer) contents(v ssa.Value, env bindings, depth int) Set {
	return a.resolve(query{v, env, true}, depth)
}

// Cache complete results within one launch only. Never turn an unfinished
// query into an empty alternative. Returned sets are shared and immutable.
func (a *analyzer) resolve(q query, depth int) Set {
	if hit, ok := a.queries[q]; ok {
		a.work.hits++
		return hit
	}
	a.work.address++
	a.remaining--
	if a.active[q] {
		a.work.cycles++
		return Set{"": true}
	}
	if a.remaining < 0 || depth > 32 {
		return Set{"": true}
	}
	a.active[q] = true
	var out Set
	if q.contents {
		out = a.resolveContents(q.v, q.env, depth)
	} else {
		out = a.resolveLocation(q.v, q.env, depth)
	}
	delete(a.active, q)
	if a.remaining > 0 && !out[""] {
		a.queries[q] = out
	}
	return out
}

// Phi cycles represent a union of all incoming non-phi alternatives.
// Process each phi once, even in a loop with several back edges.
func (a *analyzer) phiLocations(root *ssa.Phi, env bindings, depth int) Set {
	queue := []*ssa.Phi{root}
	seen := map[*ssa.Phi]bool{root: true}
	out := Set{}
	for len(queue) > 0 {
		x := queue[0]
		queue = queue[1:]
		for _, edge := range x.Edges {
			a.work.address++
			a.remaining--
			if a.remaining <= 0 {
				out[""] = true
				return out
			}
			if next, ok := edge.(*ssa.Phi); ok {
				if !seen[next] {
					seen[next] = true
					queue = append(queue, next)
				}
				continue
			}
			maps.Copy(out, a.locations(edge, env, depth+1))
		}
	}
	if len(out) == 0 {
		out[""] = true
	}
	return out
}
