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
					a.launch(launch, nil)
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

func (a *analyzer) launch(g *ssa.Go, env bindings) *Summary {
	t := a.call(g.Common(), env)
	if key := a.position(g.Pos()); key != "" {
		if a.manifest.Sites[key] == nil {
			a.manifest.Sites[key] = newSummary()
		}
		a.manifest.Sites[key].merge(t, false)
	}
	return t
}

func uncertain(reason string) *Summary {
	s := newSummary()
	s.Local = false
	s.Unknown[reason] = true
	return s
}

func (a *analyzer) call(c *ssa.CallCommon, parent bindings) *Summary {
	fn := c.StaticCallee()
	if fn == nil {
		if builtin, ok := c.Value.(*ssa.Builtin); ok && builtin.Name() == "close" {
			s := newSummary()
			s.Sync["close"] = true
			a.access(s, c.Args[0], parent, s.Sync)
			return s
		}
		return uncertain("dynamic-or-builtin:" + c.Value.Name())
	}
	if len(fn.Blocks) == 0 {
		path := ""
		if fn.Pkg != nil {
			path = fn.Pkg.Pkg.Path()
		}
		if path == "sync" || path == "sync/atomic" {
			s := newSummary()
			s.Local = false
			s.Sync[fn.String()] = true
			if len(c.Args) > 0 {
				a.access(s, c.Args[0], parent, s.Sync)
			}
			// e.g. Once.Do and Pool.Get may invoke user code.
			s.Unknown["external:"+fn.String()] = true
			return s
		}
		return uncertain("external:" + fn.String())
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
	s.Local = false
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
		for _, next := range b.Succs {
			if next.Index <= b.Index {
				s.Unknown["possible-loop"] = true
			}
		}
		for _, ins := range b.Instrs {
			a.remaining--
			if a.remaining < 0 {
				s.merge(uncertain("budget"), false)
				return s
			}
			switch x := ins.(type) {
			case *ssa.Go:
				s.merge(a.launch(x, env), true)
			case ssa.CallInstruction:
				s.merge(a.call(x.Common(), env), false)
			case *ssa.Store:
				a.access(s, x.Addr, env, s.Writes)
			case *ssa.UnOp:
				switch x.Op {
				case token.MUL:
					a.access(s, x.X, env, s.Reads)
				case token.ARROW:
					s.Sync["receive"] = true
					a.access(s, x.X, env, s.Sync)
				case token.SUB, token.NOT, token.XOR:
				default:
					s.Unknown[x.Op.String()] = true
				}
			case *ssa.MapUpdate:
				a.access(s, x.Map, env, s.Writes)
			case *ssa.Lookup:
				a.access(s, x.X, env, s.Reads)
			case *ssa.Range:
				a.access(s, x.X, env, s.Reads)
			case *ssa.Send:
				s.Sync["send"] = true
				a.access(s, x.Chan, env, s.Sync)
			case *ssa.Select:
				s.Sync["select"] = true
				for _, state := range x.States {
					a.access(s, state.Chan, env, s.Sync)
				}
			case *ssa.BinOp:
				switch x.Op {
				case token.QUO, token.REM, token.SHL, token.SHR:
					s.Unknown["potential-panic"] = true
				case token.EQL, token.NEQ:
					if _, ok := x.X.Type().Underlying().(*types.Basic); !ok {
						s.Unknown["comparison"] = true
					}
				}
			case *ssa.Jump, *ssa.If, *ssa.Return, *ssa.Phi, *ssa.Extract, *ssa.RunDefers, *ssa.DebugRef:
			case *ssa.Alloc, *ssa.MakeClosure, *ssa.Field, *ssa.FieldAddr, *ssa.ChangeType:
				s.Local = false
			case *ssa.IndexAddr, *ssa.Index, *ssa.Slice, *ssa.MakeSlice, *ssa.MakeChan, *ssa.MakeMap:
				s.Unknown["bounds-or-allocation"] = true
			default:
				s.Unknown[fmt.Sprintf("%T", ins)] = true
			}
		}
	}
	maps.Copy(s.TreeReads, s.Reads)
	maps.Copy(s.TreeWrites, s.Writes)
	if len(s.Unknown)+len(s.Sync) > 0 {
		s.Local = false
	}
	return s
}
