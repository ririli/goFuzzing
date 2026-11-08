// Package testgroup runs registered tests as one Go test with parallel subtests.
package testgroup

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"toolkit/pkg/function"
	"toolkit/pkg/goroutine"
	"toolkit/pkg/operation"
)

const (
	EnvMembers  = "GOPIE_TEST_GROUP"
	EnvCheck    = "GOPIE_TEST_GROUP_CHECK"
	EntryPrefix = "TestGoPieGroup_"
	ReadyPrefix = "[TEST_GROUP_READY] "
	DonePrefix  = "[TEST_GROUP_DONE] "
)

// Registrations are made by generated init functions before any test runs.
var registered = make(map[string][]func(*testing.T))

func Register(name string, test func(*testing.T)) {
	registered[name] = append(registered[name], test)
}

type MemberResult struct {
	Name   string `json:"name"`
	Status string `json:"status"`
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
	if os.Getenv(EnvCheck) == "1" {
		fmt.Println(ReadyPrefix + mode)
		return
	}

	var finish func()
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
	results := make([]MemberResult, len(members))
	t.Cleanup(func() {
		finish()
		data, err := json.Marshal(results)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Println(DonePrefix + string(data))
	})
	for i, name := range members {
		results[i] = MemberResult{Name: name, Status: "incomplete"}
		t.Run(name, func(child *testing.T) {
			child.Cleanup(func() {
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
