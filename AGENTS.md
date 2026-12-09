# GoPie 项目指南

GoPie 是用于并发缺陷研究的 Go 原型，通过 AST 插桩和调度搜索发现数据竞争、panic 等问题。不修改 Go runtime，不变异普通函数参数。

## 交互与修改

- 用中文回复，以实际代码行为为准；修改保持范围小，复用现有结构。
- 远程仓库只用 GitHub（`origin` 为 `git@github.com:ririli/goFuzzing.git`），主线 `main`，开发分支 `deve` 跟踪 `origin/deve`；gitee 镜像与 `master` 分支已于 2026-12-07 弃用，避免双远端不同步。Windows 与 WSL 均已配置 GitHub SSH 访问（`~/.ssh/id_rsa`），两端 `origin` 均指向 GitHub。
- 插桩会原地覆盖源码且不幂等。只对备份后的实验副本执行，禁止插桩 `testdata/gobench/nonblocking_origin` 或未备份源码。
- 不把已有 `bin/`、`testbins/` 当作当前源码的可靠构建产物；`raceResult/`、`zgortResult/` 等旧目录也不能直接作为本次实验依据。
- Windows 端需要 Go 而当前工具链不可用或版本不合适时，检查 `D:\Program Files\GO`。

## 实验执行规则

- **运行实验前先读 [实验操作指南](docs/experiments.md)**；整理数据或报告时读 [结果整理指南](docs/results-reporting.md)。
- 实验统一在 WSL 原生文件系统运行，禁止在 Windows 或 `/mnt/c`、`/mnt/d` 下执行。GoPie 位于 `/home/riri/projects/gopie`，被测项目位于 `/home/riri/realProjects`。
- 开始实验前，在 Windows 工作区检查改动，仅提交并 push 本次实验需要的改动。随后检查 WSL 对应分支和工作区，确认没有需要保留的未提交改动，再 `git pull --ff-only`；遇到分支不符、改动或冲突，先处理，不强制覆盖。
- 每个项目保留独立的原始、`G`、`F` 三份源码：原始副本仅用于原生 race 基线，`G` 用于 goroutine 模式，`F` 用于 function 模式。禁止跨副本复用已插桩源码。每个会编译插桩代码的模块都要接线到本地 `toolkit`。
- 使用 `scripts/` 中对应脚本，默认一次只准备和运行一个项目的一种颗粒度，先 `G` 后 `F`；当前阶段核对结果并回收可再生产物后，再准备下一阶段。
- 实验参数统一如下，调用脚本时显式传入，**不要依赖脚本默认值**。不得为单个项目私自调整参数、添加项目级或单二进制墙钟上限，也不得通过减少测试范围掩盖工具缺陷。

| 项目 | 统一取值 |
|---|---|
| fuzz | `--timeout 500 --fuzz-time 2400 --recover-timeout 200` |
| fuzz 并发 | 4 个测试函数 × 每测试 4 子进程，共 16 个被测进程 |
| 搜索限制 | `MaxExecution=250`、`MaxQuit=64`、`MaxPreExecRound=30`、`SingleCrash=false` |
| 原生 race 基线 | `--count 200 --extend-on-new-defect 50 --timeout-minutes 40` |

- 2026-12-09 起：单次执行超时 300→500、`MaxQuit` 32→64（减少 300s 单次截断与预执行后快速无进展早停）；`MaxExecution`、`MaxPreExecRound`、`SingleCrash`、`--recover-timeout` 不变。

- 不在同一实验资源预算内并行启动 G/F 或多个项目，以免超卖并发、影响调度与实验可比性。
- 中断后沿用原路径和 `--resume`。保留 `.done`、`.prepared`、结果及源码，不重新插桩；完成标记不等于执行成功或覆盖完整，必须核对日志、返回码和预期包清单。
- 现有串行队列不会自动执行阶段验收和二进制清理；这些步骤目前需另行完成。现有 `serial_tick.sh --report-only` 仍可能清理 `/tmp`，不能当作只读状态查询使用。

## 磁盘与产物管理

- **每轮清理、内部空间复用、VHDX 按需压缩。** 构建和长跑前同时检查 WSL 内部空间及承载 VHDX 的 Windows 盘实际余量，预留二进制、缓存、临时文件和结果增长空间。
- 阶段结束后核对结果，再回收已完成实验的测试二进制、废弃构建和无进程使用的测试残留。保留工具代码及可执行文件、项目源码、构建信息、原始日志、聚合结果及续跑状态；复现和调查所需二进制单独归档。
- **完成即回收，不等提醒。** 一个 run 阶段核对通过（`state/<STEP>.done` 为 `rc=0`、`PROJECT_COMPLETE` 落盘、逐二进制 `.done` 数等于预期）后，立刻回收该阶段的 `testbins/<STEP>`。长跑期间 fuzz 反复 SIGKILL 被测进程会在 `/tmp` 漏下 `Test*` 残留（kubernetesF 实测 12 小时堆到 83G，直接把 VHDX 压到 C 盘），必须用 `scripts/clean_tmp.sh --min-age-min 60 --run` 周期回收，不能等阶段结束再处理。已核实可再生的二进制直接删除；挪进同盘 `retired/` 不产生任何空间回收。
- `prepare_copy.sh` 中旧源码和二进制的可回滚 `mv` 机制保持原样，不引入 `rm -rf`。移到同一 WSL 磁盘的 `retired/` 仍占空间，已核实可再生的历史二进制需另行回收，历史源码和结果继续保留。
- 未完成实验的二进制若归档到 D 盘，先验证完整性并记录恢复方法，续跑前恢复到原 WSL 原生路径。清理临时目录前确认进程已结束，不能仅凭目录修改时间判断是否为孤儿；Go 构建缓存按需清理，记录冷/热缓存状态。
- 后面仍有实验且宿主盘余量充足时，直接复用 WSL 已腾出的内部空间，不必立即压缩。仅在需要归还大量宿主盘空间或暂不再跑大型实验时压缩 VHDX。
- 压缩前备份关键结果，停止实验和队列，完成 `sync`、空闲块标记（如 `fstrim`），再关闭 WSL 并使用官方离线压缩方式。完成后核对宿主盘空间、WSL 启动、关键结果和续跑状态。

## 数据与比较口径

- 保留原始证据；fuzz 按缺陷类型及唯一 `signature` 计数，并交叉核对聚合文件和逐二进制日志。race 原始 WARNING 次数不能直接与 fuzz 去重数比较；真实 panic 统计须剔除 `panic: test timed out`。
- 记录实际项目版本、工具版本、测试包范围、参数、缓存状态、失败和欠采样情况。基线与 fuzz 的模块范围、时间预算或去重定义不一致时，不能直接比较总检出数或成本。
- 被统一 40 分钟上限截断的基线包标为欠采样，不为个别包放大 timeout 重跑，其零检出不能作为无缺陷证据。
- `PROJECT_COMPLETE.elapsed` 仅为本次脚本调用耗时，中断续跑须另行累计。现有脚本记录的墙钟秒不能当作 CPU 秒；使用 CPU 效率指标前须补齐统一的采集与计算方法。
