package fuzzer

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"toolkit/pkg/testgroup"
)

func testArgs(entry string) []string {
	return []string{"-test.v", "-test.run", "^" + regexp.QuoteMeta(entry) + "$"}
}

func CheckTestGroup(bin, entry, members string, mode GranularityMode, timeout int) error {
	e := Executor{}
	out := e.Run(Input{cmd: bin, args: testArgs(entry), timeout: timeout, groupMembers: members, groupCheck: true})
	if out.Err != nil {
		return fmt.Errorf("test group check failed for %s: %w\n%s%s", bin, out.Err, out.O, out.Trace)
	}
	for _, line := range strings.Split(out.O, "\n") {
		if actual, ok := strings.CutPrefix(strings.TrimSpace(line), testgroup.ReadyPrefix); ok {
			if actual != string(mode) {
				return fmt.Errorf("test group in %s was built for %s, requested %s", bin, actual, mode)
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
		status = "all_skipped"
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
				return "incomplete", raw
			}
		}
		return status, raw
	}
	return "incomplete", ""
}
