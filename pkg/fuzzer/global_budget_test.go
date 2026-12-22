package fuzzer

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	if _, err = fmt.Fprintln(f, os.Getenv("TIMEOUT"), os.Getenv(aftergo.BatchEnv)); err != nil {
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

// A synthetic trace without any rendezvous events must exhaust each target
// in exactly three attempts, without launching empty batches while draining.
func TestGlobalStopsAfterUnmatchedTargets(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")
	for _, tc := range []struct {
		name    string
		workers int
	}{{"serial", 1}, {"concurrent", 4}} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "runs")
			t.Setenv("GOPIE_BUDGET_FIXTURE", path)
			cfg := DefaultConfig()
			cfg.TimeOut = 500
			cfg.Bin, cfg.Fn = exe, "TestBudgetFixture"
			cfg.MaxWorker, cfg.MaxPreExecRound = tc.workers, 1
			cfg.MaxExecution, cfg.MaxQuit, cfg.MaxFuzzTime = 1, 1, 10
			m := &Monitor{}
			m.Start(cfg, nil)
			runs, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSuffix(string(runs), "\n"), "\n")
			if len(lines) != int(m.etimes) || len(lines) <= tc.workers {
				t.Fatalf("launches=%d counted=%d", len(lines), m.etimes)
			}
			attempts := map[string]int{}
			for i, line := range lines {
				limit, data, _ := strings.Cut(line, " ")
				if i < tc.workers {
					if limit != "500" || data != "" {
						t.Fatal(line)
					}
					continue
				}
				var b aftergo.Batch
				if limit != "30" || json.Unmarshal([]byte(data), &b) != nil || b.Empty() {
					t.Fatalf("unexpected directed run: %s", line)
				}
				for _, p := range b.Entries {
					attempts[p.String()]++
				}
				for _, p := range b.Spawns {
					attempts[p.String()]++
				}
			}
			// Three sibling pairs, and three hooks targeting earlier branches.
			if len(attempts) != 6 {
				t.Fatalf("incomplete search: %v", attempts)
			}
			for key, count := range attempts {
				if count != 3 {
					t.Fatalf("%s: %d attempts", key, count)
				}
			}
		})
	}
}

func TestGlobalExecutionTimeout(t *testing.T) {
	for _, limit := range []int{10, 500, 900} {
		for _, samples := range [][]time.Duration{nil, {400 * time.Second}} {
			if got := globalExecutionTimeout(samples, limit); got != limit {
				t.Fatalf("samples=%v: got %d, want cap %d", samples, got, limit)
			}
		}
	}
	for _, tc := range []struct {
		samples []time.Duration
		want    int
	}{
		{nil, 600},
		{[]time.Duration{time.Second}, 30},
		{[]time.Duration{30 * time.Second, 10 * time.Second}, 60},
		{[]time.Duration{time.Second, 41 * time.Second, 2 * time.Second}, 62},
		{[]time.Duration{400 * time.Second}, 600},
	} {
		if got := globalExecutionTimeout(tc.samples, 600); got != tc.want {
			t.Fatalf("%v: got %d, want %d", tc.samples, got, tc.want)
		}
	}
}
