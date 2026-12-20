package fuzzer

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"toolkit/internal/aftergo"
)

func TestBudgetFixture(t *testing.T) {
	path := os.Getenv("GOPIE_BUDGET_FIXTURE")
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString("x"); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	entries := 3
	root := aftergo.RootPath(t.Name())
	trace := aftergo.Trace{Path: root, Instance: 1}
	for i := 1; i <= entries; i++ {
		site := uint64(i)
		aftergo.Write(os.Stderr, aftergo.EntryEdgeLine, aftergo.EntryEdge{
			Parent: 1, Child: i + 1, Site: site, Seq: i, Path: root.Child(site, i),
		})
		trace.Sites = append(trace.Sites, site)
	}
	aftergo.Write(os.Stderr, aftergo.TraceLine, trace)
	fmt.Fprintln(os.Stderr, aftergo.TraceReadyLine)
}

// Count real child launches, including any work outside the monitor counter.
func TestGlobalStopsWithUntriedTargets(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")
	for _, tc := range []struct {
		name      string
		max, quit int
	}{{"max_execution", 2, 64}, {"max_quit", 250, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "runs")
			t.Setenv("GOPIE_BUDGET_FIXTURE", path)
			cfg := DefaultConfig()
			cfg.Bin, cfg.Fn = exe, "TestBudgetFixture"
			cfg.MaxWorker, cfg.MaxPreExecRound = 1, 1
			cfg.MaxExecution, cfg.MaxQuit, cfg.MaxFuzzTime = tc.max, tc.quit, 10
			m := &Monitor{}
			m.Start(cfg, nil)
			runs, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(runs) != 2 || m.etimes != 2 {
				t.Fatalf("want one pre-execution and one batch, got %d launches and %d counted", len(runs), m.etimes)
			}
		})
	}
}
