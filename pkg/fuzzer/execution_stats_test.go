package fuzzer

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestExecutionOutcome(t *testing.T) {
	for _, fixture := range []struct {
		mode string
		want executionOutcome
	}{
		{"pass", executionCompleted},
		{"fail", executionCompleted},
		{"skip", executionSkipped},
		{"exit", executionOtherExit},
		{"panic", executionOtherExit},
		{"missing", executionStartError},
	} {
		t.Run(fixture.mode, func(t *testing.T) {
			cfg := sessionHelperConfig(t, fixture.mode)
			if fixture.mode == "missing" {
				cfg.Bin = filepath.Join(t.TempDir(), "missing")
			}
			in := Input{cmd: cfg.Bin, args: testArgs(cfg.Fn), timeout: cfg.TimeOut}
			out := (&Executor{}).Run(in)
			run := RunContext{In: in, Out: out}
			if got := run.executionOutcome(cfg.Fn); got != fixture.want {
				t.Fatalf("outcome = %d, want %d, stdout = %q, error = %v", got, fixture.want, out.O, out.Err)
			}
			if strings.Contains(out.O, "{TIMEOUT_EXEC}") {
				t.Fatalf("unexpected timeout in stdout: %q", out.O)
			}
			if fixture.mode == "panic" && !strings.Contains(out.O, "--- FAIL: "+cfg.Fn+" (") {
				t.Fatalf("panic fixture did not exercise the premature FAIL marker: %q", out.O)
			}
		})
	}
}

func TestExecutionOutcomeRequiresTopLevelMarker(t *testing.T) {
	run := RunContext{Out: Output{started: true, O: "    --- PASS: TestTarget/subtest (0.00s)\n--- FAIL: TestTargetOther (0.00s)\n"}}
	if got := run.executionOutcome("TestTarget"); got != executionOtherExit {
		t.Fatalf("outcome = %d, want other exit", got)
	}
}

func TestMonitorExecutionLogHelper(t *testing.T) {
	mode := os.Getenv("GOPIE_EXECUTION_LOG_HELPER")
	if mode == "" {
		return
	}
	cfg := sessionHelperConfig(t, "wait")
	switch mode {
	case "timeout":
		cfg.NoSchedule = true // This fixture exercises a fixed one-second process limit.
		cfg.TimeOut = 1
		cfg.MaxFuzzTime = 5
		cfg.MaxExecution = 1
	case "start-error":
		cfg.Bin = filepath.Join(t.TempDir(), "missing")
		cfg.MaxExecution = 1
	}
	monitor := &Monitor{}
	if failed, _ := monitor.Start(cfg, nil); failed {
		t.Fatal("process timeouts or cancellations must not trigger the bug oracle")
	}
	if mode == "cancel" && atomic.LoadInt32(&monitor.etimes) != 0 {
		t.Fatal("the monitor received an execution result after the session deadline")
	}
}

func TestMonitorLogsExecutionOutcomes(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	summary := regexp.MustCompile(`(?m)^\[FUZZER_EXEC_SUMMARY\] session=(\d+) test="TestMonitorSessionHelper" started=(\d+) completed=(\d+) skipped=(\d+) execution_timeouts=(\d+) session_canceled=(\d+) other_exits=(\d+) start_errors=(\d+)$`)
	timeout := regexp.MustCompile(`(?m)^\{TIMEOUT_EXEC\} session=(\d+) test="TestMonitorSessionHelper" attempt=(\d+) timeout_s=1 elapsed_s=\d+\.\d+$`)
	for _, mode := range []string{"timeout", "cancel", "start-error"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("GOPIE_EXECUTION_LOG_HELPER", mode)
			t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			output, err := exec.CommandContext(ctx, executable, "-test.run", "^TestMonitorExecutionLogHelper$").CombinedOutput()
			if err != nil {
				t.Fatalf("monitor fixture failed: %v\n%s", err, output)
			}
			summaries := summary.FindAllStringSubmatch(string(output), -1)
			if len(summaries) != 1 {
				t.Fatalf("expected one summary, got:\n%s", output)
			}
			fields := summaries[0]
			started, _ := strconv.Atoi(fields[2])
			timeouts, _ := strconv.Atoi(fields[5])
			canceled, _ := strconv.Atoi(fields[6])
			if started != timeouts+canceled || fields[3] != "0" || fields[4] != "0" || fields[7] != "0" {
				t.Fatalf("unexpected outcome counts: %s", fields[0])
			}
			if strings.Count(string(output), "{TIMEOUT_EXEC}") != timeouts {
				t.Fatalf("timeout log count differs from summary:\n%s", output)
			}
			attempts := make(map[string]bool)
			for _, line := range timeout.FindAllStringSubmatch(string(output), -1) {
				if line[1] != fields[1] || attempts[line[2]] {
					t.Fatalf("invalid session or attempt on timeout line: %s", line[0])
				}
				attempts[line[2]] = true
			}
			if len(attempts) != timeouts {
				t.Fatalf("timeout lines were missing or malformed:\n%s", output)
			}
			switch mode {
			case "timeout":
				if timeouts == 0 || fields[8] != "0" {
					t.Fatalf("expected a single-execution timeout:\n%s", output)
				}
			case "cancel":
				if canceled != 2 || timeouts != 0 || fields[8] != "0" {
					t.Fatalf("expected both workers to be canceled by the session:\n%s", output)
				}
			case "start-error":
				if started != 0 || fields[8] == "0" {
					t.Fatalf("expected only start errors:\n%s", output)
				}
			}
		})
	}
}
