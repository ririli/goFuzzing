package passes

import (
	"fmt"
	"go/ast"
	"go/token"
	"toolkit/pkg/inst"

	"golang.org/x/tools/go/ast/astutil"
)

var (
	SelectInstNeed = "SelectNeedInst"
	// 导入常量复用 global.go 的 OperationImportName/OperationImportPath
)

type SelectPass struct {
}

func RunSelectPass(in, out string) error {
	return runFilePass(&SelectPass{}, in, out)
}

func (p *SelectPass) Before(iCtx *inst.InstContext) {
	iCtx.SetMetadata(SelectInstNeed, false)
}

func (p *SelectPass) After(iCtx *inst.InstContext) {
	need, _ := iCtx.GetMetadata(SelectInstNeed)
	needinst := need.(bool)
	if needinst {
		inst.AddImport(iCtx.FS, iCtx.AstFile, OperationImportName, OperationImportPath)
	}
}

func (p *SelectPass) GetPostApply(iCtx *inst.InstContext) func(*astutil.Cursor) bool {
	return func(c *astutil.Cursor) bool {
		return true
	}
}

func (p *SelectPass) GetPreApply(iCtx *inst.InstContext) func(*astutil.Cursor) bool {
	return func(c *astutil.Cursor) bool {
		defer recoverInsertionPanic()

		switch concrete := c.Node().(type) {

		case *ast.SelectStmt:
			cases := concrete.Body.List
			for _, x := range cases {
				if _, ok := x.(*ast.CommClause); !ok {
					return true
				}
				comm, _ := x.(*ast.CommClause)
				switch concrete := comm.Comm.(type) {
				case *ast.SendStmt: // send
					id := iCtx.GetNewOpId()
					Add(concrete.Pos(), id)
					// Capture the address while Go evaluates this select operand.
					// Re-evaluating the channel in the chosen body changes side effects.
					addr := ast.NewIdent(fmt.Sprintf("_select_addr_%d", id))
					c.InsertBefore(&ast.DeclStmt{Decl: &ast.GenDecl{Tok: token.VAR, Specs: []ast.Spec{
						&ast.ValueSpec{Names: []*ast.Ident{addr}, Type: ast.NewIdent("uint64")},
					}}})
					concrete.Chan = NewArgCall(OperationImportName, "CaptureSelectChannel", []ast.Expr{
						concrete.Chan, &ast.UnaryExpr{Op: token.AND, X: addr},
					})
					newCall := GenInstCallWithType("InstChSelectAFAddr", addr, id, "send")
					comm.Body = append([]ast.Stmt{newCall}, comm.Body...)
					iCtx.SetMetadata(SelectInstNeed, true)
				}
			}
		}

		return true
	}
}
