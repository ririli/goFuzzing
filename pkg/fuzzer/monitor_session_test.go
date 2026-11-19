package fuzzer

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"toolkit/pkg/bug"
)

// This helper is executed by Executor as a test binary. It exercises the
// monitor itself without instrumenting or running any research project.
func TestMonitorSessionHelper(t *testing.T) {
	switch os.Getenv("GOPIE_SESSION_TEST_HELPER") {
	case "wait":
		time.Sleep(20 * time.Second)
	case "fail":
		t.Error("fixture failure")
	case "skip":
		t.Skip("fixture skip")
	case "exit":
		os.Exit(3)
	case "panic":
		panic("fixture panic")
	case "enumerate":
		fmt.Print(monitorRaceReport)
		var trace strings.Builder
		trace.WriteString("[COVERED] 1,2|:10,:20|1.00|observed;\n")
		// Both functions own all operations through their call stacks. The
		// original enumeration must attempt 30,000 x 30,000 combinations;
		// different addresses ensure the regression test uses bounded memory.
		for i := 1; i <= 30000; i++ {
			fmt.Fprintf(&trace, "[FB]chan: obj=%d; opId=%d; gid=0; op=send; fids=1,2;\n", i, i)
		}
		if _, err := os.Stderr.WriteString(trace.String()); err != nil {
			t.Fatal(err)
		}
	}
}

func sessionHelperConfig(t *testing.T, mode string) *Config {
	t.Helper()
	t.Setenv("GOPIE_SESSION_TEST_HELPER", mode)
	// A race-enabled helper must not spend its entire 1s test budget in the
	// race runtime's default exit sleep after it has produced the trace.
	t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.Bin = executable
	cfg.Fn = "TestMonitorSessionHelper"
	cfg.MaxWorker = 2
	cfg.TimeOut = 30
	cfg.MaxFuzzTime = 1
	cfg.MaxPreExecRound = 1
	cfg.SharedBugs = bug.NewSet()
	return cfg
}

func TestMonitorDeadlineWhileWaitingForWorkers(t *testing.T) {
	cfg := sessionHelperConfig(t, "wait")
	m := &Monitor{}
	start := time.Now()
	failed, _ := m.Start(cfg, nil)
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("session cleanup exceeded deadline: %s", elapsed)
	}
	if failed || atomic.LoadInt32(&m.etimes) != 0 {
		t.Fatal("session deadline must cancel the child without inventing an execution timeout bug")
	}
}

func TestMonitorDeadlineDuringFunctionEnumeration(t *testing.T) {
	cfg := sessionHelperConfig(t, "enumerate")
	cfg.Granularity = ModeFunction
	m := &Monitor{}
	start := time.Now()
	failed, detail := m.Start(cfg, nil)
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("enumeration or worker cleanup exceeded deadline: %s", elapsed)
	}
	if atomic.LoadUint32(&cfg.Phase) != 1 {
		t.Fatal("helper did not reach function corpus generation before deadline")
	}
	if !failed || len(detail) < 2 || !strings.Contains(detail[1], "data_race") {
		t.Fatalf("already recorded finding lost on cancellation: %t, %v", failed, detail)
	}
	if cfg.SharedBugs.TriggeredLen() != 1 {
		t.Fatalf("shared findings = %d, want 1", cfg.SharedBugs.TriggeredLen())
	}
}

func TestMonitorCanceledLogKeepsRecordedFindings(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	bugs := bug.NewSet()
	analysis := analyzeRunContext(ctx, RunContext{Out: Output{Trace: monitorRaceReport}}, 1, bugs, nil, "", "")
	cancel()
	// There is no logger receiver; cancellation must release this send.
	logBugFindingsContext(ctx, make(chan string), 1, 1, analysis.findings)
	if failed, _ := monitorResult(bugs); !failed {
		t.Fatal("a canceled log send discarded an already recorded bug")
	}
}

type monitorParserContext struct {
	context.Context
	cancel context.CancelFunc
	checks int
	limit  int
}

func (ctx *monitorParserContext) Err() error {
	ctx.checks++
	if ctx.limit > 0 && ctx.checks > ctx.limit {
		ctx.cancel()
	}
	return ctx.Context.Err()
}

func TestAnalyzeRunKeepsCompletedEventsWhenLaterParsingCancels(t *testing.T) {
	base, cancel := context.WithCancel(context.Background())
	defer cancel()
	counter := &monitorParserContext{Context: base, cancel: cancel}
	first := analyzeRunContext(counter, RunContext{Out: Output{Trace: monitorRaceReport}}, 1, bug.NewSet(), nil, "", "")
	if !first.triggered {
		t.Fatal("fixture must parse a complete race")
	}

	base, cancel = context.WithCancel(context.Background())
	defer cancel()
	ctx := &monitorParserContext{Context: base, cancel: cancel, limit: counter.checks + 8}
	bugs, shared := bug.NewSet(), bug.NewSet()
	trace := monitorRaceReport + strings.Repeat("later ordinary output\n", 10000)
	analysis := analyzeRunContext(ctx, RunContext{Out: Output{Trace: trace}}, 2, bugs, shared, "", "")
	if ctx.Context.Err() == nil {
		t.Fatal("later parsing did not reach cancellation")
	}
	if !analysis.triggered || !analysis.newOracleFinding || bugs.TriggeredLen() != 1 || shared.TriggeredLen() != 1 {
		t.Fatal("completed event was lost when parsing later output exceeded the budget")
	}
}
