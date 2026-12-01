// Package testgroup runs registered tests as one Go test with parallel subtests.
package testgroup

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"toolkit/pkg/function"
	"toolkit/pkg/goroutine"
	"toolkit/pkg/operation"
)

const (
	EnvMembers        = "GOPIE_TEST_GROUP"
	EnvCheck          = "GOPIE_TEST_GROUP_CHECK"
	EntryPrefix       = "TestGoPieGroup_"
	ReadyPrefix       = "[TEST_GROUP_READY] "
	DonePrefix        = "[TEST_GROUP_DONE] "
	EnvRepeat         = operation.GroupRepeatEnv
	RepeatReadySuffix = " repeat=1"
	RoundStartPrefix  = "[TEST_GROUP_ROUND_START] "
	RoundDonePrefix   = "[TEST_GROUP_ROUND_DONE] "
)

// Registrations are made by generated init functions before any test runs.
var registered = make(map[string][]func(*testing.T))
var roundNumber atomic.Int64

func Register(name string, test func(*testing.T)) {
	registered[name] = append(registered[name], test)
}

type MemberResult struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

type RoundResult struct {
	Round   int            `json:"round"`
	Members []MemberResult `json:"members"`
}

func Run(t *testing.T, mode string) {
	t.Helper()
	raw := os.Getenv(EnvMembers)
	if raw == "" {
		t.Skip("no GoPie test group selected")
	}
	var members []string
	if err := json.Unmarshal([]byte(raw), &members); err != nil || len(members) < 2 {
		t.Fatalf("invalid GoPie test group %q: expected at least two test names", raw)
	}
	seen := make(map[string]bool, len(members))
	for _, name := range members {
		if seen[name] || len(registered[name]) != 1 {
			t.Fatalf("GoPie test group member %q is missing or ambiguous", name)
		}
		seen[name] = true
	}
	replay := false
	if raw := os.Getenv(EnvRepeat); raw != "" {
		count, err := strconv.Atoi(raw)
		if err != nil || count < 2 {
			t.Fatalf("invalid GoPie repeat count %q", raw)
		}
		replay = true
	}
	if os.Getenv(EnvCheck) == "1" {
		ready := ReadyPrefix + mode
		if replay {
			ready += RepeatReadySuffix
		}
		fmt.Println(ready)
		return
	}

	round := 0
	var finish func()
	if replay {
		round = int(roundNumber.Add(1))
		fmt.Printf("%s%d\n", RoundStartPrefix, round)
	} else {
		finish = beginTracing(t, mode)
	}
	results := make([]MemberResult, len(members))
	for i, name := range members {
		results[i] = MemberResult{Name: name, Status: "incomplete"}
	}
	// A panicking subtest can trigger parent cleanup while siblings are active.
	var resultsMu sync.Mutex
	t.Cleanup(func() {
		resultsMu.Lock()
		snapshot := append([]MemberResult(nil), results...)
		resultsMu.Unlock()
		if replay {
			printResult(t, RoundDonePrefix, RoundResult{Round: round, Members: snapshot})
		} else {
			finish()
			printResult(t, DonePrefix, snapshot)
		}
	})
	for i, name := range members {
		t.Run(name, func(child *testing.T) {
			if !replay && mode == "goroutine" {
				goroutine.BindSpawnRoot(child.Name())
			}
			child.Cleanup(func() {
				resultsMu.Lock()
				defer resultsMu.Unlock()
				switch {
				case child.Failed():
					results[i].Status = "fail"
				case child.Skipped():
					results[i].Status = "skip"
				default:
					results[i].Status = "pass"
				}
			})
			registered[name][0](child)
		})
	}
}

func beginTracing(t *testing.T, mode string) (finish func()) {
	switch mode {
	case "goroutine":
		goroutine.EnterMain()
		goroutine.ParseInput()
		finish = func() {
			goroutine.ExitMain()
			goroutine.PrintGoroutinePairs()
		}
	case "function":
		function.EnterMain()
		function.ParseInput()
		finish = func() {
			function.ExitMain()
			function.PrintFunctionPairs()
		}
	default:
		t.Fatalf("unknown GoPie test group mode %q", mode)
	}
	operation.ParseInput()
	return finish
}

func printResult(t *testing.T, prefix string, result any) {
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println(prefix + string(data))
}
