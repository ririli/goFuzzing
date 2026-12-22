package analysis

import (
	"go/token"

	"golang.org/x/tools/go/ssa"
)

// A load through a private slot says nothing about its pointee.
func (p *projectIndex) privateAccess(v ssa.Value) bool {
	for {
		switch x := v.(type) {
		case *ssa.FieldAddr:
			v = x.X
		case *ssa.IndexAddr:
			v = x.X
		case *ssa.Slice:
			v = x.X
		case *ssa.Alloc, *ssa.MakeSlice, *ssa.MakeMap:
			if yes, ok := p.private[v]; ok {
				return yes
			}
			yes := localUses(v)
			p.private[v] = yes
			return yes
		default:
			return false
		}
	}
}

// A fresh allocation is private only if all uses, including uses of its
// derived addresses, stay local. Reject returns, captures and unknown calls.
func localUses(root ssa.Value) bool {
	queue := []ssa.Value{root}
	seen := map[ssa.Value]bool{}
	for len(queue) > 0 {
		v := queue[0]
		queue = queue[1:]
		if seen[v] {
			continue
		}
		seen[v] = true
		if v.Referrers() == nil {
			return false
		}
		for _, ref := range *v.Referrers() {
			switch x := ref.(type) {
			case *ssa.FieldAddr, *ssa.IndexAddr, *ssa.Slice, *ssa.Phi:
				queue = append(queue, ref.(ssa.Value))
			case *ssa.Store:
				if x.Addr != v || x.Val == v {
					return false
				}
			case *ssa.UnOp:
				if x.Op != token.MUL {
					return false
				}
			case *ssa.MapUpdate:
				if x.Map != v || x.Value == v || x.Key == v {
					return false
				}
			case *ssa.Index, *ssa.Lookup, *ssa.Range, *ssa.DebugRef, *ssa.BinOp:
			case *ssa.Call:
				b, ok := x.Call.Value.(*ssa.Builtin)
				if !ok {
					return false
				}
				switch b.Name() {
				case "len", "cap", "clear", "copy", "delete":
				case "append":
					if x.Call.Args[0] != v {
						return false
					}
					queue = append(queue, x)
				default:
					return false
				}
			default:
				return false
			}
		}
	}
	return true
}
