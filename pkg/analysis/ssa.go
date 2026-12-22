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

const siteBudget = 500_000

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
	fmt.Printf("[SSA] version=%d config=%q modules=%d sites=%d site_budget=%d elapsed_ms=%d\n", Version, m.Build, len(modules), len(m.Sites), siteBudget, time.Since(start).Milliseconds())
	return m.Save(path)
}

func (m *Manifest) analyzeModule(dir string) error {
	start := time.Now()
	pkgs, err := m.projectPackages(dir)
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
	a := analyzer{
		manifest: m, fset: prog.Fset, projectIndex: newProjectIndex(roots),
		memo: make(map[contextKey]*Summary), callers: map[*Summary][]*Summary{},
	}
	// Include methods on private types as well as anonymous functions and init.
	var visit func(*ssa.Function)
	visit = func(fn *ssa.Function) {
		if fn == nil || a.functions[fn] != nil {
			return
		}
		a.index(fn)
		for _, child := range fn.AnonFuncs {
			visit(child)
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
	if len(a.launches) > 0 {
		a.resolveCalls(prog)
	}
	for i := 0; i < len(a.launches); i++ {
		launch := a.launches[i]
		if m.moduleFor(prog.Fset.PositionFor(launch.Pos(), false).Filename) != dir {
			continue
		}
		a.remaining = siteBudget
		a.queries = make(map[query]Set)
		a.active = make(map[query]bool)
		a.launch(launch)
		if a.remaining <= 0 {
			a.work.exhausted++
		}
	}
	a.propagate()
	fmt.Printf("[SSA_WORK] dir=%q address=%d calls=%d dispatch=%d cache_hits=%d cycles=%d exhausted=%d\n",
		dir, a.work.address, a.work.calls, a.work.dispatch, a.work.hits, a.work.cycles, a.work.exhausted)
	fmt.Printf("[SSA_MODULE] dir=%q packages=%d load_ms=%d build_ms=%d summary_ms=%d\n", dir, len(good), loaded.Sub(start).Milliseconds(), built.Sub(loaded).Milliseconds(), time.Since(built).Milliseconds())
	return nil
}

type binding struct {
	address, contents Set
	target            ssa.Value
	capture           bindings
}

// Each binding frame identifies a distinct calling context.
type frame struct {
	values map[ssa.Value]binding
	id     uint64
}
type bindings = *frame

func newBindings() bindings { return &frame{values: map[ssa.Value]binding{}} }
func (env *frame) get(v ssa.Value) binding {
	if env == nil {
		return binding{}
	}
	return env.values[v]
}

type contextKey struct {
	fn   *ssa.Function
	args string
}
type analyzer struct {
	manifest *Manifest
	fset     *token.FileSet
	memo     map[contextKey]*Summary
	*projectIndex
	callers   map[*Summary][]*Summary
	depth     int
	remaining int
	work      struct{ address, calls, dispatch, hits, cycles, exhausted int }
	nextFrame uint64
	queries   map[query]Set
	active    map[query]bool
}

func (a *analyzer) position(pos token.Pos) string {
	p := a.fset.PositionFor(pos, false)
	return a.manifest.key(p.Filename, p.Offset)
}

// Array indices and map entries share a location. A partial phi retains
// known alternatives AND an unknown marker.
func (a *analyzer) resolveLocation(v ssa.Value, env bindings, depth int) Set {
	if s := env.get(v); s.address != nil {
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
		if key := a.globals[x]; key != "" {
			return Set{key: true}
		}
	case *ssa.Alloc, *ssa.MakeSlice, *ssa.MakeMap, *ssa.MakeChan:
		if key := a.position(v.Pos()); key != "" {
			return Set{"alloc:" + key: true}
		}
	case *ssa.IndexAddr:
		return a.locations(x.X, env, depth+1)
	case *ssa.FieldAddr:
		bases := a.locations(x.X, env, depth+1)
		ptr, ok := x.X.Type().Underlying().(*types.Pointer)
		if !ok {
			return bases
		}
		field := a.field(ptr.Elem(), x.Field)
		if field == "" {
			return bases
		}
		out := Set{}
		for base := range bases {
			if base == "" {
				out[field] = true
			} else {
				out[base+fieldSep+field] = true
			}
		}
		return out
	case *ssa.Slice:
		return a.locations(x.X, env, depth+1)
	case *ssa.ChangeType:
		if reinterpretsPointer(x) {
			// The cast may be evaluated by the launching goroutine, before
			// binding this argument. A type-based field fallback is invalid.
			return Set{incompatibleLayout: true}
		}
		return a.locations(x.X, env, depth+1)
	case *ssa.SliceToArrayPointer:
		return a.locations(x.X, env, depth+1)
	case *ssa.Call:
		if b, ok := x.Call.Value.(*ssa.Builtin); ok && b.Name() == "append" {
			loc := maps.Clone(a.locations(x.Call.Args[0], env, depth+1))
			if key := a.position(x.Pos()); key != "" {
				loc["alloc:"+key] = true
			}
			return loc
		}
		return a.result(x, 0, env, depth+1)
	case *ssa.Extract:
		if call, ok := x.Tuple.(*ssa.Call); ok {
			return a.result(call, x.Index, env, depth+1)
		}
	case *ssa.Phi:
		return a.phiLocations(x, env, depth)
	}
	return Set{"": true}
}

// A closure often captures a cell containing a pointer, not the pointer
// itself. Include every direct store. Escaped cells may also be rewritten
// indirectly, so retain uncertainty alongside their known targets.
func (a *analyzer) resolveContents(v ssa.Value, env bindings, depth int) Set {
	if b := env.get(v); b.address != nil {
		return b.contents
	}
	if f, ok := v.(*ssa.FieldAddr); ok {
		return a.fieldContents(f, env, depth)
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
		case *ssa.MakeClosure:
			if !onlyLoadsCapture(x, cell) {
				out[""] = true
			}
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
		a.link(t, a.manifest.Sites[key])
		if a.remaining <= 0 {
			a.manifest.Sites[key].Unknown["budget"] = true
		}
	}
}

func uncertain(reason string) *Summary {
	s := newSummary()
	s.Unknown[reason] = true
	return s
}

// Skip external bodies and unmodeled effects. Preserve known accesses to
// caller-owned memory and callbacks into the project at the call boundary.
func (a *analyzer) external(fn *ssa.Function, c *ssa.CallCommon, env bindings) *Summary {
	s := newSummary()
	if fn.Pkg == nil {
		return s
	}
	switch fn.Pkg.Pkg.Path() {
	case "bytes":
		switch fn.String() {
		case "bytes.Count", "bytes.Equal", "bytes.Index", "bytes.Contains", "bytes.Compare", "bytes.HasPrefix", "bytes.HasSuffix",
			"bytes.Clone", "bytes.EqualFold", "bytes.TrimSpace", "bytes.ToLower", "bytes.ToUpper":
			for _, arg := range c.Args {
				a.access(s, arg, env, false)
			}
			return s
		}
	case "sort":
		// Only a concrete boxed receiver gives us all three callbacks.
		if fn.Name() == "Sort" || fn.Name() == "Stable" {
			if box, ok := c.Args[0].(*ssa.MakeInterface); ok {
				methods := fn.Prog.MethodSets.MethodSet(box.X.Type())
				for _, name := range []string{"Len", "Less", "Swap"} {
					sel := methods.Lookup(nil, name)
					if sel == nil {
						return s
					}
					target := fn.Prog.MethodValue(sel)
					if target == nil || len(target.Params) == 0 {
						return s
					}
					call := &ssa.CallCommon{Value: target, Args: []ssa.Value{box.X}}
					for _, param := range target.Params[1:] {
						call.Args = append(call.Args, param)
					}
					a.link(a.call(call, env), s)
				}
				return s
			}
		}
	case "path/filepath":
		switch fn.String() {
		case "path/filepath.Walk", "path/filepath.WalkDir":
			// Walk runs the callback synchronously. Its external inputs have
			// unknown origins; retain the project's actual closure bindings.
			callback := &ssa.CallCommon{Value: c.Args[1]}
			if cast, ok := callback.Value.(*ssa.ChangeType); ok {
				callback.Value = cast.X
			}
			if target := callback.StaticCallee(); target != nil {
				for _, param := range target.Params {
					callback.Args = append(callback.Args, param)
				}
				return a.call(callback, env)
			}
		}
	case "strings":
		switch fn.String() {
		case "(*strings.Builder).String", "(*strings.Builder).Len", "(*strings.Builder).Cap":
			a.access(s, c.Args[0], env, false)
			return s
		case "(*strings.Builder).WriteString", "(*strings.Builder).WriteByte", "(*strings.Builder).WriteRune",
			"(*strings.Builder).Reset", "(*strings.Builder).Grow", "(*strings.Builder).Write":
			a.access(s, c.Args[0], env, true)
			if fn.Name() == "Write" {
				a.access(s, c.Args[1], env, false)
			}
			return s
		case "strings.Join":
			a.access(s, c.Args[0], env, false)
			return s
		}
	case "log/slog":
		switch fn.String() {
		case "(*log/slog.Logger).Debug", "(*log/slog.Logger).Info", "(*log/slog.Logger).Warn", "(*log/slog.Logger).Error":
			if writer := localSlogWriter(c.Args[0]); writer != nil && basicFormatArgs(c.Args[len(c.Args)-1]) {
				return a.formattedWrite(writer, env)
			}
		}
	case "log":
		switch fn.String() {
		case "(*log.Logger).Print", "(*log.Logger).Println", "(*log.Logger).Printf":
			if writer := localLogWriter(c.Args[0]); writer != nil && basicFormatArgs(c.Args[len(c.Args)-1]) {
				return a.formattedWrite(writer, env)
			}
		}
	case "fmt":
		switch fn.String() {
		case "fmt.Fprint", "fmt.Fprintln", "fmt.Fprintf":
			if basicFormatArgs(c.Args[len(c.Args)-1]) {
				return a.formattedWrite(c.Args[0], env)
			}
		}
	case "sync":
		if fn.String() == "(*sync.Once).Do" && len(c.Args) == 2 {
			return a.call(&ssa.CallCommon{Value: c.Args[1]}, env)
		}
	case "sync/atomic":
		if len(c.Args) == 0 {
			return s
		}
		name := fn.Name()
		switch {
		case strings.HasPrefix(name, "Load"):
			a.access(s, c.Args[0], env, false)
		case strings.HasPrefix(name, "Store"):
			a.access(s, c.Args[0], env, true)
		case strings.HasPrefix(name, "Add"), strings.HasPrefix(name, "Swap"),
			strings.HasPrefix(name, "CompareAndSwap"), strings.HasPrefix(name, "And"), strings.HasPrefix(name, "Or"):
			a.access(s, c.Args[0], env, false)
			a.access(s, c.Args[0], env, true)
		}
	}
	return s
}

func (a *analyzer) call(c *ssa.CallCommon, parent bindings) *Summary {
	return a.callBound(c, parent, parent)
}

// Arguments are evaluated by the caller. A returned closure's free variables
// belong to the frame that created it, which may be a different invocation.
func (a *analyzer) callBound(c *ssa.CallCommon, parent, capture bindings) *Summary {
	fn := c.StaticCallee()
	if fn == nil {
		if builtin, ok := c.Value.(*ssa.Builtin); ok {
			switch builtin.Name() {
			case "close", "cap", "min", "max", "complex", "real", "imag", "recover":
				return newSummary()
			case "len":
				s := newSummary()
				if _, ok := c.Args[0].Type().Underlying().(*types.Map); ok {
					a.access(s, c.Args[0], parent, false)
				}
				return s
			case "append", "copy":
				s := newSummary()
				for i, v := range c.Args {
					if _, ok := v.Type().Underlying().(*types.Slice); !ok {
						continue
					}
					if i == 0 {
						a.access(s, v, parent, true)
					}
					if i != 0 || builtin.Name() == "append" {
						a.access(s, v, parent, false)
					}
				}
				return s
			case "delete", "clear":
				s := newSummary()
				a.access(s, c.Args[0], parent, true)
				return s
			}
		}
		return a.dynamic(c, parent)
	}
	if !a.ownsFunction(fn) {
		return a.external(fn, c, parent)
	}
	if len(fn.Blocks) == 0 {
		return uncertain("missing-body:" + fn.String())
	}
	if a.depth >= 48 || a.remaining <= 0 {
		return uncertain("recursion-or-budget")
	}
	env := newBindings()
	var key strings.Builder
	bind := func(formal, actual ssa.Value, parent bindings) {
		switch formal.Type().Underlying().(type) {
		case *types.Pointer, *types.Map, *types.Slice, *types.Chan, *types.TypeParam:
			loc := a.locations(actual, parent, 0)
			contents := a.contents(actual, parent, 0)
			env.values[formal] = binding{address: loc, contents: contents}
			fmt.Fprintf(&key, "%q/%q;", slices.Sorted(maps.Keys(loc)), slices.Sorted(maps.Keys(contents)))
		case *types.Interface, *types.Signature:
			b := a.dispatchBinding(actual, parent)
			if b.target != nil {
				env.values[formal] = b
			}
			// Never merge two closure instances with different captured bindings.
			if b.capture != nil {
				if b.capture.id == 0 {
					a.nextFrame++
					b.capture.id = a.nextFrame
				}
				fmt.Fprintf(&key, "capture%d:", b.capture.id)
			}
			// The same box can be reached with different receiver locations.
			fmt.Fprintf(&key, "%p:%q/%q;", b.target, slices.Sorted(maps.Keys(b.address)), slices.Sorted(maps.Keys(b.contents)))
		}
	}
	if len(fn.Params) != len(c.Args) {
		return uncertain("arguments")
	}
	for i, param := range fn.Params {
		bind(param, c.Args[i], parent)
	}
	if len(fn.FreeVars) > 0 {
		closure, ok := c.Value.(*ssa.MakeClosure)
		if !ok || len(closure.Bindings) != len(fn.FreeVars) {
			return uncertain("closure")
		}
		for i, f := range fn.FreeVars {
			bind(f, closure.Bindings[i], capture)
		}
	}
	k := contextKey{fn, key.String()}
	if s := a.memo[k]; s != nil {
		return s
	}
	s := newSummary()
	a.memo[k] = s
	a.depth++
	a.body(s, fn, env)
	a.depth--
	if a.remaining <= 0 {
		delete(a.memo, k)
	}
	return s
}

func (a *analyzer) access(s *Summary, v ssa.Value, env bindings, write bool) {
	if a.privateAccess(v) {
		return
	}
	dst, fields, kinds := s.Reads, s.ReadFields, s.ReadKinds
	if write {
		dst, fields, kinds = s.Writes, s.WriteFields, s.WriteKinds
	}
	kind := "*"
	if ptr, ok := v.Type().Underlying().(*types.Pointer); ok {
		if basic, ok := ptr.Elem().Underlying().(*types.Basic); ok && basic.Kind() != types.UnsafePointer {
			kind = basic.Name()
		}
	}
	kinds[kind] = true
	for loc := range a.locations(v, env, 0) {
		if strings.HasPrefix(loc, incompatibleLayout) {
			s.Unknown["pointer-reinterpretation"] = true
			continue
		}
		if loc == "" {
			prefix := unknownRead
			if write {
				prefix = unknownWrite
			}
			s.Unknown[prefix+v.Name()] = true
			continue
		}
		dst[loc] = true
		for _, part := range strings.Split(loc, fieldSep) {
			if strings.HasPrefix(part, "field:") {
				fields[part] = true
			}
		}
	}
	switch t := v.Type().Underlying().(type) {
	case *types.Pointer:
		a.whole(t.Elem(), fields)
	case *types.Slice:
		// Bulk operations such as copy can touch entire struct elements.
		a.whole(t.Elem(), fields)
	}
	if a.remaining < 0 {
		s.Unknown["budget"] = true
	}
}

// Recognize simple formatting calls for the known writer models.
func basicFormatArgs(v ssa.Value) bool {
	if c, ok := v.(*ssa.Const); ok {
		return c.IsNil()
	}
	sl, ok := v.(*ssa.Slice)
	if !ok {
		return false
	}
	arr, ok := sl.X.(*ssa.Alloc)
	if !ok || arr.Comment != "varargs" {
		return false
	}
	for _, ref := range *arr.Referrers() {
		if ref == sl {
			continue
		}
		addr, ok := ref.(*ssa.IndexAddr)
		if !ok {
			return false
		}
		for _, use := range *addr.Referrers() {
			store, ok := use.(*ssa.Store)
			if !ok || store.Addr != addr {
				return false
			}
			box, ok := store.Val.(*ssa.MakeInterface)
			if !ok {
				return false
			}
			if _, ok := types.Unalias(box.X.Type()).(*types.Basic); !ok {
				return false
			}
		}
	}
	return true
}
