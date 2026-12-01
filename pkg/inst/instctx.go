package inst

import (
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io/ioutil"
	"log"
	"os"
	"path/filepath"
	"strings"
	"toolkit/pkg/utils/hash"
)

// NewInstContext 根据给定的 Golang 源文件创建 InstContext
func NewInstContext(goSrcFile string) (*InstContext, error) {
	oldSource, err := ioutil.ReadFile(goSrcFile)
	if err != nil {
		return nil, err
	}

	fs := token.NewFileSet()
	astF, err := parser.ParseFile(fs, goSrcFile, oldSource, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	stripCommentsForInst(astF)
	conf := types.Config{
		Importer: importer.ForCompiler(fs, "source", nil),
		Error: func(err error) {
			log.Printf("'%s' type checker: %s", goSrcFile, err)
		},
	}
	info := newTypeInfo()

	conf.Check(astF.Name.Name, fs, []*ast.File{astF}, info)

	return &InstContext{
		File:            goSrcFile,
		OriginalContent: oldSource,
		FS:              fs,
		Type:            info,
		AstFile:         astF,
		Metadata:        make(map[string]interface{}),
		opid:            hash.Hash64(goSrcFile), // 使用64位hash作为ID前缀，避免跨文件碰撞
	}, nil
}

// ResolvePackageTypes supplements single-file checking when a go statement
// uses a sibling declaration, such as a function returning multiple values.
func (ctx *InstContext) ResolvePackageTypes() {
	dir, current := filepath.Dir(ctx.File), filepath.Base(ctx.File)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	files := []*ast.File{ctx.AstFile}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || name == current || !strings.HasSuffix(name, ".go") ||
			(strings.HasSuffix(name, "_test.go") && !strings.HasSuffix(current, "_test.go")) {
			continue
		}
		if match, err := build.Default.MatchFile(dir, name); err != nil || !match {
			continue
		}
		peer, err := parser.ParseFile(ctx.FS, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil || peer.Name.Name != ctx.AstFile.Name.Name {
			continue
		}
		// Sibling signatures suffice, including when another inst process has
		// already wrapped the body with toolkit calls.
		for _, decl := range peer.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok {
				fn.Body = nil
			}
		}
		files = append(files, peer)
	}
	if len(files) == 1 {
		return
	}
	conf := types.Config{
		Importer:                 importer.ForCompiler(ctx.FS, "source", nil),
		DisableUnusedImportCheck: true,
		Error:                    func(error) {},
	}
	info := newTypeInfo()
	conf.Check(ctx.AstFile.Name.Name, ctx.FS, files, info)
	ctx.Type = info
}

func newTypeInfo() *types.Info {
	return &types.Info{
		Types:     make(map[ast.Expr]types.TypeAndValue),
		Defs:      make(map[*ast.Ident]types.Object),
		Uses:      make(map[*ast.Ident]types.Object),
		Instances: make(map[*ast.Ident]types.Instance),
	}
}

// stripCommentsForInst 剥离普通注释，仅保留 //go: 编译指令（如 //go:build）。
// 插桩会在语句间插入新节点，残留注释的位置关联会被 go/printer 错误地
// 织入新节点输出流（如把参数行尾注释插进注入的 defer 调用括号内），
// 产出无法编译的代码并触发 format.Node internal error。
func stripCommentsForInst(astF *ast.File) {
	if len(astF.Comments) == 0 {
		return
	}
	kept := make([]*ast.CommentGroup, 0, len(astF.Comments))
	for _, cg := range astF.Comments {
		directives := make([]*ast.Comment, 0, len(cg.List))
		for _, c := range cg.List {
			if strings.HasPrefix(c.Text, "//go:") {
				directives = append(directives, c)
			}
		}
		if len(directives) > 0 {
			cg.List = directives
			kept = append(kept, cg)
		}
	}
	astF.Comments = kept
}
