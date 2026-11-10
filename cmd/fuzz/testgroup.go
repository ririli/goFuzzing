package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
	"toolkit/cmd"
	"toolkit/pkg/fuzzer"
	"toolkit/pkg/testgroup"
)

func planTestGroup(bin, pattern string, mode fuzzer.GranularityMode, timeout, repeat int) (tasks []string, entry, members string, err error) {
	if !cmd.IsExecutable(bin) {
		return nil, "", "", fmt.Errorf("--test-group requires --path to point to a single executable test binary: %s", bin)
	}
	if pattern == "" {
		return nil, "", "", fmt.Errorf("--test-group requires a nonempty regular expression")
	}
	selector, err := regexp.Compile(pattern)
	if err != nil {
		return nil, "", "", fmt.Errorf("invalid --test-group: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
	defer cancel()
	list := exec.CommandContext(ctx, bin, "-test.list", `^Test(.*_1|GoPieGroup_[0-9a-f]+)$`)
	list.WaitDelay = time.Second
	list.Env = append(os.Environ(), testgroup.EnvMembers+"=", testgroup.EnvCheck+"=", testgroup.EnvRepeat+"=")
	output, err := list.CombinedOutput()
	if err != nil {
		return nil, "", "", fmt.Errorf("discover tests in %s: %w\n%s", bin, err, output)
	}
	var entries, selected []string
	for _, line := range strings.Split(string(output), "\n") {
		name := strings.TrimSpace(line)
		if strings.HasPrefix(name, testgroup.EntryPrefix) && !strings.HasSuffix(name, "_1") {
			entries = append(entries, name)
		} else if original, ok := strings.CutSuffix(name, "_1"); ok && strings.HasPrefix(original, "Test") && !strings.ContainsAny(name, " \t") {
			if selector.MatchString(original) {
				selected = append(selected, original)
			} else {
				tasks = append(tasks, name)
			}
		}
	}
	if len(selected) < 2 {
		return nil, "", "", fmt.Errorf("--test-group %q matched %d tests in %s; at least two are required", pattern, len(selected), bin)
	}
	if len(entries) == 0 {
		return nil, "", "", fmt.Errorf("%s has no GoPie group entry; instrument a fresh source copy and rebuild it", bin)
	}
	slices.Sort(entries)
	entry = entries[0]
	encoded, err := json.Marshal(selected)
	if err != nil {
		return nil, "", "", err
	}
	members = string(encoded)
	if err := fuzzer.CheckTestGroup(bin, entry, members, mode, timeout, repeat); err != nil {
		return nil, "", "", err
	}
	return append([]string{entry}, tasks...), entry, members, nil
}
