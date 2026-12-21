package analysis

import (
	"go/token"
	"go/types"

	"golang.org/x/tools/go/callgraph/vta"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

// VTA uses lazy CHA when its initial graph is nil. Include private project
// methods and instantiated functions; external packages have no bodies.
func (p *projectIndex) resolveCalls(prog *ssa.Program) {
	funcs := ssautil.AllFunctions(prog)
	for fn := range p.functions {
		funcs[fn] = true
	}
	for fn := range funcs {
		if fn.Pkg != nil && p.packages[fn.Pkg.Pkg] {
			p.index(fn)
		}
	}
	graph := vta.CallGraph(funcs, nil)
	for _, node := range graph.Nodes {
		for _, e := range node.Out {
			if e.Site != nil && e.Site.Common().StaticCallee() == nil {
				c := e.Site.Common()
				p.targets[c] = append(p.targets[c], e.Callee.Func)
			}
		}
	}
}

// VTA can miss flows through opaque code. Check that every alternative is
// accounted for before clearing unknown, even when some targets are known.
func (a *analyzer) covered(v ssa.Value, targets []*ssa.Function, depth int) bool {
	a.remaining--
	if depth > 32 || a.remaining <= 0 {
		return false
	}
	switch x := v.(type) {
	case *ssa.Function:
		for _, fn := range targets {
			if fn == x {
				return true
			}
		}
	case *ssa.MakeInterface:
		for _, fn := range targets {
			if recv := fn.Signature.Recv(); recv != nil && types.Identical(recv.Type(), x.X.Type()) {
				return true
			}
		}
	case *ssa.ChangeInterface:
		return a.covered(x.X, targets, depth+1)
	case *ssa.Phi:
		for _, e := range x.Edges {
			if !a.covered(e, targets, depth+1) {
				return false
			}
		}
		return len(x.Edges) > 0
	case *ssa.UnOp:
		if x.Op != token.MUL {
			return false
		}
		cells := []ssa.Value{x.X}
		if free, ok := x.X.(*ssa.FreeVar); ok {
			cells = a.captured[free]
		}
		for _, v := range cells {
			cell, ok := v.(*ssa.Alloc)
			if !ok {
				return false
			}
			found := false
			for _, ref := range *cell.Referrers() {
				switch r := ref.(type) {
				case *ssa.Store:
					if r.Addr != cell || !a.covered(r.Val, targets, depth+1) {
						return false
					}
					found = true
				case *ssa.UnOp:
				case *ssa.MakeClosure:
					if !onlyLoadsCapture(r, cell) {
						return false
					}
				default:
					return false
				}
			}
			if !found {
				return false
			}
		}
		return len(cells) > 0
	case *ssa.Call:
		fn := x.Call.StaticCallee()
		if fn == nil || fn.Pkg == nil || !a.packages[fn.Pkg.Pkg] {
			return false
		}
		returns := a.index(fn).returns
		for _, r := range returns {
			if len(r.Results) != 1 || !a.covered(r.Results[0], targets, depth+1) {
				return false
			}
		}
		return len(returns) > 0
	}
	return false
}

// Loading the pointer from a captured slot may mutate its pointee, but
// cannot replace the slot. Stores and forwarding the slot remain opaque.
func onlyLoadsCapture(c *ssa.MakeClosure, cell *ssa.Alloc) bool {
	for i, v := range c.Bindings {
		if v != cell {
			continue
		}
		for _, use := range *c.Fn.(*ssa.Function).FreeVars[i].Referrers() {
			if u, ok := use.(*ssa.UnOp); !ok || u.Op != token.MUL {
				return false
			}
		}
	}
	return true
}

// Keep exact dispatch across forwarding calls. A phi, load or opaque return
// still needs the full VTA coverage check.
func (a *analyzer) dispatchBinding(v ssa.Value, env bindings) binding {
	for {
		switch x := v.(type) {
		case *ssa.ChangeInterface:
			v = x.X
		case *ssa.Function:
			return binding{target: x}
		case *ssa.MakeInterface:
			b := binding{target: x}
			switch x.X.Type().Underlying().(type) {
			case *types.Pointer, *types.Map, *types.Slice, *types.Chan:
				b.address = a.locations(x.X, env, 0)
				b.contents = a.contents(x.X, env, 0)
			}
			return b
		default:
			return env[v]
		}
	}
}

func (a *analyzer) dynamic(c *ssa.CallCommon, parent bindings) *Summary {
	if a.remaining <= 0 {
		return uncertain("budget")
	}
	a.remaining--
	if !c.IsInvoke() {
		if fn, ok := parent[c.Value].target.(*ssa.Function); ok {
			return a.call(&ssa.CallCommon{Value: fn, Args: c.Args}, parent)
		}
	} else {
		receiver := c.Value
		for {
			change, ok := receiver.(*ssa.ChangeInterface)
			if !ok {
				break
			}
			receiver = change.X
		}
		box, direct := receiver.(*ssa.MakeInterface)
		if direct {
			receiver = box.X
		} else {
			box, _ = parent[receiver].target.(*ssa.MakeInterface)
		}
		if box != nil {
			prog := box.Parent().Prog
			method := prog.MethodSets.MethodSet(box.X.Type()).Lookup(c.Method.Pkg(), c.Method.Name())
			if method != nil {
				if fn := prog.MethodValue(method); fn != nil {
					args := append([]ssa.Value{receiver}, c.Args...)
					return a.call(&ssa.CallCommon{Value: fn, Args: args}, parent)
				}
			}
		}
	}
	targets := a.targets[c]
	s := newSummary()
	if len(targets) == 0 || !a.covered(c.Value, targets, 0) {
		s.Unknown["dynamic-or-builtin:"+c.Value.Name()] = true
	}
	for _, fn := range targets {
		a.remaining--
		if a.remaining <= 0 {
			s.Unknown["budget"] = true
			break
		}
		// Reuse the static external models with the receiver in argument 0.
		args := c.Args
		if c.IsInvoke() {
			receiver := c.Value
			if box, ok := receiver.(*ssa.MakeInterface); ok {
				receiver = box.X
			}
			args = append([]ssa.Value{receiver}, args...)
		}
		a.link(a.call(&ssa.CallCommon{Value: fn, Args: args}, parent), s)
	}
	return s
}
