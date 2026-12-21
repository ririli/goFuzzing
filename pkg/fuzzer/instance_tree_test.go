package fuzzer

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"toolkit/internal/aftergo"
	"toolkit/pkg/goroutine"
)

func TestCandidateTwoChildProcess(t *testing.T) {
	if os.Getenv("GOPIE_CANDIDATE_TWO_CHILD") == "" {
		return
	}
	goroutine.ParseInput()
	goroutine.BindSpawnRoot(t.Name())
	var running sync.WaitGroup
	start := func(site uint64, body func()) {
		launch := goroutine.PrepareSpawn(site)
		running.Add(1)
		go func() {
			defer running.Done()
			goroutine.ChildSpawnEntry(launch)
			if os.Getenv("Input") != "" {
				goroutine.Enter(site, 0)
				defer goroutine.Exit(site)
			}
			if body != nil {
				body()
			}
		}()
		goroutine.AfterGo(launch)
	}
	start(10, nil)
	start(20, func() { start(40, nil) })
	start(30, nil)
	running.Wait()
	if os.Getenv(aftergo.BatchEnv) == "" && os.Getenv(aftergo.BatchFileEnv) == "" {
		fmt.Fprintln(os.Stderr, "[COVERED] 10,40|:10,:40|1.00|observed;")
	}
	goroutine.PrintGoroutinePairs()
}

func TestCandidateTwoMonitorProcess(t *testing.T) {
	if os.Getenv("GOPIE_CANDIDATE_TWO_DRIVER") == "" {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.Bin, cfg.Fn = exe, "TestCandidateTwoChildProcess"
	cfg.MaxWorker, cfg.MaxPreExecRound = 3, 2
	cfg.MaxExecution, cfg.MaxFuzzTime = 20, 12
	switch os.Getenv("GOPIE_CANDIDATE_TWO_DRIVER") {
	case "nosched":
		cfg.NoSchedule = true
	case "mu":
		cfg.UseMutate = false
	case "random":
		cfg.RandomSelect = true
		cfg.RandomSeed = 7
	}
	if failed, _ := new(Monitor).Start(cfg, nil); failed {
		t.Fatal("unexpected finding")
	}
}

func TestCandidateTwoMonitorDispatch(t *testing.T) {
	t.Setenv("GOPIE_CANDIDATE_TWO_DRIVER", "1")
	t.Setenv("GOPIE_CANDIDATE_TWO_CHILD", "1")
	t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, exe, "-test.run", "^TestCandidateTwoMonitorProcess$").CombinedOutput()
	if err != nil {
		t.Fatalf("monitor fixture: %v\n%s", err, output)
	}
	root := aftergo.RootPath("TestCandidateTwoChildProcess")
	entry := root.Child(20, 2).Child(40, 1)
	anchor := aftergo.NewEntryTarget(root.Child(10, 1), entry)
	derived := aftergo.Target{OwnerPath: root, EntryPath: entry, AfterSite: 30, AfterSeq: 3}
	var entryCovered, afterCovered bool
	var report pairCoverageSummary
	for line := range strings.SplitSeq(string(output), "\n") {
		if payload, ok := strings.CutPrefix(line, "[PAIR_COVERAGE] "); ok {
			if err := json.Unmarshal([]byte(payload), &report); err != nil {
				t.Fatalf("decode pair summary: %v", err)
			}
		}
		if !strings.Contains(line, "status=covered") {
			continue
		}
		if strings.HasPrefix(line, "[ENTRY_RESULT]") && strings.Contains(line, anchor.String()) {
			entryCovered = true
		}
		if strings.HasPrefix(line, "[AFTERGO_RESULT]") && strings.Contains(line, derived.String()) {
			afterCovered = true
		}
	}
	if !afterCovered || !entryCovered || !strings.Contains(string(output), "[GLOBAL_PRESTAGE] witnesses=1 overlap_evidence=1") ||
		!strings.Contains(string(output), "batch_id=1 capacity=1 actual=1 input={\"entries\":["+anchor.String()+"]") {
		t.Fatalf("expected the overlapping entry to dispatch first, and both target kinds to cover:\n%s", output)
	}
	for _, row := range report.Rows {
		if row.Rule == "all" && row.Anchor == "all" && row.Hit > 0 && report.PreExecOverlaps == 1 {
			return
		}
	}
	t.Fatalf("ordinary entry coverage missing from session report:\n%s", output)
}

func TestGortDispatchFeatures(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOPIE_CANDIDATE_TWO_CHILD", "1")
	t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")
	for _, feature := range []string{"nosched", "mu", "random"} {
		t.Run(feature, func(t *testing.T) {
			t.Setenv("GOPIE_CANDIDATE_TWO_DRIVER", feature)
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			out, err := exec.CommandContext(ctx, exe, "-test.run", "^TestCandidateTwoMonitorProcess$").CombinedOutput()
			log := string(out)
			if err != nil || !strings.Contains(log, "[PAIR_COVERAGE] ") {
				t.Fatalf("monitor: %v\n%s", err, out)
			}
			global := strings.Contains(log, "[GLOBAL_BATCH]")
			entry := strings.Contains(log, "[ENTRY_RESULT]")
			after := strings.Contains(log, "[AFTERGO_RESULT]")
			if global != (feature == "random") || (feature == "nosched" && (entry || after || strings.Contains(log, "[OP_ATTEMPT]"))) || (feature == "mu" && (!entry || after)) {
				t.Fatalf("unexpected dispatch for %s\n%s", feature, out)
			}
		})
	}
}
