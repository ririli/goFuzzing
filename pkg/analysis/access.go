package analysis

import (
	"fmt"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/ssa"
)

// Index the operation once, then bind its address separately for each call
// context. Ordinary calls and defers propagate accesses, launches never do.
type functionAccess struct {
	reads, writes []ssa.Value
	calls         []*ssa.CallCommon
	returns       []*ssa.Return
	unknown       Set
}

func (p *projectIndex) index(fn *ssa.Function) *functionAccess {
	if f := p.functions[fn]; f != nil {
		return f
	}
	f := &functionAccess{unknown: Set{}}
	p.functions[fn] = f
	for _, b := range fn.Blocks {
		for _, ins := range b.Instrs {
			switch x := ins.(type) {
			case *ssa.Go:
				p.launches = append(p.launches, x)
			case *ssa.Return:
				f.returns = append(f.returns, x)
			case *ssa.FieldAddr:
				p.trackField(x)
			case *ssa.MakeClosure:
				fn := x.Fn.(*ssa.Function)
				for i, v := range x.Bindings {
					free := fn.FreeVars[i]
					p.captured[free] = append(p.captured[free], v)
				}
			case ssa.CallInstruction:
				f.calls = append(f.calls, x.Common())
			case *ssa.Store:
				p.whole(x.Val.Type(), p.overwritten)
				// The compiler fills the fresh variadic array before the call
				// can publish it. Do not conflate these stores across instances.
				if addr, ok := x.Addr.(*ssa.IndexAddr); ok {
					if arr, ok := addr.X.(*ssa.Alloc); ok && arr.Comment == "varargs" {
						continue
					}
				}
				f.writes = append(f.writes, x.Addr)
			case *ssa.UnOp:
				if x.Op == token.MUL {
					f.reads = append(f.reads, x.X)
				}
			case *ssa.MapUpdate:
				f.writes = append(f.writes, x.Map)
			case *ssa.Lookup:
				f.reads = append(f.reads, x.X)
			case *ssa.Range:
				if _, ok := x.X.Type().Underlying().(*types.Map); ok {
					f.reads = append(f.reads, x.X)
				}
			case *ssa.Index:
				if _, ok := x.X.Type().Underlying().(*types.Slice); ok {
					f.reads = append(f.reads, x.X)
				}
			case *ssa.ChangeType:
				// Reinterpreting *A as *B may give the same bytes different field names.
				if reinterpretsPointer(x) {
					f.unknown["pointer-reinterpretation"] = true
				}
			case *ssa.Convert:
				if isUnsafe(x.Type()) || isUnsafe(x.X.Type()) {
					f.unknown["unsafe-conversion"] = true
				} else if _, ok := x.X.Type().Underlying().(*types.Slice); ok {
					f.reads = append(f.reads, x.X)
				}
			case *ssa.Send, *ssa.Select, *ssa.BinOp, *ssa.Panic,
				*ssa.Jump, *ssa.If, *ssa.Phi, *ssa.Extract, *ssa.RunDefers, *ssa.DebugRef,
				*ssa.Alloc, *ssa.Field,
				*ssa.IndexAddr, *ssa.Slice, *ssa.MakeSlice, *ssa.MakeChan, *ssa.MakeMap,
				*ssa.MakeInterface, *ssa.ChangeInterface, *ssa.TypeAssert, *ssa.Next:
				// No additional user-memory access beyond the operands.
			default:
				f.unknown[fmt.Sprintf("%T", ins)] = true
			}
		}
	}
	return f
}

const incompatibleLayout = "incompatible-layout:"

func reinterpretsPointer(x *ssa.ChangeType) bool {
	_, pointer := x.Type().Underlying().(*types.Pointer)
	return pointer && !types.Identical(x.Type().Underlying(), x.X.Type().Underlying())
}

func isUnsafe(t types.Type) bool {
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Kind() == types.UnsafePointer
}

func (a *analyzer) body(s *Summary, fn *ssa.Function, env bindings) {
	f := a.index(fn)
	for reason := range f.unknown {
		s.Unknown[reason] = true
	}
	for _, v := range f.reads {
		a.access(s, v, env, false)
	}
	for _, v := range f.writes {
		a.access(s, v, env, true)
	}
	for _, c := range f.calls {
		a.work.calls++
		a.remaining--
		if a.remaining < 0 {
			s.Unknown["budget"] = true
			return
		}
		a.link(a.call(c, env), s)
	}
}

// Resolve cycles among ordinary calls by propagating only growing summaries.
// The site summaries are sinks; no edge leads from a child back to its parent.
func (a *analyzer) link(from, to *Summary) {
	if from != to {
		a.callers[from] = append(a.callers[from], to)
	}
}

func (a *analyzer) propagate() {
	a.propagateSet(func(s *Summary) Set { return s.Reads })
	a.propagateSet(func(s *Summary) Set { return s.Writes })
	a.propagateSet(func(s *Summary) Set { return s.ReadFields })
	a.propagateSet(func(s *Summary) Set { return s.WriteFields })
	a.propagateSet(func(s *Summary) Set { return s.Unknown })
	a.propagateSet(func(s *Summary) Set { return s.ReadKinds })
	a.propagateSet(func(s *Summary) Set { return s.WriteKinds })
}

// Only launch sites consume transitive facts. Use a generation stamp for
// intermediate contexts instead of copying every fact into every caller.
func (a *analyzer) propagateSet(selectSet func(*Summary) Set) {
	users := make(map[string][]*Summary)
	for fn := range a.callers {
		for key := range selectSet(fn) {
			users[key] = append(users[key], fn)
		}
	}
	seen := make(map[*Summary]int, len(a.callers))
	generation := 0
	var queue []*Summary
	for key, sources := range users {
		generation++
		queue = append(queue[:0], sources...)
		for _, source := range sources {
			seen[source] = generation
		}
		for i := 0; i < len(queue); i++ {
			for _, caller := range a.callers[queue[i]] {
				if seen[caller] == generation {
					continue
				}
				seen[caller] = generation
				if len(a.callers[caller]) == 0 {
					selectSet(caller)[key] = true
				} else {
					queue = append(queue, caller)
				}
			}
		}
	}
}
