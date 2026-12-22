package fuzzer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"toolkit/internal/aftergo"
	"toolkit/pkg/analysis"
)

func TestMeasureSSAOnce(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")
	dir := t.TempDir()
	path := filepath.Join(dir, "runs")
	t.Setenv("GOPIE_BUDGET_FIXTURE", path)
	cfg := DefaultConfig()
	cfg.Bin, cfg.Fn, cfg.SSAReportDir = exe, "TestBudgetFixture", dir
	cfg.MaxWorker = 4
	cfg.MaxFuzzTime = 10
	cfg.SSAIndex = &analysis.Index{
		Sources: map[uint64]string{1: "input.go:11", 2: "input.go:22", 3: "input.go:33"},
		Sites: map[uint64]*analysis.Summary{
			1: {Reads: analysis.Set{"y": true}, Writes: analysis.Set{"x": true}, Unknown: analysis.Set{"closure": true}},
			2: {Reads: analysis.Set{"z": true}},
			3: {Writes: analysis.Set{"x": true}},
		},
	}
	status, err := MeasureSSAOnce(cfg)
	if err != nil || status != "SSA_MEASURED" {
		t.Fatalf("status=%s err=%v", status, err)
	}
	runs, err := os.ReadFile(path)
	if err != nil || strings.Count(string(runs), "\n") != 1 || !strings.HasSuffix(string(runs), " \n") {
		t.Fatalf("expected one natural execution, got %q, err=%v", runs, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "ssa_pairs.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var row ssaSession
	if err := json.Unmarshal(data, &row); err != nil {
		t.Fatal(err)
	}
	if row.Phase != "preexec" || len(row.Pairs) != 3 || row.Pairs[0].Heuristic != analysis.DisjointObserved ||
		!row.Pairs[0].Pruned || row.Pairs[1].Reason != "direct" || row.Pairs[1].Pruned ||
		row.Pairs[2].Reason != "independent" || !row.Pairs[2].Pruned {
		t.Fatalf("unexpected comparison: %+v", row)
	}
}

func TestMeasureBeyondFrontier(t *testing.T) {
	s := newGlobalSearch(t.Context())
	s.configure(&Config{SSAMode: "record", SSAIndex: &analysis.Index{}})
	root := aftergo.RootPath("Test")
	var entries []instancePoint
	for i := 1; i <= 24; i++ {
		entries = append(entries, instancePoint{path: root.Child(uint64(i), i)})
	}
	s.products[structuralEntries] = []instanceProduct{{left: entries, right: entries, triangular: true}}
	s.products[overlapEntries] = []instanceProduct{{left: entries[:1], right: entries[1:]}}
	s.measureEntries()
	if len(s.pending) != 0 || len(s.filter.SitePairs) != 276 || s.filter.Counts["missing"] != 276 {
		t.Fatalf("pending=%d groups=%d counts=%v", len(s.pending), len(s.filter.SitePairs), s.filter.Counts)
	}
}

func TestMeasureIncompleteTrace(t *testing.T) {
	cfg := sessionHelperConfig(t, "exit")
	cfg.SSAIndex = &analysis.Index{}
	cfg.SSAReportDir = t.TempDir()
	if _, err := MeasureSSAOnce(cfg); err == nil {
		t.Fatal("accepted incomplete trace")
	}
	if _, err := os.Stat(filepath.Join(cfg.SSAReportDir, "ssa_pairs.jsonl")); !os.IsNotExist(err) {
		t.Fatal("reported incomplete sample as zero pairs")
	}
}
