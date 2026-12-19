package analysis

import (
	"fmt"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

func Analyze(root, path string) error {
	start := time.Now()
	abs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		return fmt.Errorf("SSA output must be a new file: %s", path)
	}
	sum, modules, err := snapshot(abs, true)
	if err != nil {
		return err
	}
	if len(modules) == 0 {
		return fmt.Errorf("no module in %s", abs)
	}
	config, err := buildConfig(abs)
	if err != nil {
		return err
	}
	m := &Manifest{Version: Version, Root: abs, Original: sum, Build: config, Modules: modules, Sites: make(map[string]*Summary), IDs: make(map[uint64]string)}
	for _, dir := range modules {
		if err := m.analyzeModule(dir); err != nil {
			return fmt.Errorf("analyze %s: %w", dir, err)
		}
	}
	fmt.Printf("[SSA] version=%d config=%q modules=%d sites=%d elapsed_ms=%d\n", Version, m.Build, len(modules), len(m.Sites), time.Since(start).Milliseconds())
	return m.Save(path)
}

func (m *Manifest) analyzeModule(dir string) error {
	start := time.Now()
	cfg := &packages.Config{Dir: dir, Mode: packages.LoadSyntax, Tests: true, BuildFlags: []string{"-race", "-mod=readonly"}}
	pkgs, err := packages.Load(cfg, "./...")
	if err != nil {
		return err
	}
	// Missing packages leave unmapped sites. Never analyze partial bodies.
	good := slices.DeleteFunc(pkgs, func(p *packages.Package) bool {
		if !p.IllTyped && len(p.Errors) == 0 {
			return false
		}
		fmt.Printf("[SSA_UNKNOWN] package=%q errors=%q\n", p.ID, p.Errors)
		return true
	})
	loaded := time.Now()
	prog, roots := ssautil.Packages(good, ssa.InstantiateGenerics)
	prog.Build()
	built := time.Now()
	a := analyzer{manifest: m, fset: prog.Fset, memo: make(map[contextKey]*Summary), active: make(map[*ssa.Function]bool)}
	// Include methods on private types as well as anonymous functions and init.
	visited := map[*ssa.Function]bool{}
	var visit func(*ssa.Function)
	visit = func(fn *ssa.Function) {
		if fn == nil || visited[fn] {
			return
		}
		visited[fn] = true
		for _, child := range fn.AnonFuncs {
			visit(child)
		}
		for _, block := range fn.Blocks {
			for _, ins := range block.Instrs {
				if launch, ok := ins.(*ssa.Go); ok {
					a.remaining = 10000
					a.launch(launch)
				}
			}
		}
	}
	for i, p := range roots {
		if p == nil {
			continue
		}
		visit(p.Func("init"))
		for _, obj := range good[i].TypesInfo.Defs {
			if f, ok := obj.(*types.Func); ok {
				visit(prog.FuncValue(f))
			}
		}
		for _, member := range p.Members {
			if fn, ok := member.(*ssa.Function); ok {
				visit(fn)
			}
		}
	}
	fmt.Printf("[SSA_MODULE] dir=%q packages=%d load_ms=%d build_ms=%d summary_ms=%d\n", dir, len(good), loaded.Sub(start).Milliseconds(), built.Sub(loaded).Milliseconds(), time.Since(built).Milliseconds())
	return nil
}

type binding struct{ address, contents Set }
type bindings map[ssa.Value]binding
type contextKey struct {
	fn   *ssa.Function
	args string
}
type analyzer struct {
	manifest  *Manifest
	fset      *token.FileSet
	memo      map[contextKey]*Summary
	active    map[*ssa.Function]bool
	remaining int
}

func (a *analyzer) position(pos token.Pos) string {
	p := a.fset.PositionFor(pos, false)
	return a.manifest.key(p.Filename, p.Offset)
}

// Collapse fields, slice elements and map entries into their containing
// object. A partial phi retains known alternatives AND an unknown marker.
func (a *analyzer) locations(v ssa.Value, env bindings, depth int) Set {
	a.remaining--
	if depth > 32 || a.remaining < 0 {
		return Set{"": true}
	}
	if s, ok := env[v]; ok {
		return s.address
	}
	switch x := v.(type) {
	case *ssa.UnOp:
		if x.Op == token.MUL {
			if loc := a.contents(x.X, env, depth+1); len(loc) > 0 {
				return loc
			}
		}
	case *ssa.Global:
		return Set{"global:" + x.String(): true}
	case *ssa.Alloc, *ssa.MakeSlice, *ssa.MakeMap, *ssa.MakeChan:
		if key := a.position(v.Pos()); key != "" {
			return Set{"alloc:" + key: true}
		}
	case *ssa.IndexAddr:
		return a.locations(x.X, env, depth+1)
	case *ssa.FieldAddr:
		return a.locations(x.X, env, depth+1)
	case *ssa.Slice:
		return a.locations(x.X, env, depth+1)
	case *ssa.ChangeType:
		return a.locations(x.X, env, depth+1)
	case *ssa.Phi:
		out := Set{}
		for _, edge := range x.Edges {
			maps.Copy(out, a.locations(edge, env, depth+1))
			if a.remaining < 0 {
				break
			}
		}
		return out
	}
	return Set{"": true}
}

// A closure often captures a cell containing a pointer, not the pointer
// itself. Include every direct store. Escaped cells may also be rewritten
// indirectly, so retain uncertainty alongside their known targets.
func (a *analyzer) contents(v ssa.Value, env bindings, depth int) Set {
	if b, ok := env[v]; ok {
		return b.contents
	}
	cell, ok := v.(*ssa.Alloc)
	if !ok || depth > 32 || a.remaining <= 0 {
		return nil
	}
	switch cell.Type().Underlying().(*types.Pointer).Elem().Underlying().(type) {
	case *types.Pointer, *types.Chan, *types.Slice, *types.Map:
	default:
		return nil
	}
	out := Set{}
	for _, ref := range *cell.Referrers() {
		if a.remaining <= 0 {
			out[""] = true
			break
		}
		switch x := ref.(type) {
		case *ssa.Store:
			if x.Addr == cell {
				maps.Copy(out, a.locations(x.Val, env, depth+1))
			} else {
				out[""] = true
			}
		case *ssa.UnOp:
		default:
			out[""] = true
		}
	}
	return out
}

func (a *analyzer) launch(g *ssa.Go) {
	t := a.call(g.Common(), nil)
	if key := a.position(g.Pos()); key != "" {
		if a.manifest.Sites[key] == nil {
			a.manifest.Sites[key] = newSummary()
		}
		a.manifest.Sites[key].merge(t)
	}
}

func uncertain(reason string) *Summary {
	s := newSummary()
	s.Unknown[reason] = true
	return s
}

// Only model operations whose user-memory effects are known. In particular,
// sync.Map, Pool and WaitGroup.Go must not inherit a package-wide exemption.
func (a *analyzer) external(fn *ssa.Function, c *ssa.CallCommon, env bindings) *Summary {
	if fn.Pkg == nil || len(c.Args) == 0 {
		return uncertain("external:" + fn.String())
	}
	s := newSummary()
	switch fn.Pkg.Pkg.Path() {
	case "sync":
		switch fn.String() {
		case "(*sync.Mutex).Lock", "(*sync.Mutex).Unlock", "(*sync.Mutex).TryLock",
			"(*sync.RWMutex).Lock", "(*sync.RWMutex).Unlock", "(*sync.RWMutex).TryLock",
			"(*sync.RWMutex).RLock", "(*sync.RWMutex).RUnlock", "(*sync.RWMutex).TryRLock",
			"(*sync.WaitGroup).Add", "(*sync.WaitGroup).Done", "(*sync.WaitGroup).Wait":
			return s
		case "(*sync.Once).Do":
			if len(c.Args) == 2 {
				return a.call(&ssa.CallCommon{Value: c.Args[1]}, env)
			}
		}
	case "sync/atomic":
		name := fn.Name()
		switch {
		case strings.HasPrefix(name, "Load"):
			a.access(s, c.Args[0], env, s.Reads)
		case strings.HasPrefix(name, "Store"):
			a.access(s, c.Args[0], env, s.Writes)
		case strings.HasPrefix(name, "Add"), strings.HasPrefix(name, "Swap"),
			strings.HasPrefix(name, "CompareAndSwap"), strings.HasPrefix(name, "And"), strings.HasPrefix(name, "Or"):
			a.access(s, c.Args[0], env, s.Reads)
			a.access(s, c.Args[0], env, s.Writes)
		default:
			return uncertain("external:" + fn.String())
		}
		return s
	}
	return uncertain("external:" + fn.String())
}

func (a *analyzer) call(c *ssa.CallCommon, parent bindings) *Summary {
	fn := c.StaticCallee()
	if fn == nil {
		if builtin, ok := c.Value.(*ssa.Builtin); ok {
			switch builtin.Name() {
			case "close", "cap", "min", "max", "complex", "real", "imag", "recover":
				return newSummary()
			case "len":
				s := newSummary()
				if _, ok := c.Args[0].Type().Underlying().(*types.Map); ok {
					a.access(s, c.Args[0], parent, s.Reads)
				}
				return s
			case "delete", "clear":
				s := newSummary()
				a.access(s, c.Args[0], parent, s.Writes)
				return s
			}
		}
		return uncertain("dynamic-or-builtin:" + c.Value.Name())
	}
	if len(fn.Blocks) == 0 {
		return a.external(fn, c, parent)
	}
	if a.active[fn] || len(a.active) >= 48 || a.remaining <= 0 {
		return uncertain("recursion-or-budget")
	}
	env := bindings{}
	var key strings.Builder
	bind := func(formal, actual ssa.Value) {
		switch formal.Type().Underlying().(type) {
		case *types.Pointer, *types.Map, *types.Slice, *types.Chan, *types.TypeParam:
			loc := a.locations(actual, parent, 0)
			contents := a.contents(actual, parent, 0)
			env[formal] = binding{loc, contents}
			fmt.Fprintf(&key, "%q/%q;", slices.Sorted(maps.Keys(loc)), slices.Sorted(maps.Keys(contents)))
		}
	}
	if len(fn.Params) != len(c.Args) {
		return uncertain("arguments")
	}
	for i, param := range fn.Params {
		bind(param, c.Args[i])
	}
	if len(fn.FreeVars) > 0 {
		closure, ok := c.Value.(*ssa.MakeClosure)
		if !ok || len(closure.Bindings) != len(fn.FreeVars) {
			return uncertain("closure")
		}
		for i, f := range fn.FreeVars {
			bind(f, closure.Bindings[i])
		}
	}
	k := contextKey{fn, key.String()}
	if s := a.memo[k]; s != nil {
		return s
	}
	a.active[fn] = true
	s := a.body(fn, env)
	delete(a.active, fn)
	if a.remaining > 0 {
		a.memo[k] = s
	}
	return s
}

func (a *analyzer) access(s *Summary, v ssa.Value, env bindings, dst Set) {
	for loc := range a.locations(v, env, 0) {
		if loc == "" {
			s.Unknown["unresolved:"+v.Name()] = true
		} else {
			dst[loc] = true
		}
	}
}

func (a *analyzer) body(fn *ssa.Function, env bindings) *Summary {
	s := newSummary()
	for _, b := range fn.Blocks {
		for _, ins := range b.Instrs {
			a.remaining--
			if a.remaining < 0 {
				s.Unknown["budget"] = true
				return s
			}
			switch x := ins.(type) {
			case *ssa.Go:
				// The module traversal analyzes each launch with its own budget.
				// Argument evaluation is already represented in this body.
			case ssa.CallInstruction:
				s.merge(a.call(x.Common(), env))
			case *ssa.Store:
				a.access(s, x.Addr, env, s.Writes)
			case *ssa.UnOp:
				if x.Op == token.MUL {
					a.access(s, x.X, env, s.Reads)
				}
			case *ssa.MapUpdate:
				a.access(s, x.Map, env, s.Writes)
			case *ssa.Lookup:
				a.access(s, x.X, env, s.Reads)
			case *ssa.Range:
				if _, ok := x.X.Type().Underlying().(*types.Map); ok {
					a.access(s, x.X, env, s.Reads)
				}
			case *ssa.Index:
				if _, ok := x.X.Type().Underlying().(*types.Slice); ok {
					a.access(s, x.X, env, s.Reads)
				}
			case *ssa.Send, *ssa.Select, *ssa.BinOp, *ssa.Panic,
				*ssa.Jump, *ssa.If, *ssa.Return, *ssa.Phi, *ssa.Extract, *ssa.RunDefers, *ssa.DebugRef,
				*ssa.Alloc, *ssa.MakeClosure, *ssa.Field, *ssa.FieldAddr, *ssa.ChangeType,
				*ssa.IndexAddr, *ssa.Slice, *ssa.MakeSlice, *ssa.MakeChan, *ssa.MakeMap,
				*ssa.MakeInterface, *ssa.ChangeInterface, *ssa.TypeAssert, *ssa.Next:
				// No additional direct user-memory access beyond the operands.
			default:
				s.Unknown[fmt.Sprintf("%T", ins)] = true
			}
		}
	}
	return s
}
