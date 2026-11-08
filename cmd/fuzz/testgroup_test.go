package main

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
	"toolkit/cmd"
	"toolkit/pkg/fuzzer"
	"toolkit/pkg/testgroup"
)

var groupStarted = make(chan struct{})

func init() {
	testgroup.Register("TestGroupLeader", func(t *testing.T) {
		t.Parallel()
		close(groupStarted)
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
	tasks, entry, members, err := planTestGroup(bin, pattern, fuzzer.ModeGoroutine, 10)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(tasks, entry) || slices.Contains(tasks, "TestGroupLeader_1") || slices.Contains(tasks, "TestGroupFollower_1") {
		t.Fatalf("expected group entry in place of the two members, got %v", tasks)
	}
	for _, tc := range []struct {
		pattern string
		mode    fuzzer.GranularityMode
		message string
	}{
		{"[", fuzzer.ModeGoroutine, "invalid --test-group"},
		{"^TestGroupLeader$", fuzzer.ModeGoroutine, "at least two"},
		{pattern, fuzzer.ModeFunction, "built for goroutine"},
	} {
		if _, _, _, err := planTestGroup(bin, tc.pattern, tc.mode, 10); err == nil || !strings.Contains(err.Error(), tc.message) {
			t.Errorf("planTestGroup(%q, %s) = %v, want %q", tc.pattern, tc.mode, err, tc.message)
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
