package fuzzer

import (
	"testing"
	"toolkit/pkg/bug"
	"toolkit/pkg/testgroup"
)

func TestGroupReplayResult(t *testing.T) {
	const members = `["TestA","TestB"]`
	const first = testgroup.RoundStartPrefix + "1\n" + testgroup.RoundDonePrefix +
		`{"round":1,"members":[{"name":"TestA","status":"skip"},{"name":"TestB","status":"skip"}]}` + "\n"
	const second = testgroup.RoundStartPrefix + "2\n"
	for _, tc := range []struct {
		name, output, status string
		started, completed   int
	}{
		{"second never started", first, "incomplete", 1, 1},
		{"second aborted", first + second, "incomplete", 2, 1},
		{"duplicate completion", first + first, "incomplete", 1, 1},
		{"all skipped", first + second + testgroup.RoundDonePrefix +
			`{"round":2,"members":[{"name":"TestA","status":"skip"},{"name":"TestB","status":"skip"}]}`, "all_skipped", 2, 2},
		{"completed with failure", first + second + testgroup.RoundDonePrefix +
			`{"round":2,"members":[{"name":"TestA","status":"fail"},{"name":"TestB","status":"pass"}]}`, "test_failed", 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, _, got := groupReplayResult(tc.output, members, 2, false)
			want := bug.ReplayProgress{Requested: 2, Started: tc.started, Completed: tc.completed}
			if status != tc.status || got != want {
				t.Fatalf("result = %s %+v, want %s %+v", status, got, tc.status, want)
			}
		})
	}
}
