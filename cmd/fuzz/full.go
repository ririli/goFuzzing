package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
	"toolkit/cmd"
	"toolkit/internal/inference"
	"toolkit/pkg/analysis"
	"toolkit/pkg/bug"
	"toolkit/pkg/fuzzer"
)

func Full(path string, llevel string, feature string, seed int64, maxworker int, timeout, rtimeout, fuzztime int, outDir string, testGroup *string, testFilter string, repeat int, disabled inference.Disabled, noEntryReduction bool) error {
	if timeout == 0 {
		timeout = fuzzer.DefaultConfig().TimeOut
	}
	if rtimeout == 0 {
		rtimeout = 200
	}
	if outDir == "" {
		outDir = "gopieRes"
	}
	var groupTasks []string
	var groupEntry, groupMembers string
	if testGroup != nil {
		if timeout < 0 {
			return fmt.Errorf("--test-group requires a positive execution timeout")
		}
		var err error
		path, err = filepath.Abs(path)
		if err != nil {
			return err
		}
		groupTasks, groupEntry, groupMembers, err = planTestGroup(path, *testGroup, timeout, repeat)
		if err != nil {
			return err
		}
		fmt.Printf("[TEST_GROUP] bin=%q entry=%s members=%s repeat=%d\n", path, groupEntry, groupMembers, repeat)
	}
	// fuzztime 不做 0→默认 归一化：0 表示"不限时"（与上方 timeout/rtimeout 的 0→默认 兜底语义相反，勿混淆）
	limits := fmt.Sprintf("global_stop=exhaustion_or_deadline timeout=adaptive_%d_%d", min(30, timeout), timeout)
	preExecRounds := 30
	if opts.SSAMeasureOnce {
		limits = "ssa_measure_once=true directed_runs=0"
		preExecRounds = 1
	} else if feature == "mu" || feature == "nosched" {
		limits = "max_execution=250 max_quit=64"
	}
	fmt.Printf("[CONFIG] feature=%q test_filter=%q no_schedule=%t random_select=%t seed=%d %s max_pre_exec_round=%d\n",
		feature, testFilter, feature == "nosched", feature == "random", seed, limits, preExecRounds)
	startTime := time.Now()
	// 跨测试共享的 bug 集合：fuzzing 过程中收集 panic/data race 事件，
	// 结束后聚合追加到 outDir 下的 allpanic.txt / alldatarace.txt
	sharedBugs := bug.NewSet()
	defer func() {
		if err := dumpBugReports(sharedBugs, outDir); err != nil {
			fmt.Printf("[Fuzzer] dump bug reports failed: %v\n", err)
		} else {
			fmt.Printf("[Fuzzer] bug reports appended to %s (allpanic.txt / alldatarace.txt)\n", outDir)
		}
	}()
	resCh := make(chan string, 100000)
	logCh := make(chan string, 100000)
	// 并发控制：max 是同时 fuzz 的测试函数数，每个测试再起 MaxWorker 个子进程，
	// 两者乘积即被测进程总数，需与逻辑核数对齐（超卖会让 barrier 误判 infeasible）。
	max := 4
	if maxworker != 0 {
		max = maxworker
	}
	limit := make(chan struct{}, max*2)
	for i := 0; i < max; i++ {
		limit <- struct{}{}
	}

	// 二进制文件对应的测试函数
	bin2tests := make(map[string][]string)

	// 将测试与 visitor 绑定到各二进制文件
	total := 0
	if testGroup != nil {
		bin2tests[path], total = groupTasks, len(groupTasks)
	} else {
		var selector *regexp.Regexp
		if testFilter != "" {
			var err error
			selector, err = regexp.Compile(testFilter)
			if err != nil {
				return fmt.Errorf("invalid --test-filter: %w", err)
			}
		}
		for _, bin := range cmd.ListFiles(path, cmd.IsExecutable) {
			tests := cmd.ListTests(bin)
			if selector != nil {
				filtered := make([]string, 0, len(tests))
				for _, test := range tests {
					if selector.MatchString(strings.TrimSuffix(test, "_1")) {
						filtered = append(filtered, test)
					}
				}
				tests = filtered
				if len(tests) == 0 {
					continue
				}
			}
			bin2tests[bin] = tests
			total += len(tests)
		}
		if total == 0 {
			return fmt.Errorf("--test-filter matched no tests under %s", path)
		}
	}

	indexes := make(map[string]*analysis.Index)
	if feature != "mu" && feature != "nosched" {
		for bin := range bin2tests {
			indexes[bin] = loadIndex(bin)
			if opts.SSAMeasureOnce && indexes[bin] == nil {
				return fmt.Errorf("SSA measurement requires a verified manifest for %q", bin)
			}
		}
	}

	var incomplete atomic.Int32
	go func() {
		fmt.Println("----len bin2tests=", len(bin2tests)) // 测试文件的数量
		for bin, tests := range bin2tests {
			fmt.Println("--len tests=", len(tests)) // 单个文件测试函数的数量
			for _, test := range tests {
				cfg := fuzzer.DefaultConfig() //fuzzing 配置
				// 共享 bugset
				//cfg.BugSet = bugset
				cfg.Bin = bin
				cfg.SSAReportDir = outDir
				cfg.TimeoutPolicy, cfg.SSAMode, cfg.SSAIndex = opts.TimeoutPolicy, opts.SSAMode, indexes[bin]
				cfg.Fn = test
				if test == groupEntry {
					cfg.GroupMembers = groupMembers
					cfg.GroupRepeat = repeat
				}
				cfg.MaxWorker = 4
				cfg.TimeOut = timeout
				cfg.RecoverTimeOut = rtimeout
				cfg.MaxFuzzTime = fuzztime
				cfg.LogCh = logCh
				if feature == "mu" || feature == "nosched" || cfg.GroupRepeat > 1 {
					cfg.MaxQuit = 64
					cfg.MaxExecution = 250
				}
				cfg.LogLevel = llevel
				cfg.DisabledInference = disabled
				cfg.DisableEntryReduction = noEntryReduction
				cfg.SharedBugs = sharedBugs
				if feature == "mu" {
					cfg.UseMutate = false
				}
				if feature == "nosched" {
					cfg.NoSchedule = true
				}
				if feature == "random" {
					cfg.RandomSelect = true
					cfg.RandomSeed = seed
				}

				<-limit
				go func(cfg *fuzzer.Config) {
					defer func() {
						limit <- struct{}{}
					}()
					if opts.SSAMeasureOnce {
						status, err := fuzzer.MeasureSSAOnce(cfg)
						if err != nil {
							incomplete.Add(1)
							resCh <- fmt.Sprintf("%s\tSSA_INCOMPLETE\t%v\n", cfg.Fn, err)
						} else {
							resCh <- fmt.Sprintf("%s\t%s\n", cfg.Fn, status)
						}
						return
					}
					m := &fuzzer.Monitor{}
					ok, detail := m.Start(cfg, limit)
					var res string
					if ok {
						res = fmt.Sprintf("%s\tFAIL\t%s\n", cfg.Fn, detail[1])
					} else if cfg.GroupMembers != "" {
						res = fmt.Sprintf("%s\t%s\n", cfg.Fn, m.GroupStatus())
					} else {
						res = fmt.Sprintf("%s\tPASS\n", cfg.Fn)
					}
					resCh <- res
				}(cfg)
			}
		}
	}()

	defer func() {
		fmt.Printf("%v [Fuzzer] Finish, elapsed: %.3fs\n", time.Now().String(), time.Since(startTime).Seconds())
	}()
	if total == 0 {
		fmt.Println("no tests found")
		return nil
	}
	cnt := 0
	for {
		select {
		case v := <-resCh:
			fmt.Printf("%v [%v/%v]\t%s", time.Now().String(), cnt+1, total, v)
			cnt++
			if cnt == total {
				if n := incomplete.Load(); n > 0 {
					return fmt.Errorf("%d incomplete SSA measurements", n)
				}
				// A session can finish with group results still queued in logCh.
				if testGroup != nil {
					for {
						select {
						case line := <-logCh:
							fmt.Printf("%v [WORKER] %s\n", time.Now().String(), line)
						default:
							return nil
						}
					}
				}
				return nil
			}
		case v := <-logCh:
			fmt.Printf("%v [WORKER] %s\n", time.Now().String(), v)
		}
	}
}

// dumpBugReports 将共享 bug 集合中的完整报告按种类追加写入 outDir：
//   - panic     → allpanic.txt
//   - data race → alldatarace.txt
//
// 采用追加模式：run_full 脚本按二进制逐个调用 fuzz，各轮的报告跨进程
// 累积到同一对文件；脚本在整轮实验开始时负责清理旧文件。
// fatal/hang/test_order_panic 等其他种类不写入，仍可在全量 stdout 日志中查看。
func dumpBugReports(bugs *bug.Set, outDir string) error {
	if bugs == nil {
		return nil
	}
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return err
	}

	var panics, races []bug.Record
	for _, rec := range bugs.Snapshot() {
		switch rec.Kind {
		case bug.KindPanic:
			panics = append(panics, rec)
		case bug.KindDataRace:
			races = append(races, rec)
		}
	}

	if err := appendBugRecords(filepath.Join(outDir, "allpanic.txt"), panics); err != nil {
		return err
	}
	return appendBugRecords(filepath.Join(outDir, "alldatarace.txt"), races)
}

// appendBugRecords 将记录追加到指定文件；无记录时仅确保文件存在。
func appendBugRecords(path string, records []bug.Record) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	defer f.Close()

	for i, rec := range records {
		fmt.Fprintf(f, "======== %s #%d ========\n", rec.Kind, i+1)
		fmt.Fprintf(f, "bin=%s test=%s count=%d associated=%d signature=%s",
			rec.Last.Bin, rec.Last.Fn, rec.Count, rec.AssociatedCount, rec.Signature)
		if rec.Last.GroupMembers != "" {
			fmt.Fprintf(f, " group_members=%s%s", rec.Last.GroupMembers, rec.Last.Replay.LogFields())
		}
		fmt.Fprintln(f)
		fmt.Fprintf(f, "%s\n\n", rec.Report)
	}
	return nil
}
