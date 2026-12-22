package analysis

import (
	"go/token"
	"go/types"
	"maps"

	"golang.org/x/tools/go/ssa"
)

// All instances of a declared field share the same may-store set. A missing
// source, escaped slot or whole-struct write must not prove independence.
type fieldFlow struct {
	name   string
	stores []ssa.Value
	open   bool
}

func (p *projectIndex) fieldSlot(f *ssa.FieldAddr) *fieldFlow {
	ptr, ok := f.X.Type().Underlying().(*types.Pointer)
	if !ok {
		return nil
	}
	name := p.field(ptr.Elem(), f.Field)
	if name == "" {
		return nil
	}
	slot := p.slots[name]
	if slot == nil {
		st := ptr.Elem().Underlying().(*types.Struct)
		slot = &fieldFlow{name: name, open: st.Field(f.Field).Exported()}
		p.slots[name] = slot
	}
	return slot
}

func (p *projectIndex) trackField(f *ssa.FieldAddr) {
	slot := p.fieldSlot(f)
	if slot == nil {
		return
	}
	for _, ref := range *f.Referrers() {
		switch x := ref.(type) {
		case *ssa.Store:
			if x.Addr == f {
				slot.stores = append(slot.stores, x.Val)
				continue
			}
		case *ssa.UnOp:
			if x.Op == token.MUL {
				continue
			}
		}
		slot.open = true
	}
}

func (a *analyzer) fieldContents(f *ssa.FieldAddr, env bindings, depth int) Set {
	// Prefer an exact local object over the union across all receivers.
	if values := localStores(f); len(values) > 0 {
		out := Set{}
		for _, v := range values {
			maps.Copy(out, a.locations(v, env, depth+1))
			if a.remaining <= 0 {
				out[""] = true
				break
			}
		}
		return out
	}
	slot := a.fieldSlot(f)
	if slot == nil || len(slot.stores) == 0 || depth > 32 || a.remaining <= 0 {
		return nil
	}
	out := Set{}
	if slot.open || a.overwritten[slot.name] {
		out[""] = true
	}
	for _, v := range slot.stores {
		// Stores come from other call contexts. Never bind them to the reader.
		maps.Copy(out, a.locations(v, nil, depth+1))
		if a.remaining <= 0 {
			out[""] = true
			break
		}
	}
	return out
}

// Rebind a static callee's returned pointers/containers to this call site.
// Keep every branch, including unresolvable results.
func (a *analyzer) result(c *ssa.Call, n int, parent bindings, depth int) Set {
	fn := c.Call.StaticCallee()
	if !a.ownsFunction(fn) || len(c.Call.Args) != len(fn.Params) || depth > 32 {
		return Set{"": true}
	}
	env := a.returnFrame(c, fn, parent, depth)
	out := Set{}
	for _, v := range a.index(fn).returns {
		if n < len(v.Results) {
			result := v.Results[n]
			if key := a.freshReturn(c, result); key != "" {
				out[key] = true
			} else {
				maps.Copy(out, a.locations(result, env, depth+1))
			}
		}
		if a.remaining <= 0 {
			out[""] = true
			break
		}
	}
	if len(out) == 0 {
		out[""] = true
	}
	return out
}

// Distinguish calls to a factory only when its allocation has no other
// use. A published alias would otherwise retain the original, unsplit key.
func (a *analyzer) freshReturn(c *ssa.Call, v ssa.Value) string {
	switch v.(type) {
	case *ssa.Alloc, *ssa.MakeSlice, *ssa.MakeMap, *ssa.MakeChan:
	default:
		return ""
	}
	for _, use := range *v.Referrers() {
		if _, ok := use.(*ssa.Return); !ok {
			return ""
		}
	}
	at, site := a.position(c.Pos()), a.position(v.Pos())
	if at == "" || site == "" {
		return ""
	}
	return "alloc:" + site + "@" + at
}

func (a *analyzer) returnFrame(c *ssa.Call, fn *ssa.Function, parent bindings, depth int) bindings {
	env := newBindings()
	bind := func(formal, actual ssa.Value) {
		switch formal.Type().Underlying().(type) {
		case *types.Pointer, *types.Map, *types.Slice, *types.Chan:
			env.values[formal] = binding{address: a.locations(actual, parent, depth+1), contents: a.contents(actual, parent, depth+1)}
		case *types.Signature, *types.Interface:
			env.values[formal] = a.directBinding(actual, parent)
		}
	}
	for i, v := range c.Call.Args {
		bind(fn.Params[i], v)
	}
	if closure, ok := c.Call.Value.(*ssa.MakeClosure); ok {
		for i, v := range closure.Bindings {
			bind(fn.FreeVars[i], v)
		}
	}
	return env
}
