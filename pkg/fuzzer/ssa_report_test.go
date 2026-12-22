package fuzzer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"toolkit/internal/aftergo"
	"toolkit/pkg/analysis"
)

func TestHeuristicModesAndReporting(t *testing.T) {
	root := aftergo.RootPath("TestPolicy")
	idx := &analysis.Index{Sources: map[uint64]string{1: "caller:12", 2: "caller:25"}, Sites: map[uint64]*analysis.Summary{
		1: {Reads: analysis.Set{"a": true, "b": true}, Unknown: analysis.Set{"dynamic-or-builtin:f": true}},
		2: {Writes: analysis.Set{"c": true}},
	}}
	for _, mode := range []string{"prune", "record", "strict", "off"} {
		t.Run(mode, func(t *testing.T) {
			s := newGlobalSearch(t.Context())
			dir := t.TempDir()
			s.configure(&Config{Bin: "demo.test", SSAIndex: idx, SSAReportDir: dir, SSAMode: mode})
			want := mode == "prune"
			for i := 1; i <= 3; i++ {
				if s.filter.skip(globalEntry(root.Child(2, i), root.Child(1, i))) != want {
					t.Fatal("wrong skip on repeated site pair")
				}
			}
			s.filter.log(1, "TestPolicy", "main")
			data, err := os.ReadFile(filepath.Join(dir, "ssa_pairs.jsonl"))
			if mode == "off" {
				if !os.IsNotExist(err) {
					t.Fatal("off wrote a report")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var row ssaSession
			if err = json.Unmarshal(data, &row); err != nil {
				t.Fatal(err)
			}
			if row.Policy != analysis.PolicyVersion || len(row.Pairs) != 1 || row.Pairs[0].Reason != "unknown" ||
				row.Pairs[0].Heuristic != analysis.DisjointObserved || row.Pairs[0].Pruned != want ||
				s.filter.Counts["unknown"] != 1 || s.filter.Counts["independent"] != 0 {
				t.Fatalf("wrong accounting: %+v", row)
			}
		})
	}
}

func TestConcurrentSessionReports(t *testing.T) {
	dir := t.TempDir()
	filter := entryFilter{reportDir: dir, index: &analysis.Index{}, Mode: "prune"}
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			if err := filter.report(uint32(i), "TestConcurrent", "main"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	file, err := os.Open(filepath.Join(dir, "ssa_pairs.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	seen := map[uint32]bool{}
	decoder := json.NewDecoder(file)
	for range 12 {
		var row ssaSession
		if err := decoder.Decode(&row); err != nil {
			t.Fatal(err)
		}
		if seen[row.Session] || len(row.Pairs) != 0 {
			t.Fatalf("unexpected row %+v", row)
		}
		seen[row.Session] = true
	}
}

func TestSSASessionReport(t *testing.T) {
	dir := t.TempDir()
	const large uint64 = 1<<62 + 123
	s := newGlobalSearch(t.Context())
	s.configure(&Config{Bin: "dir/foo.test", SSAReportDir: dir, SSAMode: "record", SSAIndex: &analysis.Index{
		Digest: "index", Sources: map[uint64]string{large: "source"},
		Sites: map[uint64]*analysis.Summary{
			1:     {Writes: analysis.Set{"z": true, "a": true}},
			large: {Reads: analysis.Set{"z": true, "a::f": true}, Unknown: analysis.Set{"unresolved:read:q": true}},
		},
	}})
	s.filter.SitePairs = map[[2]uint64]string{{1, large}: "direct", {large, large}: "independent", {1, 2}: "missing"}
	for id := uint32(1); id <= 2; id++ {
		if err := s.filter.report(id, "Test", "main"); err != nil {
			t.Fatal(err)
		}
	}
	file, err := os.Open(filepath.Join(dir, "ssa_pairs.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	for id := uint32(1); id <= 2; id++ {
		var row ssaSession
		if err := decoder.Decode(&row); err != nil {
			t.Fatal(err)
		}
		if row.Session != id || row.Mode != "record" || row.Digest != "index" || row.Binary != "foo.test" ||
			len(row.Pairs) != 3 || row.Pairs[1].Right != large || row.Pairs[1].Conflict != "a" ||
			row.Sites[large].Source != "source" || len(row.Sites[large].Unknown) != 1 || row.Sites[large].Unknown[0] != "unresolved:read" {
			t.Fatalf("bad report: %+v", row)
		}
	}
}
