package passes

import (
	"go/ast"
	"go/token"
	"strconv"
)

// 在非切片节点旁插入语句时，astutil.Cursor 会 panic。保留各遍历回调原有的恢复行为。
func recoverInsertionPanic() {
	recover()
}

func NewArgCall(strPkg, strCallee string, vecExprArg []ast.Expr) *ast.CallExpr {
	newIdentPkg := &ast.Ident{
		NamePos: token.NoPos,
		Name:    strPkg,
		Obj:     nil,
	}
	newIdentCallee := &ast.Ident{
		NamePos: token.NoPos,
		Name:    strCallee,
		Obj:     nil,
	}
	var newCall *ast.CallExpr
	if strPkg != "" {
		fun := &ast.SelectorExpr{
			X:   newIdentPkg,
			Sel: newIdentCallee,
		}
		newCall = &ast.CallExpr{
			Fun:      fun,
			Lparen:   token.NoPos,
			Args:     vecExprArg,
			Ellipsis: token.NoPos,
			Rparen:   token.NoPos,
		}
	} else {
		newCall = &ast.CallExpr{
			Fun:      newIdentCallee,
			Lparen:   token.NoPos,
			Args:     vecExprArg,
			Ellipsis: token.NoPos,
			Rparen:   token.NoPos,
		}
	}
	return newCall
}

func NewArgCallExpr(strPkg, strCallee string, vecExprArg []ast.Expr) *ast.ExprStmt {
	newCall := NewArgCall(strPkg, strCallee, vecExprArg)
	newExpr := &ast.ExprStmt{X: newCall}
	return newExpr
}

// GenInstCallBF 生成单参数的 BF 插桩调用（仅 opId）
// 生成: operation.InstXxxBF(opId)
func GenInstCallBF(f string, id uint64) *ast.ExprStmt {
	return NewArgCallExpr(OperationImportName, f, []ast.Expr{
		&ast.BasicLit{Kind: token.INT, Value: strconv.FormatUint(id, 10)},
	})
}

// GenInstCallWithType 生成带操作类型的插桩调用
// 生成: operation.InstXxxAF(opId, obj, "opType")
func GenInstCallWithType(f string, obj ast.Expr, id uint64, opType string) *ast.ExprStmt {
	return NewArgCallExpr(OperationImportName, f, []ast.Expr{
		&ast.BasicLit{
			ValuePos: 0,
			Kind:     token.INT,
			Value:    strconv.FormatUint(id, 10),
		},
		obj,
		&ast.BasicLit{ // opType
			ValuePos: 0,
			Kind:     token.STRING,
			Value:    `"` + opType + `"`,
		},
	})
}
