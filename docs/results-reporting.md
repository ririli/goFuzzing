# 实验结果整理指南

本指南补充 [AGENTS.md](../AGENTS.md)。整理数据以本次实验的版本、范围、参数、日志和状态为准，历史包数、耗时及检出数不作为当前实验事实。

## 证据、计数和耗时

| 产物 | 用途 |
|---|---|
| 副本中的 `gopieRes/` | fuzz 聚合结果、逐二进制日志和 `.done` |
| 基线的 `package_logs/*.json` | `go test -json` 一手证据，复核和重算时使用 |
| 基线的 `REPORT.md` | 去重竞争、真实 panic、欠采样和非干净包，自适应模式还列出各阶段检出数 |
| 基线的 `adaptive_rounds.jsonl` | 自适应模式的逐包目标、已完成轮次、各阶段新缺陷数、单批轮次上限、用时、停止原因和日志文件名 |
| 基线的 `all_race_warnings.txt` / `all_panics.txt` | 命中块；有 Python 解码器时为纯文本，否则可能退回 JSON |
| `summary.txt` / `summary.csv` | 原始统计及逐包结果，不等于去重后缺陷数 |

- fuzz 的竞争和 panic 按缺陷类型及唯一 `signature` 计数，交叉核对聚合文件与逐二进制日志中的 `[ORACLE REPORT]`、`WARNING: DATA RACE`、`panic:`，检查聚合是否漏写。
- 长跑期间 `package_logs/*.json` 超过 60 分钟会被无损压缩为 `.json.gz`；`race_digest.py` 与 `decode_test_json.py` 同时支持两种后缀，重算报告不受影响。
- 基线用解码后的证据核对，真实 panic 剔除 `panic: test timed out`。固定轮次的实际完成情况需查原始日志。自适应模式下，`completed < target` 的包标为欠采样，并按 `stop_reason` 区分超时、构建失败、提前退出和没有可运行的测试。
- 自适应模式的数据竞争按无序的访问点对去重，访问栈优先取项目帧，其次取可识别的外部帧。真实 panic 或 fatal error 按消息和崩溃栈位置去重。阶段检出数在每个包内去重后累加，项目级去重数按所有包合并计算。
- 轮次按顶层 `Test` 的重复计算。仅有 fuzz 种子测试的包按顶层 `Fuzz` 重复计算；混合包遵循 `go test -count` 的执行顺序，示例每个批次执行一次。仅有可执行示例的包按每批一轮。中断批次优先用下一轮的开始确认上一轮已经结束，最后一个无法确认结束的轮次不计入。
- 基线脚本在 race、panic、发现模块失败或包失败时都可能返回 1，不能仅凭退出码判断运行健康。fuzz 的 `.done` 也会记录非零退出码；分别报告处理完成度、失败原因和实际覆盖。
- `PROJECT_COMPLETE.elapsed` 只含本次 `run_full.sh` 调用的耗时。续跑实验应结合各次运行记录累计，并说明是否包含暂停、准备和编译时间；现有 `ok`、`failed`、`resumed_skipped` 也不能直接当作全历史成功/失败累计值。
- 当前脚本中的 `Seconds`、`Wall time`、`go test (sum)` 均来自墙钟计时，不是 CPU 使用时间。需要“每 1000 CPU 秒去重检出数”时，先采集统一范围的进程及子进程 CPU 数据，再计算；不能用墙钟秒替代。
- 比较前统一模块/测试包范围、去重定义、参数和缓存条件。fuzz 的 2400 秒按测试函数分配，基线的 40 分钟由同一个包的所有基础和追加轮次共享。成本比较应另行统一资源预算。
- 达到该批次统一上限而被截断的包标为欠采样，不额外放大 timeout 重跑；零检出不能作为无竞争证据。历史包超时、并发、`MaxQuit` 等参数不同的数据，应分栏注明或重跑。
- 估算耗时要考虑长尾、缓存及撞闸包。中位数可能严重低估总时长；若均值已含撞闸包，就不能再次把这些包的超时耗时叠加。

### Fuzz 单次执行超时

- 逐二进制日志的 `{TIMEOUT_EXEC}` 记录由单次 `--timeout` 终止的执行。同一日志内用 `session` 和 `attempt` 定位执行，`test` 是测试名。会话截止或提前结束造成的终止计入 `session_canceled`。
- 每个会话收尾后写一行 `[FUZZER_EXEC_SUMMARY]`。成功启动的执行数 `started` 等于 `completed + skipped + execution_timeouts + session_canceled + other_exits`，启动失败另计为 `start_errors`。`completed` 包含正常结束的失败测试，跳过单列。执行汇总也包含会话收尾时未交给监控器处理的结果。
- 单次执行超时率用 `sum(execution_timeouts) / sum(started)`，分母为零时记为无可统计执行。从未跑完的会话用 `started > 0 && completed == 0` 筛选，再看超时、跳过和提前退出的构成。整组尝试按一次子进程执行计数。
- 用逐次超时记录和会话汇总交叉核对。仅有 `etimes` 的历史日志无法计算精确超时率，批次中断后缺少会话汇总的部分标为欠采样。

### 调度 pair 覆盖率

- 每个 G 搜索会话在逐二进制日志输出 `[PAIR_COVERAGE_BEGIN]` 和 `[PAIR_COVERAGE]`。G 按父、子、兄弟和同父孩子两两配对统计，历史 F 按 caller、callee 统计。来源按预执行区间重叠、搜索期间的区间重叠、定向会合和纯结构细分。
- `generated` 是预执行和 fuzzing 生成的候选对的并集大小，`dispatched` 是其中至少一次随成功启动的子进程派发过的对数，`hit` 是已派发且至少一次收到匹配会合信号的对数。预执行直接观测到的 pair 只记区间重叠，即使后来派发或会合，仍排除在这三项之外。一直没有匹配反馈的已派发候选计入 `unknown_feedback`，无生成来源的派发另计。
- G 的静态入口与实例入口按无序站点对合并计数。AfterGo 对按有序的 AfterGo 站点和入口站点去重，两端的钩子类型参与区分。F 按无序函数 ID 对去重。操作对单独调度和统计。多条规则可分别计入同一个候选，`all/all` 对各规则合并去重。
- 用下列命令按项目、轮次和颗粒度汇总。项目率由 G、T、H 各自求和后计算，`null` 表示分母为零。脚本保留各会话及其日志位置，将缺少采集记录或收尾的会话列入 `incomplete_sessions`。旧版 G 测试二进制的运行时规则来源可能显示为 `unknown`，新来源字段在已有插桩副本重新编译后可用。
- G 批量调度日志用 `pair_identity: "hook_site"` 标记钩子站点口径，历史 F 使用 `site`。旧日志保留既有口径，需单独汇总。脚本拒绝在同一颗粒度下混合两种口径。

```bash
python3 scripts/pair_coverage.py --project PROJECT --round ROUND /path/to/gopieRes > pair_coverage.json
```

历史基线结果可从原始日志重新生成报告：

```bash
python3 scripts/race_digest.py <结果目录> <用于识别项目栈帧的路径片段>
```

保留原始 JSON，检查报告和聚合统计的一致性，不因生成报告而重跑实验。基线默认输出在执行脚本时的工作目录下，正式实验优先显式指定独立 `--output-dir`。

## 研究结果文档

结果表位于 `C:\Users\riri\Desktop\硕士课题（fuzzing）\真实项目实验结果\realProject.docx`。

- 写入前确认 Word/WPS 没有占用文件。`~$` 锁文件可能残留，使用 PowerShell `[System.IO.File]::Open(路径,'Open','ReadWrite','None')` 尝试独占打开来核实，成功后立即关闭句柄。
- 保留备份，编辑前后导出文本比较，确认只有预期行变化。保持表格原样式；现有交替底色为 `FFFFFF`/`EFF3F7`，克隆行时检查是否需反转。
- 同一表格行可能有多个相同的 `—` 单元格，应先定位行再按单元格序号修改，避免全文替换。
- 工具依赖按当前环境检查，不沿用“某环境一定缺库”的旧假设，也不为编辑文件自行安装系统依赖。可使用已有文档工具；必要时使用 Python 标准库 `zipfile` 处理包内容。
- 若直接修改 `word/document.xml`，保留 XML 声明后的原始换行，以及当前包内其他条目的顺序、压缩方式和内容；不要把历史固定条目数当作当前文件结构。临时折行编辑后应恢复原格式，再验证文件和文本差异。

## 开发者汇报事实清单

目录为 `C:\Users\riri\Desktop\硕士课题（fuzzing）\开发者汇报\`，包含各项目 Markdown、`README.md` 索引和 `_gen.py` 生成器。

- 这些文件只记录检出事实及证据位置：副本路径、结果文件行区间、测试名、count、signature。成因分析和归因由人工完成，不在生成事实清单时推断。
- 实验结果变化后重跑生成器，核对新增或变化条目；项目集和特殊补跑参数以当前生成器及实际运行脚本为准，不沿用旧的“待补跑”任务状态。

在 PowerShell 中调用：

```powershell
wsl.exe -e python3 '/mnt/c/Users/riri/Desktop/硕士课题（fuzzing）/开发者汇报/_gen.py'
```

若从 Git Bash 调用，在命令前设置 `MSYS_NO_PATHCONV=1`，避免 `/mnt/c` 被改写为 Windows 路径。
