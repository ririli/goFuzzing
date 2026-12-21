package fuzzer

import (
	"maps"
	"testing"

	"toolkit/pkg/analysis"
)

func TestSSAUnknownCauses(t *testing.T) {
	f := entryFilter{
		index: &analysis.Index{Sites: map[uint64]*analysis.Summary{
			1: {Unknown: analysis.Set{"external:a": true, "external:b": true}},
			2: {Unknown: analysis.Set{"external:b": true, "unresolved:t1": true}},
			3: {},
		}},
		SitePairs: map[[2]uint64]string{
			{1, 1}: "unknown", {1, 2}: "unknown", {1, 3}: "unknown",
			{2, 3}: "direct", {3, 3}: "independent", {3, 4}: "missing",
		},
	}
	affected, sole := f.unknownCauses()
	if !maps.Equal(affected, map[string]int{"external": 3, "unresolved": 1}) ||
		!maps.Equal(sole, map[string]int{"external": 2}) {
		t.Fatalf("affected=%v sole=%v", affected, sole)
	}
}
