# G 模式全局搜索的入口对过滤与排序

两个开关独立生效，作用于同一测试会话里的 Entry–Entry 实例对。G 模式默认启用 SSA 直接内存冲突筛选和两跳超时降权。AfterGo 和 OP 沿用原逻辑。

| 选项 | 行为 |
|---|---|
| `--timeout-policy downweight` | 常规排序使用传递降权，首次探索沿用原评分 |
| `--timeout-policy prune` | 暂时跳过推断命中的入口对，包括探索槽。覆盖补全按主搜索结束时的证据过滤 |
| `--timeout-policy off` | 关闭两跳推断，保留原有自身超时和结构邻居惩罚 |
| `--ssa-mode off` | 不读取摘要 |
| `--ssa-mode record` | 统计判断结果，仍然派发 |
| `--ssa-mode prune` | 默认，剔除摘要完整且没有直接内存冲突的目标 |

## 用法

按[实验操作指南](experiments.md)准备工具和独立实验目录。下例用自造的 SYNTH/caseone 模块，假定已经设置 WSL 原生文件系统中的 `GOPIE_SANDBOX` 并在其 `gopie` 目录构建了两个工具。原始目录 `proj/SYNTH/caseone` 需保留 Git 仓库，脚本会复制出 `caseoneG`。

```bash
bash scripts/prepare_copy.sh --project-dir SYNTH --copy-name caseone --mode G
bash scripts/run_full.sh \
  --bin-dir "$GOPIE_SANDBOX/gopie/testbins/caseoneG" \
  --out-dir "$GOPIE_SANDBOX/exp/default" --granularity goroutine \
  --timeout 500 --fuzz-time 2400 --recover-timeout 200 --resume
```

准备阶段可用 `--no-ssa` 跳过分析，原有 `--ssa` 参数仍可用。运行阶段用 `--ssa-mode off` 关闭过滤，或用 `--ssa-mode record` 只记录判断。切换运行策略无需重新插桩，使用独立结果目录。续跑原先关闭 SSA 的实验时沿用 `--ssa-mode off`。

`run_full.sh` 和 G 模式的 `fuzz --task full`、`lite` 默认读取二进制所在目录的 `.gopie-ssa.json`。可用 `--ssa-file` 显式指定摘要。旧副本缺少摘要时会提示并保留所有入口对，不重新插桩。随机对照关闭超时推断，在 SSA 筛选后的候选池里随机选取。

## 静态分析与构建绑定

1. `prepare_copy.sh --mode G` 在接入本地 replace 后默认调用 `fuzz --task analyze`。逐模块用 `go/packages` 加载带测试和 race 构建条件的 `./...`，构建 SSA。结果先写入新副本的 `.gopie-ssa.json`。构建日志的 `SSA_MODULE` 分列加载、构建、摘要耗时。包有类型错误时跳过并记录 `SSA_UNKNOWN`。
2. `--task inst` 在改写前核对源码、模块文件和构建配置。SSA 和 AST 都使用原始文件字节偏移，不受行号指令和遍历顺序影响。逐文件插桩进程回报实际 GID，协调进程按模块目录、相对文件名和偏移关联摘要。插桩后保存 Go 源码指纹，允许脚本追加 toolkit 依赖和 tidy。
3. `--task bins` 校验插桩后的源码，再记录成功构建的测试二进制 SHA-256。准备脚本给这三个任务传同一个 `--path` 和 `--ssa-file`，编译完成后把最终摘要复制到二进制目录。单独调用这三个任务时仍需显式传入摘要路径。运行时按二进制验证摘要，缺失、版本不兼容、GID 冲突或哈希不匹配都保留对应目标。分析产物仅供本次构建使用。
4. 先做结构合法性判断，再按完整路径的 `Site()` 查询静态摘要。自然重叠与结构枚举共用判断，循环产生的不同实例仍按路径分别调度。

普通调用和 defer 的访问计入当前 goroutine。每个 go 站点独立分析，子 goroutine 的访问和未知原因不向父方传播。参数、接收者和函数值的求值留在父方。按全局变量和分配点合并对象，字段、数组元素和 map 按整体近似。未解析的指针、动态调用、未建模的外部代码、递归及分析预算耗尽等仍会产生未知标记。

`GLOBAL_SSA` 按顺序记录四类原因。缺少任一摘要记为 `missing`，存在读写、写读或写写交集记为 `direct`，剩余含未知标记的记为 `unknown`。这三类均保留。其余记为 `independent`，包括同址只读、访问不同对象等，仅在 prune 模式剔除。`phase=cumulative` 已包含主搜索，不可重复累加。

该策略面向直接数据竞争，不做 HB 分析。常规锁操作、WaitGroup 的 Add/Done/Wait 和 channel 通信本身不阻止剪枝。原子操作计入读写，Once.Do 分析回调。剪枝可能漏掉依赖第三方调度的缺陷或 channel 相关 panic，不保证调度等价。

新版摘要版本为 2。旧版摘要在运行时校验失败，保留全部入口对。要启用新策略，使用新的未插桩副本重新准备并使用独立结果目录。不要在已插桩副本上重复插桩。启用 SSA 的旧实验请用原工具和脚本续跑。

## 传递超时与恢复

每条直接边要求在同一测试会话内同向至少三次入口超时，反向零次、从未会合。方向由唯一有效的等待侧实例确定，再映射到规范化路径对。缺失、未匹配、中断、进程超时本身及旧式无方向日志不提供证据。任一反向超时或会合撤销该边。直接观测仍按原规则在第五次超时退出。

只计算两个方向上恰有一方存在的两跳路径，中间点必须是相同的完整实例路径。目标自身已会合或有反向证据时不推断。多条路径只使用一次系数，不将推断写回图。常规评分为 `prior × 0.8^timeouts × 0.9^noSignal × min(N, T)`，N 是原邻居系数，T 命中取 0.85，否则取 1。首次探索用原分数，回退到常规槽时才降权。

跨执行的两条边可能来自互斥分支。剪枝可能漏掉实际能会合的目标。主搜索每批重算，撤销证据后可再次选中，不改写已派发批次。补全冻结主搜索证据和剩余枚举位置。剪掉的目标不算已派发或会合。检查点版本为 2，恢复时校验策略和摘要身份，旧结果目录不能直接混用。

- `GLOBAL_TARGET` 的 `transitive` 为 0、1、2 时分别表示无推断、左等右、右等左。`via` 是派发时的中间路径，`original`、`score` 和 `first_try_score` 记录原分、实际分和是否采用首次探索评分。
- `GLOBAL_ENTRY` 统计主搜索首次尝试、已展开仍未尝试、会合、总等待微秒、曾命中推断的唯一目标、常规分发生变化的目标、实际降权后会合的目标和反例。等待时间可能重叠。`GLOBAL_COMPLETION.timeout_pruned` 统计冻结后跳过的未启动目标。
- `GLOBAL_TIMEOUT_PRUNE` 记录主搜索首次跳过的目标与证据。核对缺陷时按[结果整理指南](results-reporting.md)交叉检查类型和唯一签名。候选数减少本身不能证明节省墙钟时间。

## 回归测试

在 WSL 原生目录执行 `go test ./cmd/... ./pkg/... ./internal/...`。静态分析用例在临时目录构造模块，调度用例使用自造创建树、批次和事件，无需真实被测项目。
