package fuzzer

import (
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"toolkit/pkg/bug"
	"toolkit/pkg/testgroup"
)

func testArgs(entry string) []string {
	return []string{"-test.v", "-test.run", "^" + regexp.QuoteMeta(entry) + "$"}
}

func CheckTestGroup(bin, entry, members string, mode GranularityMode, timeout, repeat int) error {
	e := Executor{}
	out := e.Run(Input{cmd: bin, args: testArgs(entry), timeout: timeout, groupMembers: members, groupCheck: true, groupRepeat: repeat})
	if out.Err != nil {
		return fmt.Errorf("test group check failed for %s: %w\n%s%s", bin, out.Err, out.O, out.Trace)
	}
	for _, line := range strings.Split(out.O, "\n") {
		if actual, ok := strings.CutPrefix(strings.TrimSpace(line), testgroup.ReadyPrefix); ok {
			actual, supportsReplay := strings.CutSuffix(actual, testgroup.RepeatReadySuffix)
			if actual != string(mode) {
				return fmt.Errorf("test group in %s was built for %s, requested %s", bin, actual, mode)
			}
			if repeat > 1 && !supportsReplay {
				return fmt.Errorf("%s does not support --test-repeat; rebuild the test binary with the current toolkit", bin)
			}
			return nil
		}
	}
	return fmt.Errorf("test group check for %s did not run %s", bin, entry)
}

func groupResult(output string) (status string, members string) {
	for _, line := range strings.Split(output, "\n") {
		raw, ok := strings.CutPrefix(strings.TrimSpace(line), testgroup.DonePrefix)
		if !ok {
			continue
		}
		var results []testgroup.MemberResult
		if json.Unmarshal([]byte(raw), &results) != nil || len(results) == 0 {
			break
		}
		return memberStatus(results), raw
	}
	return "incomplete", ""
}

func memberStatus(results []testgroup.MemberResult) string {
	status := "all_skipped"
	for _, result := range results {
		switch result.Status {
		case "pass":
			if status == "all_skipped" {
				status = "complete"
			}
		case "fail":
			status = "test_failed"
		case "skip":
		default:
			return "incomplete"
		}
	}
	return status
}

func replayAborted(err error) bool {
	if err == nil {
		return false
	}
	var exit *exec.ExitError
	// testing.M.Run returns 1 for test failures and race reports. An unhandled
	// panic or an external kill aborts the sequence instead.
	return !errors.As(err, &exit) || exit.ExitCode() != 1
}

func groupReplayResult(output, members string, repeat int, aborted bool) (string, string, bug.ReplayProgress) {
	progress := bug.ReplayProgress{Requested: repeat}
	var expected []string
	if json.Unmarshal([]byte(members), &expected) != nil || len(expected) == 0 {
		return "incomplete", "[]", progress
	}
	rounds := make([]testgroup.RoundResult, 0)
	status := "all_skipped"
	valid := true
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		if raw, ok := strings.CutPrefix(line, testgroup.RoundStartPrefix); ok {
			round, err := strconv.Atoi(raw)
			if err != nil || round != progress.Started+1 || progress.Started != progress.Completed || round > repeat {
				valid = false
				break
			}
			progress.Started = round
			continue
		}
		raw, ok := strings.CutPrefix(line, testgroup.RoundDonePrefix)
		if !ok {
			continue
		}
		var result testgroup.RoundResult
		if json.Unmarshal([]byte(raw), &result) != nil || result.Round != progress.Started ||
			result.Round != progress.Completed+1 || len(result.Members) != len(expected) {
			valid = false
			break
		}
		for i, member := range result.Members {
			valid = valid && member.Name == expected[i]
		}
		rounds = append(rounds, result)
		current := memberStatus(result.Members)
		if !valid || current == "incomplete" {
			valid = false
			break
		}
		progress.Completed++
		if current == "test_failed" || current == "complete" && status == "all_skipped" {
			status = current
		}
	}
	// testing can run parent cleanup while unwinding a panic. The last
	// snapshot is provisional when the process aborts during that round.
	if aborted && progress.Completed > 0 && progress.Completed == progress.Started {
		progress.Completed--
	}
	if !valid || aborted || progress.Completed != repeat {
		status = "incomplete"
	}
	encoded, _ := json.Marshal(rounds)
	return status, string(encoded), progress
}
