package fuzzer

import (
	"toolkit/internal/inference"
	"toolkit/pkg/analysis"
	"toolkit/pkg/bug"
)

// DefaultSSAMode applies to global entry search with a verified index.
const DefaultSSAMode = "prune"

type Config struct {
	Bin string
	Fn  string
	// GroupMembers is the JSON list passed to a generated group entry.
	GroupMembers string
	GroupRepeat  int

	DisabledInference     inference.Disabled
	DisableEntryReduction bool

	MaxWorker    int
	MaxExecution int // 仅用于非全局搜索
	SingleCrash  bool

	LogLevel string
	LogCh    chan string

	UseMutate bool

	// NoSchedule keeps instrumentation and signal collection but never feeds a
	// target pair or OP to the test binary.
	NoSchedule bool
	// RandomSelect replaces the feedback ranking with a uniform draw from the
	// same candidate pool. RandomSeed fixes the draw order for replay.
	RandomSelect  bool
	RandomSeed    int64
	TimeoutPolicy string
	SSAMode       string
	SSAIndex      *analysis.Index
	SSAReportDir  string

	TimeOut         int // 非全局搜索的单次执行上限（秒），全局搜索按预执行耗时计算
	RecoverTimeOut  int
	MaxFuzzTime     int    // 一次 Monitor.Start 整个 fuzzing 流程的墙钟时间上限（秒），0 = 不限时；与 TimeOut（单次执行超时）正交
	MaxQuit         int    // 仅用于非全局搜索
	MaxPreExecRound int    // 预执行轮次上限
	Phase           uint32 // 0=预执行种子收集, 1=fuzzing阶段 (CorpusGort写入, CorpusOp读取)

	// SharedBugs 跨测试共享的 bug 集合（可选）：Monitor 除写入自身
	// bugs 集外同时写入该集合，用于 fuzzing 结束后聚合输出
	// panic/data race 报告（见 cmd/fuzz 的 dumpBugReports）。
	SharedBugs *bug.Set
}

func DefaultConfig() *Config {
	return &Config{
		SSAMode:         DefaultSSAMode,
		MaxWorker:       5,
		MaxExecution:    10000,
		SingleCrash:     false,
		LogLevel:        "normal",
		UseMutate:       true,
		TimeOut:         30,
		RecoverTimeOut:  100,
		MaxFuzzTime:     0, // 0 = 不限时，保持默认行为
		MaxQuit:         500,
		MaxPreExecRound: 30,
	}
}
