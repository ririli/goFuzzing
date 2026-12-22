package analysis

import (
	"go/types"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
)

// Only load bodies for packages owned by this source copy. In a multi-module
// checkout ./... stops at nested go.mod files. Ask for local imports explicitly
// so the caller and its local dependencies share one SSA program.
func (m *Manifest) projectPackages(dir string) ([]*packages.Package, error) {
	cfg := &packages.Config{Dir: dir, Tests: true, BuildFlags: []string{"-race", "-mod=readonly"}}
	patterns := []string{"./..."}
	if len(m.Modules) > 1 {
		cfg.Mode = packages.NeedName | packages.NeedFiles | packages.NeedImports | packages.NeedDeps
		roots, err := packages.Load(cfg, patterns...)
		if err != nil {
			return nil, err
		}
		extra := Set{}
		packages.Visit(roots, func(p *packages.Package) bool {
			if !m.owns(p) {
				return false
			}
			if m.moduleFor(p.GoFiles[0]) != dir {
				extra[p.PkgPath] = true
			}
			return true
		}, nil)
		patterns = append(patterns, slices.Sorted(maps.Keys(extra))...)
	}
	cfg.Mode = packages.LoadSyntax
	pkgs, err := packages.Load(cfg, patterns...)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(pkgs, func(p *packages.Package) bool { return len(p.GoFiles) > 0 && !m.owns(p) }), nil
}

func withinDir(dir, file string) bool {
	return strings.HasPrefix(file, dir+string(filepath.Separator))
}

func (m *Manifest) moduleFor(file string) string {
	var module string
	for _, dir := range m.Modules {
		if len(dir) > len(module) && withinDir(dir, file) {
			module = dir
		}
	}
	return module
}

func (m *Manifest) owns(p *packages.Package) bool {
	if len(p.GoFiles) == 0 {
		return false
	}
	for _, file := range p.GoFiles {
		if !withinDir(m.Root, file) || strings.Contains(filepath.ToSlash(file[len(m.Root):]), "/vendor/") {
			return false
		}
	}
	return true
}

// Package declarations give stable names even when the receiver instance
// cannot be recovered at a go statement. Do not index dependency members.
type projectIndex struct {
	packages    map[*types.Package]bool
	globals     map[*ssa.Global]string
	fields      map[*types.TypeName][]string
	functions   map[*ssa.Function]*functionAccess
	launches    []*ssa.Go
	slots       map[string]*fieldFlow
	overwritten Set
	targets     map[*ssa.CallCommon][]*ssa.Function
	captured    map[*ssa.FreeVar][]ssa.Value
	private     map[ssa.Value]bool
}

// Instantiations and synthetic method wrappers may lack an SSA package.
// Use the declaration's package so project code is not silently skipped.
func (p *projectIndex) ownsFunction(fn *ssa.Function) bool {
	for ; fn != nil; fn = fn.Parent() {
		if fn.Pkg != nil {
			return p.packages[fn.Pkg.Pkg]
		}
		if obj := fn.Object(); obj != nil {
			return p.packages[obj.Pkg()]
		}
	}
	return false
}

func newProjectIndex(roots []*ssa.Package) *projectIndex {
	p := &projectIndex{
		private:   map[ssa.Value]bool{},
		packages:  map[*types.Package]bool{},
		globals:   map[*ssa.Global]string{},
		fields:    map[*types.TypeName][]string{},
		functions: map[*ssa.Function]*functionAccess{},
		slots:     map[string]*fieldFlow{}, overwritten: Set{},
		targets: map[*ssa.CallCommon][]*ssa.Function{}, captured: map[*ssa.FreeVar][]ssa.Value{},
	}
	for _, pkg := range roots {
		if pkg == nil {
			continue
		}
		p.packages[pkg.Pkg] = true
		for _, member := range pkg.Members {
			switch x := member.(type) {
			case *ssa.Global:
				p.globals[x] = "global:" + x.String()
			case *ssa.Type:
				t, ok := x.Type().(*types.Named)
				if !ok {
					continue
				}
				st, ok := t.Underlying().(*types.Struct)
				if !ok {
					continue
				}
				names := make([]string, st.NumFields())
				for i := range names {
					names[i] = "field:" + pkg.Pkg.Path() + "." + t.Obj().Name() + "." + st.Field(i).Name()
				}
				p.fields[t.Obj()] = names
			}
		}
	}
	return p
}

func (p *projectIndex) field(t types.Type, i int) string {
	if n, ok := types.Unalias(t).(*types.Named); ok {
		if names := p.fields[n.Obj()]; i < len(names) {
			return names[i]
		}
	}
	return ""
}

// A whole-value store/load overlaps every by-value subfield. Stop at
// pointers: accessing a pointer slot does not access its pointee.
func (p *projectIndex) whole(t types.Type, fields Set) {
	switch v := t.Underlying().(type) {
	case *types.Array:
		p.whole(v.Elem(), fields)
	case *types.Struct:
		for i := 0; i < v.NumFields(); i++ {
			if name := p.field(t, i); name != "" {
				fields[name] = true
			}
			p.whole(v.Field(i).Type(), fields)
		}
	}
}
