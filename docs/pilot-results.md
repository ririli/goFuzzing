# A/B/C/D 先导结果（2026-11-10）

批次：`t07_pilot_20261110`  
工具：GoPie `5eb2102`（T07 期间；T06 为 `a9ea158`）  
案例：gorums `TestChannelEnsureStream`（G/F）、gin `TestRunWithPort`（G/F）  
参数：B/C/D `--timeout 300 --fuzz-time 120 --recover-timeout 200`，`MaxExecution=250`、`MaxQuit=32`、`MaxPreExecRound=30`；每案例每组 10 个独立会话。A 为 10 个新进程的 `-count 1`，另加一次 `-count 10` 同进程参考。C 固定 `seed=1`。  
Go：gin 二进制 go1.25.1；gorums 二进制 go1.25.4（项目 toolchain）。同一案例内 A/B/C/D 使用同一构建版本。

## 总表

| 组 | 命中 / 会话 | 命中率 | WARNING 块总数 | 首检中位数 | 墙钟中位数 | 执行数中位数 | 停止原因 |
|---|---:|---:|---:|---:|---:|---:|---|
| A 原生（新进程 -count 1） | 8/40 | 20% | 12 | 未计时 | 1.0s | 1 | natural |
| A 原生（-count 10 参考） | 4/4 次运行 | — | 14 | 未计时 | 小于 1s | 10 | natural |
| B 仅插桩 | 30/40 | 75% | 109 | 1.72s | 12.0s | 39 | max-quit |
| C 随机 | 40/40 | 100% | 171 | 1.73s | 11.0s | 50 | max-quit |
| D 引导 | 40/40 | 100% | 192 | 3.05s | 12.0s | 54 | max-quit |

## 分案例

| 案例 | 组 | 命中 / 会话 | WARNING 块 | 首检中位数 | 墙钟中位数 | 执行数中位数 |
|---|---|---:|---:|---:|---:|---:|
| gorumsG | A | 5/10 | 7 | — | 1.0s | 1 |
| gorumsG | B | 10/10 | 62 | 1.73s | 17s | 42 |
| gorumsG | C | 10/10 | 48 | 1.72s | 15s | 41 |
| gorumsG | D | 10/10 | 69 | 1.73s | 17s | 43 |
| gorumsF | A | 3/10 | 5 | — | 1.0s | 1 |
| gorumsF | B | 10/10 | 20 | 5.76s | 20.5s | 46 |
| gorumsF | C | 10/10 | 20 | 1.75s | 19.5s | 55 |
| gorumsF | D | 10/10 | 20 | 4.00s | 21s | 56 |
| ginG | A | 0/10 | 0 | — | 1.0s | 1 |
| ginG | B | 10/10 | 27 | 1.66s | 7s | 37 |
| ginG | C | 10/10 | 29 | 1.66s | 7s | 37 |
| ginG | D | 10/10 | 27 | 1.66s | 7s | 37 |
| ginF | A | 0/10 | 0 | — | 1.0s | 1 |
| ginF | B | 0/10 | 0 | — | 7.5s | 39 |
| ginF | C | 10/10 | 74 | 2.80s | 8s | 89 |
| ginF | D | 10/10 | 76 | 3.08s | 8s | 98 |

`A_count10` 四个案例各 1 次运行均至少命中一次（ginG/ginF 各 5 个 WARNING 块，gorumsG/F 各 2 个）。gin 的 10 个新进程 A 会话为 0/10，而同一进程 `-count 10` 命中，说明该竞争依赖同进程重复后的状态；这与 T03 的 defaultipam 结论方向一致。

## 观察

1. 插桩/包装相对原生新进程有明显影响：A 8/40，B 30/40；但 ginG 与 gorums 的多数命中也在 B 出现，无法把差异单独归因于插桩锁或包装。
2. 主动调度在 ginF 上不可替代：B 0/10，C/D 10/10；debug 抽样中 C/D 分别注入 89/85 次 pair 输入。gorumsF 的 C/D 也分别注入 23/21 次。
3. D 对 C 没有可测增益：两者命中率均 100%，D 的首检中位数更慢（3.05s 对 1.73s），执行数更多（54 对 50）；分案例中 C 在 gorumsF、ginF 更快或相同。由于命中率触顶，当前样本无法估计小于约 9 个百分点的差异。
4. 所有 B/C/D 会话在 `--fuzz-time 120` 前以 `MaxQuit` 结束（中位执行数 39–54），没有触发 max-fuzz-time 或 max-execution；这是“搜索预算下提前停止”，不是跑满预算。
5. 未采集进程树 CPU；120 个 fuzz 会话的 rc 均为 0，A 的 rc=1 均为检测到 race 的预期返回。无工具失败或环境 panic。
6. 未运行留出案例（fabio/etcd）；正式确认性实验前需补更难的、非触顶的案例。

## 留出案例 fabio TestExit

fabio 的 `TestExit`（`exit/listen_test.go`）在基线、G、F 中均有报告。按同一协议跑 10 会话/组：

| 案例 | 组 | 命中 / 会话 | WARNING 块 | 首检中位数 | 墙钟中位数 | 执行数中位数 |
|---|---|---:|---:|---:|---:|---:|
| fabioG | A | 10/10 | 40 | — | 小于 1s | 1 |
| fabioG | B | 10/10 | 40 | 1.03s | 5s | 38 |
| fabioG | C | 10/10 | 40 | 1.52s | 5s | 37 |
| fabioG | D | 10/10 | 40 | 1.52s | 5s | 37 |
| fabioF | A | 10/10 | 40 | — | 小于 1s | 1 |
| fabioF | B | 10/10 | 21 | 1.02s | 9.5s | 42 |
| fabioF | C | 10/10 | 36 | 1.52s | 13s | 53 |
| fabioF | D | 10/10 | 36 | 1.52s | 13.5s | 52 |

留出结论：fabio 在 A 已 10/10，B/C/D 也 10/10，命中率触顶；C/D 没有差异，D 也不比 C 更早。该案例只能说明包装/插桩没有丢失该竞争，不能用于估计反馈增益。etcd 留出未跑：原始副本在 `-race` 下 20/20 在约 5 秒内以 `context deadline exceeded` 结束，见 T04。

## 确认性补充（2026-11-10 预登记后执行）

先导 C/D 均 40/40 触顶，按 T09 的非触顶要求，先登记后执行缩短预算的补充：F 模式，gorumsF 与 ginF，C（seed=1）/D，每组每案例 10 个独立会话；5 秒预算仍触顶时 ginF 再降到 3 秒。

| 案例 | 预算 | 组 | 命中 / 会话 | WARNING 块 | 首检中位数 | 墙钟中位数 |
|---|---|---:|---:|---:|---:|---:|
| gorumsF | 5s | C | 7/10 | 14 | 3.30s | 6s |
| gorumsF | 5s | D | 8/10 | 15 | 2.58s | 6s |
| ginF | 5s | C | 10/10 | 59 | 2.79s | 6s |
| ginF | 5s | D | 10/10 | 68 | 3.09s | 6s |
| ginF | 3s | C | 10/10 | 63 | 2.81s | 4s |
| ginF | 3s | D | 10/10 | 70 | 3.08s | 4s |

解释：

- gorumsF 5s 是唯一非触顶的 D-C 对照：D 比 C 多 1 次命中（8/10 对 7/10），首检中位数早 0.72s；但 n=10，差异不显著，且 WARNING 块只多 1 个。
- ginF 即使降到 3 秒，C/D 仍 10/10，无法用该案例区分；D 的首检中位数始终略晚于 C。
- 点估计在 gorumsF 上达到“+10 个百分点 / 首检减少 20%”的暂定门槛，但区间很宽且只有 10 次重复，按 T09 只能记为“证据不足”，不能据此扩大正式实验。
- 结论仍是：保留架构、不做局部改动、暂不扩大；若要继续，应提高 gorumsF 类非触顶案例的重复量，或改进反馈定义后另登记协议。

证据：`summary_confirm.csv`、`summary_confirm_3s.csv`、`confirm_gorumsF/`、`confirm3s_ginF/`。



## 证据

- `/home/riri/exp/t07_pilot_20261110/summary.csv`：逐会话记录。
- `/home/riri/exp/t07_pilot_20261110/<案例>/<组>_<n>.log` 与对应结果目录：原始输出。
- `/home/riri/exp/t07_pilot_20261110/debug_gorumsF_{C,D}.log`、`debug_ginF_{C,D}.log`：输入注入抽样。
- `/home/riri/exp/t07_pilot_20261110/bins/`：四个测试二进制。
- 分析脚本：`/home/riri/exp/t07_pilot_20261110/summarize.py`。
