# 实验操作指南

本指南补充根目录 [AGENTS.md](../AGENTS.md)，操作前核对当前源码、项目版本和实际目录。以下命令在 WSL 的 `/home/riri/projects/gopie` 执行；时间和并发参数以根指南为准。

## 准备与执行

1. Windows 端检查、提交并 push 本次实验所需改动；WSL 端确认同一分支、没有需要保留的未提交改动后，`git pull --ff-only`。
2. 在 WSL 编译当前 GoPie：`go build -o ./bin ./cmd/...`。
3. 核对被测项目版本、原始副本和待测模块/包范围。原始副本、G/F 副本分别保留；大型项目只为当前颗粒度生成二进制。
4. 在原始副本运行基线，再依次准备、运行 G 和 F。每个阶段核对覆盖、结果及失败情况，完成必要归档和清理后再进入下一阶段。

以 Beego 为例，基线使用显式参数和独立结果目录：

```bash
bash scripts/run_project_allRaceTest.sh \
  --project-path /home/riri/realProjects/BEEGO/beego \
  --output-dir "/home/riri/exp/race_results/beego_c200_add50_$(date +%Y%m%d_%H%M%S)" \
  --count 200 --extend-on-new-defect 50 --timeout-minutes 40
```

自适应基线先以每包完成 200 轮为目标。每发现一个包内首次出现的去重缺陷，目标加 50 轮。基础轮次完成后才执行追加轮次，追加阶段发现的新缺陷也继续加轮。每包所有批次共享 40 分钟墙钟上限，包含批次的 `go test` 构建与运行。复查历史固定轮次方案时，使用 `--count 30 --timeout-minutes 25`。

内存随轮次累积的包可在该次运行加 `--max-batch N` 限制单批轮次，让进程定期退出释放内存；总轮次、追加规则和共享墙钟不变，`adaptive_rounds.jsonl` 会记录实际 `max_batch`。

准备当前 G 副本，已有 `.prepared` 时先核对其源码和二进制状态，不能通过强制重建来续跑：

```bash
bash scripts/prepare_copy.sh \
  --project-dir BEEGO --copy-name beego --mode G
```

检查构建日志，并把预期含测试包清单与实际生成二进制核对后运行：

```bash
bash scripts/run_full.sh \
  --bin-dir /home/riri/projects/gopie/testbins/beegoG \
  --out-dir /home/riri/realProjects/BEEGO/beegoG/gopieRes \
  --granularity goroutine \
  --timeout 500 --fuzz-time 2400 --recover-timeout 200 \
  --resume
```

F 阶段对应使用 `--mode F`、`beegoF` 和 `--granularity function`，其余统一参数保持一致。构建、接线和插桩使用脚本，不手工重做已准备副本。

G 模式新准备的源码默认包含 AfterGo 插桩。使用 `prepare_copy.sh --mode G --no-aftergo` 生成只有原入口控制点的 G 副本。单独插桩时，`inst` 和 `fuzz --task inst` 也接受 `--no-aftergo`。准备日志和 `.prepared` 会记录实际设置。旧标记沿用旧版入口插桩。继续已有实验时复用原副本和二进制，比较开关效果时分别从原始副本准备。

G 模式预执行准备入口种子。实例级入口目标会合后，父、子、兄弟变异得到的祖先–子孙关系会转成 AfterGo 目标。AfterGo 会合后，可沿创建路径下移等待方，也可用父、子、兄弟关系替换入口。候选来自覆盖该目标的同一次执行。运行日志中的 `[AFTERGO_RESULT]` 记录目标路径、创建序号和会合、超时、未匹配或中断的结果。会合表示两个 hook 到齐，缺陷仍由原有 race 和 panic 检测报告。G 模式的站点入口 pair、实例入口 pair、AfterGo pair 共享同一批次配额，按置信度 × 10 − 超时次数 × 2 − 派发次数 × 0.25 统一排序，取分数最高的候选。实例入口按组累计派发次数，超时反馈记到具体实例目标。批次有会合超时且没有命中时，下一批的配额翻倍，最多 64 对。每个目标分别记录结果。已有插桩源码重新编译即可识别批量实例输入，沿用旧二进制时只有原有站点入口与操作调度协议可用。

G 模式的 `[GORT_INSTANCE_EDGE]` 供预执行构建动态创建路径，`[PRESTAGE]` 中的 `entry_groups` 记录能展开实例目标的组数。`[ENTRY_RESULT]` 记录普通入口目标的执行结果，`[ENTRY_REDUCTION]` 统计因直系创建关系跳过的目标。调试日志会列出具体被剪的目标。对照时在同一份已插桩二进制上用 `run_full.sh --no-entry-reduction` 关闭直系剪枝，保留实例级控制。使用独立结果目录，续跑沿用同一设置。

推断规则消融可通过 `run_full.sh --disable-inference g-child,g-sibling-all` 关闭指定规则。G 模式支持 `g-parent`、`g-child`、`g-sibling`、`g-sibling-all`，F 模式支持 `f-caller`、`f-callee`。默认全部启用。使用同一版本源码构建 fuzzer 和被测二进制。已有插桩副本可重新编译。每组配置使用独立结果目录，续跑时传入相同的规则组合。

正式实验须显式传入研究参数。`run_full.sh` 默认单次超时为 60 秒且 fuzz 会话不限时。基线脚本默认固定执行 1 轮且包超时为 5 分钟。传入 `--extend-on-new-defect` 启用自适应模式时，基础轮次默认为 200，包超时默认为 40 分钟。

## 源码副本、模块和构建

- 原始、G、F 三份目录都位于 `/home/riri/realProjects/<项目目录>/`。原始副本只用于基线，插桩只对独立的新副本执行。
- 每个会编译插桩代码的模块，先在 `go.mod` 加入 `replace toolkit => /home/riri/projects/gopie`，插桩后再加入 `require toolkit v0.0.0` 并执行 `go mod tidy`。
- 当前按模块分别接线的模型下，副本中的 `go.work` 应移走留档，避免 workspace 引用被剪除的模块。嵌套模块的保留或排除以预定测试范围和实际测试包清单为准。
- `prepare_copy.sh` 会归档旧副本、从原始副本复制、按 `PRUNE_DIRS` 移走指定嵌套模块、移走 `go.work`、接线、插桩并构建。它并不保证所有预期包都成功：部分阶段失败仍可能继续，且至少一个二进制就可能生成 `.prepared`；必须查日志和清单。
- moby 等根目录只有 `vendor.mod`/`vendor.sum` 的版本，应按实际构建方式准备**真实文件副本** `go.mod`/`go.sum`，不要用软链替代。基线脚本按 `find -type f -name go.mod` 发现模块，软链可能让根模块被遗漏。已有 `go.mod` 时不得覆盖；先核对当前版本。
- grpc、kubernetes 等项目的基线可能展开多个模块，而具体 fuzz 方案只覆盖根模块。报告中分别记录实际模块和包范围，不沿用旧版本的固定包数。

## 队列与续跑边界

- `scripts/serial_queue.sh` 管理仓库现有的八项目队列及 G/F 顺序，包含 websocket、gin、gorums、fiber、beego、etcd、prometheus、grpc。它不覆盖 fabio、moby、kubernetes 等其他项目的全部实验安排；这些项目需核对实际使用的专用脚本。
- 该队列配置的项目集、顺序和剪除目录统一在 `serial_queue.sh` 修改，不在多个脚本复制。`prepare_copy.sh` 的 `--force` 用于重建，不能用于恢复已插桩的实验。
- 路径保护要求四个根路径同时为真实默认值；自测使用 `/tmp` 下的 `GOPIE_SANDBOX`，让四个根一起派生，禁止混用真实和沙箱路径。`systemd-run --user` 启动时用 `--setenv` 显式传入这些路径。
- `.prepared` 用于避免重复准备；二进制级 `.done` 包含退出码；`PROJECT_COMPLETE` 表示本次遍历收尾。它们都不单独证明执行成功或覆盖了全部预期包。`run_full.sh --resume` 也会跳过已有非零 rc 的 `.done`；需要补跑失败项时先保留原证据并制定明确的补跑范围。
- 当前 `serial_chain.sh` 在存在 `PROJECT_COMPLETE` 时可标记步骤完成并继续，即使本轮有失败二进制；不能理解为“任何非零返回码都会 HALTED”。队列也没有阶段验收、二进制清理和宿主盘容量闸门。在这些步骤自动化前，应按阶段手动执行准备、运行、验收和清理，不无监督启动整条队列。
- **当前 `serial_tick.sh --report-only` 仍会执行临时文件清理**，只禁止重新拉起驱动。需要只读查看时直接读取日志、标记和进程状态，不调用这个入口。正式 tick 还可能重新启动队列，停止实验时须避免监督任务把它拉回。
- `do_run_full.sh` 是旧的 G/F 双组并行入口：会叠加到 32 个被测进程，且没有传 `--resume`，会清除已有完成标记及聚合结果、覆盖日志。不将它用于当前统一资源预算的正式实验或续跑。

## 时间、清理和维护

- 单次执行上限和单测试函数会话上限是两层不同限制；基线的包超时由整个包的重复轮次共享。项目和单二进制没有另外的总时长闸门，不为个别项目增加兜底上限。
- 当前会话 deadline 已传递到子进程执行及多个解析、corpus 计算阶段；出现工具侧卡住应保存版本、日志和进程证据，按当前实现排查，不照搬旧版本的强制放行处置。
- `--recover-timeout` 仍为统一调用保留，但目前只注入 `RECOVER_TIMEOUT`，运行时没有读取点。操作等待及 barrier 的实际超时在 `pkg/operation`、`pkg/goroutine`、`pkg/function` 中定义，不能把该参数当作已生效的恢复控制。
- 停止相关进程后，按明确来源清理临时文件。`clean_tmp.sh` 默认试算，`--run` 才删除；它只看 `/tmp` 顶层目录名和目录 mtime，没有进程占用检查，也不检查整棵目录的最新写入。30 分钟阈值不能证明目录是孤儿，尤其不能据此清理仍在运行的构建。
- 已完成二进制和 `retired/` 中可再生的旧构建另行回收；保留源码、结果及必要复现产物。未完成二进制归档后记录原路径、包清单、校验和及恢复步骤，恢复后再续跑，不重新插桩。
- 每轮清理后优先让下一实验复用内部空闲空间。宿主盘确需回收时，再按根指南停机压缩 VHDX；不按包或小时高频压缩，不每轮固定压缩。
