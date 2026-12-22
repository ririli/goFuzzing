package analysis

import (
	"go/token"
	"go/types"
	"maps"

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
		if p.ownsFunction(fn) {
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
type coverageCheck struct {
	*analyzer
	targets []*ssa.Function
	seen    map[ssa.Value]bool
}

func (a *analyzer) covered(v ssa.Value, targets []*ssa.Function) bool {
	check := coverageCheck{a, targets, map[ssa.Value]bool{}}
	return check.visit(v, 0)
}

func (a *coverageCheck) visit(v ssa.Value, depth int) bool {
	if result, ok := a.seen[v]; ok {
		return result
	}
	a.seen[v] = false // an unresolved cycle cannot prove full coverage
	ok := a.check(v, depth)
	a.seen[v] = ok
	return ok
}

func (a *coverageCheck) check(v ssa.Value, depth int) bool {
	targets := a.targets
	a.work.dispatch++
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
		return a.visit(x.X, depth+1)
	case *ssa.Phi:
		for _, e := range x.Edges {
			if !a.visit(e, depth+1) {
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
					if r.Addr != cell || !a.visit(r.Val, depth+1) {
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
		return a.coveredResult(x, 0, depth)
	case *ssa.Extract:
		if call, ok := x.Tuple.(*ssa.Call); ok {
			return a.coveredResult(call, x.Index, depth)
		}
	}
	return false
}

func (a *coverageCheck) coveredResult(call *ssa.Call, n int, depth int) bool {
	fn := call.Call.StaticCallee()
	if !a.ownsFunction(fn) {
		return false
	}
	returns := a.index(fn).returns
	for _, r := range returns {
		if n >= len(r.Results) || !a.visit(r.Results[n], depth+1) {
			return false
		}
	}
	return len(returns) > 0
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

// Specialize only single, fully known targets. Other dispatches retain VTA.
func (a *analyzer) dispatchBinding(v ssa.Value, env bindings) binding {
	if b := a.directBinding(v, env); b.target != nil {
		return b
	}
	switch v.Type().Underlying().(type) {
	case *types.Interface:
		return a.returnedReceiver(v, env)
	case *types.Signature:
		if choices, ok := a.callbacks(v, env, 0); ok && len(choices) == 1 {
			return choices[0]
		}
	}
	return binding{}
}

// A single return instruction may yield multiple values. Bind the concrete
// receiver at the selected result index in the factory's argument frame.
func (a *analyzer) returnedReceiver(v ssa.Value, env bindings) binding {
	call, _ := v.(*ssa.Call)
	n := 0
	if result, ok := v.(*ssa.Extract); ok {
		call, _ = result.Tuple.(*ssa.Call)
		n = result.Index
	}
	if call == nil || a.remaining <= 0 {
		return binding{}
	}
	fn := call.Call.StaticCallee()
	if !a.ownsFunction(fn) || len(call.Call.Args) != len(fn.Params) {
		return binding{}
	}
	returns := a.index(fn).returns
	if len(returns) != 1 || n >= len(returns[0].Results) {
		return binding{}
	}
	return a.directBinding(returns[0].Results[n], a.returnFrame(call, fn, env, 0))
}

func (a *analyzer) directBinding(v ssa.Value, env bindings) binding {
	for {
		switch x := v.(type) {
		case *ssa.ChangeInterface:
			v = x.X
		case *ssa.Function:
			if len(x.FreeVars) > 0 {
				return binding{}
			}
			return binding{target: x}
		case *ssa.MakeClosure:
			return binding{target: x, capture: env}
		case *ssa.MakeInterface:
			b := binding{target: x}
			switch x.X.Type().Underlying().(type) {
			case *types.Pointer, *types.Map, *types.Slice, *types.Chan:
				b.address = a.locations(x.X, env, 0)
				b.contents = a.contents(x.X, env, 0)
			}
			return b
		default:
			return env.get(v)
		}
	}
}

func (a *analyzer) dynamic(c *ssa.CallCommon, parent bindings) *Summary {
	if a.remaining <= 0 {
		return uncertain("budget")
	}
	a.work.dispatch++
	a.remaining--
	if !c.IsInvoke() {
		if choices, ok := a.callbacks(c.Value, parent, 0); ok && len(choices) > 0 {
			s := newSummary()
			for _, choice := range choices {
				call := &ssa.CallCommon{Value: choice.target, Args: c.Args}
				a.link(a.callBound(call, parent, choice.capture), s)
			}
			return s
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
			bound := a.dispatchBinding(receiver, parent)
			box, _ = bound.target.(*ssa.MakeInterface)
			if box != nil && parent.get(receiver).target == nil {
				// Keep the caller frame immutable for cached address queries.
				overlay := newBindings()
				if parent != nil {
					maps.Copy(overlay.values, parent.values)
				}
				overlay.values[receiver] = bound
				parent = overlay
			}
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
	if len(targets) == 0 || !a.covered(c.Value, targets) {
		s.Unknown["dynamic-or-builtin:"+c.Value.Name()] = true
	}
	for _, fn := range targets {
		a.work.dispatch++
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
