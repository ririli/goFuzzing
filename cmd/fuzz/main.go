package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"toolkit/cmd"
	"toolkit/internal/inference"

	"github.com/jessevdk/go-flags"
)

var opts struct {
	T           string  `long:"timeout" description:"Instrument single go source file"`
	RT          string  `long:"recovertimeout" description:"Output instrumented golang source file to the given file. Only allow when instrumenting single golang source file"`
	FT          string  `long:"fuzztime" description:"per-test total fuzzing session time limit in seconds, 0 = unlimited"`
	PATH        string  `long:"path" description:"path"`
	TASK        string  `long:"task" description:"task"`
	LL          string  `long:"llevel" description:"log level [info, debug, normal]"`
	MaxWoker    string  `long:"max" description:"max workers"`
	Fn          string  `long:"func" description:"function"`
	Feature     string  `long:"feature" description:"[full, nosched (instrumented, no active scheduling), random (uniform selection from the same pool), mu (without mutation)]"`
	Seed        *string `long:"seed" description:"full with --feature random only: selection seed (default 1)"`
	LeakCheck   string  `long:"check" description:"the position of leakcheck [inside, outside]"`
	Output      string  `long:"output" short:"o" description:"output directory for binary files"`
	OutDir      string  `long:"outdir" description:"directory for aggregated bug reports (allpanic.txt / alldatarace.txt), default gopieRes"`
	Resume      bool    `long:"resume" description:"full only: resume first-dispatch coverage from the result directory"`
	Granularity string  `long:"granularity" description:"fuzzing granularity [goroutine, function]. Overrides FUZZ_MODE env var."`
	NoAfterGo   bool    `long:"no-aftergo" description:"Disable AfterGo instrumentation with --task inst in goroutine mode"`
	TestGroup   *string `long:"test-group" description:"full only: group tests in one binary by regex on their original names"`
	TestFilter  *string `long:"test-filter" description:"full only: run only tests whose name (without the _1 suffix) matches this regex"`
	TestRepeat  *string `long:"test-repeat" description:"full with --test-group only: rounds per process (default 1; >1 replays without scheduling)"`

	DisableInference *string `long:"disable-inference" description:"Comma-separated inference rules to disable: g-parent,g-child,g-sibling,g-sibling-all,f-caller,f-callee (full/lite)"`
	NoEntryReduction bool    `long:"no-entry-reduction" description:"Keep ancestor entry targets for comparison (goroutine full/lite)"`
}

func ParseFlags() {

	if _, err := flags.Parse(&opts); err != nil {
		switch flagsErr := err.(type) {
		case flags.ErrorType:
			if flagsErr == flags.ErrHelp {
				os.Exit(0)
			}
			os.Exit(1)
		default:
			os.Exit(1)
		}
	}
}

// resolveGranularity 解析颗粒度：CLI 标志优先，否则从 FUZZ_MODE 环境变量读取，
// 最终统一经 cmd.NormalizeGranularity 归一化（大小写不敏感，支持 func 别名，默认 goroutine）。
func resolveGranularity() string {
	if opts.Granularity != "" {
		return cmd.NormalizeGranularity(opts.Granularity)
	}
	return cmd.NormalizeGranularity(os.Getenv("FUZZ_MODE"))
}

func testFilterValue(filter *string) string {
	if filter == nil {
		return ""
	}
	return *filter
}

func main() {
	ParseFlags()
	if opts.NoEntryReduction && (resolveGranularity() != "goroutine" || (opts.TASK != "full" && opts.TASK != "lite")) {
		fmt.Fprintln(os.Stderr, "--no-entry-reduction requires goroutine granularity and --task full or lite")
		os.Exit(1)
	}
	if opts.NoAfterGo && (opts.TASK != "inst" || resolveGranularity() != "goroutine") {
		fmt.Fprintln(os.Stderr, "--no-aftergo requires --task inst in goroutine mode")
		os.Exit(1)
	}
	var disabled inference.Disabled
	if opts.DisableInference != nil {
		if opts.TASK != "full" && opts.TASK != "lite" && opts.TASK != "validate-inference" {
			fmt.Fprintln(os.Stderr, "--disable-inference requires --task full or lite")
			os.Exit(1)
		}
		var err error
		disabled, err = inference.Parse(*opts.DisableInference)
		if err != nil {
			fmt.Fprintf(os.Stderr, "--disable-inference: %v\n", err)
			os.Exit(1)
		}
	}
	if opts.TASK == "validate-inference" {
		fmt.Println(disabled)
		return
	}
	if opts.TestGroup != nil && opts.TASK != "full" {
		fmt.Fprintln(os.Stderr, "--test-group requires --task full")
		os.Exit(1)
	}
	if opts.Resume && opts.TASK != "full" {
		fmt.Fprintln(os.Stderr, "--resume requires --task full")
		os.Exit(1)
	}
	if opts.TestFilter != nil {
		if opts.TASK != "full" {
			fmt.Fprintln(os.Stderr, "--test-filter requires --task full")
			os.Exit(1)
		}
		if opts.TestGroup != nil {
			fmt.Fprintln(os.Stderr, "--test-filter cannot be combined with --test-group")
			os.Exit(1)
		}
		if *opts.TestFilter == "" {
			fmt.Fprintln(os.Stderr, "--test-filter requires a nonempty regular expression")
			os.Exit(1)
		}
	}
	repeat := 1
	if opts.TestRepeat != nil {
		if opts.TestGroup == nil || opts.TASK != "full" {
			fmt.Fprintln(os.Stderr, "--test-repeat requires --task full and --test-group")
			os.Exit(1)
		}
		var err error
		repeat, err = strconv.Atoi(*opts.TestRepeat)
		if err != nil || repeat < 1 || strconv.Itoa(repeat) != *opts.TestRepeat {
			fmt.Fprintln(os.Stderr, "--test-repeat requires a positive integer")
			os.Exit(1)
		}
	}
	switch opts.Feature {
	case "", "full", "nosched", "random", "mu":
	case "fb":
		fmt.Fprintln(os.Stderr, "--feature fb is not implemented; use --feature nosched for the no-schedule control")
		os.Exit(1)
	default:
		fmt.Fprintf(os.Stderr, "unknown --feature %q\n", opts.Feature)
		os.Exit(1)
	}
	var seed int64 = 1
	if opts.Seed != nil {
		if opts.Feature != "random" {
			fmt.Fprintln(os.Stderr, "--seed requires --feature random")
			os.Exit(1)
		}
		var err error
		seed, err = strconv.ParseInt(*opts.Seed, 10, 64)
		if err != nil || strconv.FormatInt(seed, 10) != *opts.Seed {
			fmt.Fprintln(os.Stderr, "--seed requires an integer")
			os.Exit(1)
		}
	}
	granularity := resolveGranularity()
	fmt.Printf("[FUZZ] Granularity mode: %s\n", granularity)

	if opts.TASK == "full" || opts.TASK == "lite" {
		fmt.Printf("[FUZZ] Disabled inference: %q\n", disabled.String())
		if granularity == "goroutine" {
			fmt.Printf("[FUZZ] Instance entry reduction: %t\n", !opts.NoEntryReduction)
		}
	}

	switch opts.TASK {
	case "lite":
		var timeout, rtimeout, fuzztime int64
		var maxworker int
		if opts.RT != "" {
			rtimeout, _ = strconv.ParseInt(opts.RT, 10, 32)
		}
		if opts.T != "" {
			timeout, _ = strconv.ParseInt(opts.T, 10, 32)
		}
		if opts.FT != "" {
			fuzztime, _ = strconv.ParseInt(opts.FT, 10, 32)
		}
		if opts.MaxWoker != "" {
			max, _ := strconv.ParseInt(opts.MaxWoker, 10, 32)
			maxworker = int(max)
		}
		Lite(opts.PATH, opts.Fn, opts.LL, int(timeout), int(rtimeout), int(fuzztime), maxworker, granularity, disabled, opts.NoEntryReduction)
	case "full":
		var timeout, rtimeout, fuzztime int64
		if opts.RT != "" {
			rtimeout, _ = strconv.ParseInt(opts.RT, 10, 32)
		}
		if opts.T != "" {
			timeout, _ = strconv.ParseInt(opts.T, 10, 32)
		}
		if opts.FT != "" {
			fuzztime, _ = strconv.ParseInt(opts.FT, 10, 32)
		}
		var maxworker int
		if opts.MaxWoker != "" {
			max, _ := strconv.ParseInt(opts.MaxWoker, 10, 32)
			maxworker = int(max)
		}
		if err := Full(opts.PATH, opts.LL, opts.Feature, seed, maxworker, int(timeout), int(rtimeout), int(fuzztime), granularity, opts.OutDir, opts.TestGroup, testFilterValue(opts.TestFilter), repeat, disabled, opts.NoEntryReduction, opts.Resume); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "inst":
		paths := cmd.ListFiles(opts.PATH, func(s string) bool {
			return strings.HasSuffix(s, ".go")
		})
		pos := "outside"
		if opts.LeakCheck != "" {
			pos = opts.LeakCheck
		}
		if err := Inst(paths, pos, granularity, opts.NoAfterGo); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "bins":
		paths := cmd.ListFiles(opts.PATH, func(s string) bool {
			return strings.HasSuffix(s, "_test.go")
		})
		Bins(paths, opts.Output)
	default:
		fmt.Println("error argument" + " " + opts.TASK)
	}
}
