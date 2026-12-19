package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
	"toolkit/cmd"
	"toolkit/pkg/bug"
	"toolkit/pkg/fuzzer"
	"toolkit/pkg/testgroup"
)

var groupStarted = make(chan struct{})
var groupInvocations int

func init() {
	testgroup.Register("TestGroupLeader", func(t *testing.T) {
		t.Parallel()
		groupInvocations++
		fmt.Printf("fixture_invocations=%d\n", groupInvocations)
		if groupInvocations == 1 {
			close(groupStarted)
		}
		if groupInvocations == 2 && os.Getenv("GOPIE_FIXTURE_PANIC") == "1" {
			panic("second round fixture panic")
		}
	})
	testgroup.Register("TestGroupFollower", func(t *testing.T) {
		t.Parallel()
		select {
		case <-groupStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("group leader did not run in this process")
		}
	})
}

func TestRepeatedTestGroup(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	_, entry, members, err := planTestGroup(bin, "^TestGroup(Leader|Follower)$", 10, 2)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		child := exec.CommandContext(ctx, bin, "-test.v", "-test.parallel=2", "-test.count=2", "-test.run", "^"+entry+"$")
		child.Env = append(os.Environ(), testgroup.EnvMembers+"="+members, testgroup.EnvCheck+"=", testgroup.EnvRepeat+"=2", "GOPIE_FIXTURE_PANIC=")
		out, err := child.CombinedOutput()
		cancel()
		if err != nil || strings.Count(string(out), testgroup.RoundDonePrefix) != 2 ||
			!strings.Contains(string(out), "fixture_invocations=1") || !strings.Contains(string(out), "fixture_invocations=2") ||
			strings.Contains(string(out), "fixture_invocations=3") {
			t.Fatalf("repeat execution = %v\n%s", err, out)
		}
	}
	t.Setenv("GOPIE_FIXTURE_PANIC", "1")
	cfg := fuzzer.DefaultConfig()
	cfg.Bin, cfg.Fn, cfg.GroupMembers, cfg.GroupRepeat = bin, entry, members, 2
	cfg.MaxWorker, cfg.MaxExecution, cfg.TimeOut = 1, 1, 10
	cfg.LogCh = make(chan string, 32)
	cfg.SharedBugs = bug.NewSet()
	m := &fuzzer.Monitor{}
	if found, _ := m.Start(cfg, nil); !found {
		t.Fatal("second-round panic was lost")
	}
	records := cfg.SharedBugs.Snapshot()
	if len(records) != 1 || records[0].Kind != bug.KindPanic || records[0].Last.GroupMembers != members ||
		records[0].Last.Replay != (bug.ReplayProgress{Requested: 2, Started: 2, Completed: 1}) {
		t.Fatalf("unexpected repeated execution evidence: %+v", records)
	}
}

// These top-level names model the entries that TestPass generates.
func TestGroupLeader_1(t *testing.T)   { t.Skip("subprocess fixture") }
func TestGroupFollower_1(t *testing.T) { t.Skip("subprocess fixture") }
func TestGoPieGroup_1a(t *testing.T)   { testgroup.Run(t, "goroutine") }

func TestPlanTestGroup(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(cmd.ListTests(bin), "TestGoPieGroup_1a") {
		t.Fatal("group entry discovered as an ordinary test")
	}
	pattern := "^TestGroup(Leader|Follower)$"
	tasks, entry, members, err := planTestGroup(bin, pattern, 10, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(tasks, entry) || slices.Contains(tasks, "TestGroupLeader_1") || slices.Contains(tasks, "TestGroupFollower_1") {
		t.Fatalf("expected group entry in place of the two members, got %v", tasks)
	}
	for _, tc := range []struct {
		pattern string
		message string
	}{
		{"[", "invalid --test-group"},
		{"^TestGroupLeader$", "at least two"},
	} {
		if _, _, _, err := planTestGroup(bin, tc.pattern, 10, 1); err == nil || !strings.Contains(err.Error(), tc.message) {
			t.Errorf("planTestGroup(%q) = %v, want %q", tc.pattern, err, tc.message)
		}
	}
	// Two fresh children must each close their own channel and run both members.
	for range 2 {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		child := exec.CommandContext(ctx, bin, "-test.v", "-test.parallel=2", "-test.run", "^"+entry+"$")
		child.Env = append(os.Environ(), testgroup.EnvMembers+"="+members, testgroup.EnvCheck+"=", "Input=", "InputOp=")
		out, err := child.CombinedOutput()
		cancel()
		if err != nil || strings.Count(string(out), testgroup.DonePrefix) != 1 || strings.Count(string(out), `"status":"pass"`) != 2 {
			t.Fatalf("group execution = %v\n%s", err, out)
		}
	}
}

func TestLegacyGroupHandshake(t *testing.T) {
	if os.Getenv("GOPIE_LEGACY_HANDSHAKE") == "1" {
		fmt.Println(testgroup.ReadyPrefix + "function")
		return
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOPIE_LEGACY_HANDSHAKE", "1")
	if err := fuzzer.CheckTestGroup(bin, t.Name(), "[]", 10, 1); err == nil || !strings.Contains(err.Error(), "built for function") {
		t.Fatalf("legacy group error: %v", err)
	}
}
