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
					for i, b := range r.Bindings {
						if b == cell {
							for _, use := range *r.Fn.(*ssa.Function).FreeVars[i].Referrers() {
								if _, ok := use.(*ssa.UnOp); !ok {
									return false
								}
							}
						}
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

func (a *analyzer) dynamic(c *ssa.CallCommon, parent bindings) *Summary {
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
		if fn.Pkg == nil || !a.packages[fn.Pkg.Pkg] || len(fn.Blocks) == 0 {
			s.Unknown["external:"+fn.String()] = true
			continue
		}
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
