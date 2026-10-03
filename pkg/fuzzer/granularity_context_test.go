package fuzzer

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestGranularityParsersContextEquivalent(t *testing.T) {
	input := gortStderrSample + funcStderrSample + "[GORT_EDGE] {\"parent\":0,\"child\":10,\"count\":2}\n" +
		"[FUNC_EDGE] {\"caller\":1,\"callee\":2,\"count\":3}\n"
	for _, mode := range []GranularityMode{ModeGoroutine, ModeFunction} {
		t.Run(string(mode), func(t *testing.T) {
			a := GetAdapter(mode)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			wantPairs, wantOps, wantErr := a.ParsePairs(input)
			gotPairs, gotOps, gotErr := a.ParsePairsContext(ctx, input)
			if !reflect.DeepEqual(gotPairs, wantPairs) || !reflect.DeepEqual(gotOps, wantOps) || !reflect.DeepEqual(gotErr, wantErr) {
				t.Fatal("context changed mode-specific pair parsing")
			}
			wantEdges, wantErr := a.ParseEdges(input)
			gotEdges, gotErr := a.ParseEdgesContext(ctx, input)
			if !reflect.DeepEqual(gotEdges, wantEdges) || !reflect.DeepEqual(gotErr, wantErr) {
				t.Fatal("context changed mode-specific edge parsing")
			}
			cancel()
			if _, _, err := a.ParsePairsContext(ctx, input); !errors.Is(err, context.Canceled) {
				t.Fatalf("pair parser error=%v, want cancellation", err)
			}
			if _, err := a.ParseEdgesContext(ctx, input); !errors.Is(err, context.Canceled) {
				t.Fatalf("edge parser error=%v, want cancellation", err)
			}
		})
	}
}
