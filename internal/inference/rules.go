// Package inference defines the rule switches shared by the fuzzer and its test processes.
package inference

import (
	"fmt"
	"os"
	"strings"
	"sync"
)

const EnvDisabled = "GOPIE_DISABLE_INFERENCE"
const GortRulesLine = "[GORT_PAIR_RULES] "

type Rule uint8

const (
	GParent Rule = 1 << iota
	GChild
	GSibling
	GSiblingAll
	FCaller
	FCallee
)

var rules = [...]struct {
	name string
	rule Rule
}{
	{"g-parent", GParent},
	{"g-child", GChild},
	{"g-sibling", GSibling},
	{"g-sibling-all", GSiblingAll},
	{"f-caller", FCaller},
	{"f-callee", FCallee},
}

func (r Rule) String() string {
	for _, entry := range rules {
		if r == entry.rule {
			return entry.name
		}
	}
	return "unknown"
}

// Disabled is a set of disabled rules. Its zero value leaves all rules enabled.
type Disabled uint8

func (d Disabled) Has(rule Rule) bool {
	return d&Disabled(rule) != 0
}

func Parse(list string) (Disabled, error) {
	if list == "" {
		return 0, nil
	}
	var disabled Disabled
	for _, field := range strings.Split(list, ",") {
		name := strings.TrimSpace(field)
		var rule Rule
		for _, entry := range rules {
			if entry.name == name {
				rule = entry.rule
				break
			}
		}
		if rule == 0 {
			return 0, fmt.Errorf("unknown inference rule %q (allowed: %s)", name,
				Disabled(GParent|GChild|GSibling|GSiblingAll|FCaller|FCallee).String())
		}
		disabled |= Disabled(rule)
	}
	return disabled, nil
}

func (d Disabled) String() string {
	var names []string
	for _, entry := range rules {
		if d.Has(entry.rule) {
			names = append(names, entry.name)
		}
	}
	return strings.Join(names, ",")
}

// ProcessRules reads the executor's configuration once for the lifetime of a test process.
func ProcessRules() (Disabled, error) {
	return processRules()
}

var processRules = sync.OnceValues(func() (Disabled, error) {
	return Parse(os.Getenv(EnvDisabled))
})
