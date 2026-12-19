package passes

// operation 运行时包（OP 钩子/InputOp 解析）的导入名/路径，
// ChRecPass/SelectPass/WgPass/TestPass 共用
var (
	OperationImportName = "gopie_operation"
	OperationImportPath = "toolkit/pkg/operation"
)

// goroutine 运行时包的导入名/路径，GoroutinePass/TestPass 共用
var (
	GortImportName = "gopie_goroutine"
	GortImportPath = "toolkit/pkg/goroutine"
)
