package analysis

import (
	"go/token"

	"golang.org/x/tools/go/ssa"
)

// Prefer precise function values to the context-insensitive call graph only
// when every possible source can be enumerated. Otherwise fall back to VTA.
func (a *analyzer) callbacks(v ssa.Value, env bindings, depth int) ([]binding, bool) {
	a.work.dispatch++
	a.remaining--
	if depth > 32 || a.remaining <= 0 {
		return nil, false
	}
	if b := a.directBinding(v, env); b.target != nil {
		switch b.target.(type) {
		case *ssa.Function, *ssa.MakeClosure:
			return []binding{b}, true
		}
	}
	var sources []ssa.Value
	var call *ssa.Call
	n := 0
	switch x := v.(type) {
	case *ssa.Call:
		call = x
	case *ssa.Extract:
		call, _ = x.Tuple.(*ssa.Call)
		n = x.Index
		if recv, ok := x.Tuple.(*ssa.UnOp); ok && n == 0 && recv.Op == token.ARROW {
			sources = localSends(recv.X)
		}
	case *ssa.Phi:
		sources = x.Edges
	case *ssa.ChangeType:
		sources = []ssa.Value{x.X}
	case *ssa.UnOp:
		switch x.Op {
		case token.MUL:
			sources = localStores(x.X)
		case token.ARROW:
			sources = localSends(x.X)
		}
	}
	if call != nil {
		fn := call.Call.StaticCallee()
		if !a.ownsFunction(fn) || len(fn.Params) != len(call.Call.Args) {
			return nil, false
		}
		env = a.returnFrame(call, fn, env, depth)
		for _, ret := range a.index(fn).returns {
			if n >= len(ret.Results) {
				return nil, false
			}
			sources = append(sources, ret.Results[n])
		}
	}
	var choices []binding
	for _, src := range sources {
		values, ok := a.callbacks(src, env, depth+1)
		if !ok || len(choices)+len(values) > 64 {
			// Fall back to VTA instead of truncating a set of alternatives.
			return nil, false
		}
		choices = append(choices, values...)
	}
	return choices, len(choices) > 0
}

// Accept a field only on an allocation whose address never escapes.
// Check every projection of that field, including writes via other SSA values.
func localStores(addr ssa.Value) []ssa.Value {
	var cells []ssa.Value
	switch x := addr.(type) {
	case *ssa.Alloc:
		cells = []ssa.Value{x}
	case *ssa.FieldAddr:
		base, ok := x.X.(*ssa.Alloc)
		if !ok {
			return nil
		}
		cells = fieldCells(base, x.Field)
	default:
		return nil
	}
	var values []ssa.Value
	for _, cell := range cells {
		for _, ref := range *cell.Referrers() {
			switch r := ref.(type) {
			case *ssa.Store:
				if r.Addr != cell {
					return nil
				}
				values = append(values, r.Val)
			case *ssa.UnOp:
				if r.Op != token.MUL {
					return nil
				}
			default:
				return nil
			}
		}
	}
	return values
}

// A composite literal may be lowered to a whole-struct copy from a
// temporary. Follow such copies, but reject unknown sources and aliases.
func fieldCells(base *ssa.Alloc, field int) []ssa.Value {
	queue := []*ssa.Alloc{base}
	seen := map[*ssa.Alloc]bool{}
	var cells []ssa.Value
	for len(queue) > 0 {
		v := queue[0]
		queue = queue[1:]
		if seen[v] {
			continue
		}
		seen[v] = true
		for _, use := range *v.Referrers() {
			switch x := use.(type) {
			case *ssa.FieldAddr:
				if x.Field == field {
					cells = append(cells, x)
				}
			case *ssa.Store:
				load, ok := x.Val.(*ssa.UnOp)
				if x.Addr != v || !ok || load.Op != token.MUL {
					return nil
				}
				src, ok := load.X.(*ssa.Alloc)
				if !ok {
					return nil
				}
				queue = append(queue, src)
			case *ssa.UnOp:
				if x.Op != token.MUL {
					return nil
				}
			default:
				return nil
			}
		}
	}
	return cells
}

// Only freshly made channels with visible producers qualify. Passing the
// channel to another function or publishing it invalidates the proof.
func localSends(v ssa.Value) []ssa.Value {
	ch, ok := v.(*ssa.MakeChan)
	if !ok {
		return nil
	}
	var values []ssa.Value
	for _, ref := range *ch.Referrers() {
		switch r := ref.(type) {
		case *ssa.Send:
			if r.Chan != ch {
				return nil
			}
			values = append(values, r.X)
		case *ssa.Select:
			for _, state := range r.States {
				if state.Chan == ch && state.Send != nil {
					values = append(values, state.Send)
				}
			}
		case *ssa.UnOp:
			if r.Op != token.ARROW {
				return nil
			}
		case *ssa.Call:
			b, ok := r.Call.Value.(*ssa.Builtin)
			if !ok || b.Name() != "close" {
				return nil
			}
		default:
			return nil
		}
	}
	return values
}
