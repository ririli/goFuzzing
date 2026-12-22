package fuzzer

import (
	"cmp"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"toolkit/pkg/analysis"
)

// One row per session, including sessions with zero evaluated groups. A pair
// occurs once per row, matching GLOBAL_SSA.raw, regardless of instance count.
type ssaSession struct {
	Policy  int                `json:"policy"`
	Version int                `json:"version"`
	Digest  string             `json:"digest"`
	Binary  string             `json:"binary"`
	Session uint32             `json:"session"`
	Test    string             `json:"test"`
	Phase   string             `json:"phase"`
	Mode    string             `json:"mode"`
	Sites   map[uint64]ssaSite `json:"sites"`
	Pairs   []ssaPair          `json:"pairs"`
}
type ssaSite struct {
	Source  string   `json:"source,omitempty"`
	Unknown []string `json:"unknown,omitempty"`
}
type ssaPair struct {
	Heuristic string `json:"heuristic,omitempty"`
	Pruned    bool   `json:"pruned"`
	Left      uint64 `json:"left,string"`
	Right     uint64 `json:"right,string"`
	Reason    string `json:"reason"`
	Conflict  string `json:"conflict,omitempty"`
}

var ssaReportMu sync.Mutex

func (f *entryFilter) report(id uint32, test, phase string) error {
	if f.reportDir == "" || f.index == nil {
		return nil
	}
	row := ssaSession{Policy: analysis.PolicyVersion, Version: analysis.Version, Digest: f.Digest, Binary: filepath.Base(f.binary), Session: id, Test: test, Phase: phase, Mode: f.Mode,
		Sites: map[uint64]ssaSite{}, Pairs: make([]ssaPair, 0, len(f.SitePairs))}
	for ids, reason := range f.SitePairs {
		for _, site := range ids {
			if _, ok := row.Sites[site]; ok {
				continue
			}
			causes := analysis.Set{}
			if s := f.index.Sites[site]; s != nil {
				for reason := range s.Unknown {
					kind, detail, _ := strings.Cut(reason, ":")
					if kind == "unresolved" {
						dir, _, _ := strings.Cut(detail, ":")
						kind += ":" + dir
					}
					causes[kind] = true
				}
			}
			row.Sites[site] = ssaSite{Source: f.index.Sources[site], Unknown: slices.Sorted(maps.Keys(causes))}
		}
		pair := ssaPair{Left: ids[0], Right: ids[1], Reason: reason, Heuristic: f.Heuristics[ids], Pruned: f.prunes(ids, reason)}
		if reason == "direct" {
			pair.Conflict = analysis.ConflictWitness(f.index.Sites[ids[0]], f.index.Sites[ids[1]])
		}
		row.Pairs = append(row.Pairs, pair)
	}
	slices.SortFunc(row.Pairs, func(a, b ssaPair) int {
		if a.Left != b.Left {
			return cmp.Compare(a.Left, b.Left)
		}
		return cmp.Compare(a.Right, b.Right)
	})
	if err := os.MkdirAll(f.reportDir, 0755); err != nil {
		return err
	}
	data, err := json.Marshal(row)
	if err != nil {
		return err
	}
	ssaReportMu.Lock()
	defer ssaReportMu.Unlock()
	file, err := os.OpenFile(filepath.Join(f.reportDir, "ssa_pairs.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return err
	}
	if _, err = file.Write(append(data, '\n')); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}
