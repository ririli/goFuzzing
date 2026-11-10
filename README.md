# GoPie

GoPie 是 Go 并发缺陷实验的研究原型，通过 AST 插桩 + 调度搜索来发现数据竞争、panic 等并发 bug。不修改 Go runtime，不变异普通函数参数。

## Usage
下述是项目的用法，跑实验时请使用scripts中的脚本
1. `GoPie` 基于 `Go 1.25.1` 实现，请先安装对应版本的 Go：

    https://go.dev/doc/install

2. 编译 `cmd` 下的二进制，编译完成后会生成两个可执行文件 `inst` 和 `fuzz`：

    ~~~shell
    go build -o ./bin ./cmd/...
    ~~~

   Linux 下的产物不带 `.exe` 后缀，并且应在 Linux 文件系统（如 `~/projects/gopie`）中进行实验，避免 `/mnt/c`、`/mnt/d` 挂载目录带来权限和 I/O 差异。

3. 插桩待测项目并编译（插桩会原地覆盖源码，请先备份）：

    ~~~shell
    ./bin/fuzz --task inst --path your_project_to_be_tested
    ~~~

4. 编译测试二进制，产物将放在 `./testbins`：

    ~~~shell
    ./bin/fuzz --task bins --path your_project_to_be_tested --granularity 
    ~~~

5. 开始测试（可将输出重定向保存到文件）：

    ~~~shell
    ./bin/fuzz --task full --path path_of_test_binaries > xx.txt
    ~~~

## 测试组

如果多个顶层测试需要通过 `t.Parallel()` 共享进程状态，用新版插桩器在实验副本上插桩并重新构建测试二进制，再指定组成员：

```bash
./bin/fuzz --task full --path "$test_bin" \
  --test-group '^TestParallelPredefinedRequest[1-5]$' \
  --granularity goroutine --timeout 300 --fuzztime 1800 --recovertimeout 200
```

正则匹配原始测试名。匹配到的测试作为一个 fuzz 会话，每轮在同一新进程中以子测试运行。其他测试按原流程单独运行。组内并行仍受 Go 的 `test.parallel` 限制。

用 `--test-repeat 2` 在每个组进程内执行两轮，保留轮次之间的包级状态。默认次数为 `1`，沿用调度搜索。次数大于 `1` 时执行自然重放，收集原生 race/panic 和轮次结果。单次超时覆盖整段序列，组外的测试仍各执行一次。

批量运行时，给 `scripts/run_full.sh` 同时传入 `--test-group-bin <相对 bin-dir 的二进制路径>` 和 `--test-group <正则>`，可选 `--test-repeat N`。分组批次使用独立结果目录，续跑沿用原分组参数、重复次数及 `--resume`。

## 颗粒度模式

`GoPie` 支持 goroutine 与 function 两种调度颗粒度：

- goroutine 模式：以 goroutine 并发对为调度单元，OP 对从已覆盖 goroutine 对的 gid 链路生成
- function 模式：以函数并发对为调度单元，OP 对从已覆盖函数对的 funcID 链路（[FB] 日志 fids 字段）生成

OP（操作对）仅在预执行种子收集结束后一次性生成，fuzzing 阶段再按覆盖信号增量补充。

### 切换方式

插桩与测试两个阶段都需要指定同一颗粒度（通过 `--granularity` 参数）：

~~~shell
# goroutine 模式（默认）
./bin/fuzz --task inst --path your_project_to_be_tested --granularity goroutine
./bin/fuzz --task full --path path_of_test_binaries --granularity goroutine

# function 模式
./bin/fuzz --task inst --path your_project_to_be_tested --granularity function
./bin/fuzz --task full --path path_of_test_binaries --granularity function
~~~

也可以改用 `FUZZ_MODE` 环境变量设置（CLI 参数优先于环境变量）：

~~~shell
FUZZ_MODE=function ./bin/fuzz --task inst --path your_project_to_be_tested
FUZZ_MODE=function ./bin/fuzz --task full --path path_of_test_binaries
~~~

## Linux 批量实验

先在 Linux 下编译 GoPie，再通过 `run_full.sh` 递归运行已编译的测试二进制：

~~~shell
go build -o ./bin ./cmd/...
bash scripts/run_full.sh \
  --bin-dir testbins/nonblocking \
  --out-dir zgortResult/nonblocking \
  --granularity goroutine \
  --timeout 60 \
  --fuzz-time 0 \
  --recover-timeout 200
~~~

`--bin-dir` 中只有带 Unix 执行权限的普通文件会被当作测试二进制。每个二进制的完整输出会写入指定的结果目录，同时聚合 `allpanic.txt` 和 `alldatarace.txt`。

参数大小写不敏感，支持 `function`/`func` 别名；非法值或未指定时回退为 `goroutine`。
