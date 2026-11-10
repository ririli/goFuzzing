package fuzzer

import (
	"fmt"
	"reflect"
	"testing"
)

func TestSelectPairsRandomIsSeeded(t *testing.T) {
	pairs := make(map[string]int, 12)
	for i := 0; i < 12; i++ {
		pairs[fmt.Sprintf("p%02d", i)] = i
	}
	score := func(key string) float64 { return float64(pairs[key]) }

	first := &sessionWork{}
	first.setRandom(7)
	gotFirst, ok := selectPairs(first, pairs, 4, score)
	if !ok {
		t.Fatal("first random selection was canceled")
	}
	second := &sessionWork{}
	second.setRandom(7)
	gotSecond, ok := selectPairs(second, pairs, 4, score)
	if !ok {
		t.Fatal("second random selection was canceled")
	}
	if !reflect.DeepEqual(gotFirst, gotSecond) {
		t.Fatalf("same seed selected different pairs:\n%v\n%v", gotFirst, gotSecond)
	}

	other := &sessionWork{}
	other.setRandom(8)
	gotOther, ok := selectPairs(other, pairs, 4, score)
	if !ok {
		t.Fatal("other random selection was canceled")
	}
	if reflect.DeepEqual(gotFirst, gotOther) {
		t.Fatalf("different seeds selected the same pairs: %v", gotFirst)
	}
}

func TestSelectPairsDefaultsToFeedbackRanking(t *testing.T) {
	pairs := map[string]int{"low": 1, "mid": 5, "high": 9}
	score := func(key string) float64 { return float64(pairs[key]) }
	work := &sessionWork{}
	got, ok := selectPairs(work, pairs, 2, score)
	if !ok {
		t.Fatal("selection was canceled")
	}
	if len(got) != 2 || got[0].key != "high" || got[1].key != "mid" {
		t.Fatalf("feedback ranking changed: %v", got)
	}
}
