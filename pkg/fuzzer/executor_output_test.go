package fuzzer

import (
	"os"
	"strings"
	"testing"
)

func TestExecutorOutputHelper(t *testing.T) {
	if os.Getenv("GOPIE_OUTPUT_TEST_HELPER") != "1" {
		return
	}
	_, _ = os.Stdout.WriteString(strings.Repeat("o", 2<<20) + "\nstdout-end\n")
	_, _ = os.Stderr.WriteString(strings.Repeat("e", 2<<20) + "\nstderr-end\n")
}

func TestExecutorRetainsOutputLargerThanPoolLimit(t *testing.T) {
	t.Setenv("GOPIE_OUTPUT_TEST_HELPER", "1")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		out := (&Executor{}).Run(Input{cmd: executable, args: []string{"-test.run", "^TestExecutorOutputHelper$"}, timeout: 10})
		if out.Err != nil {
			t.Fatal(out.Err)
		}
		if !strings.HasPrefix(out.O, strings.Repeat("o", 2<<20)+"\nstdout-end\n") || out.Trace != strings.Repeat("e", 2<<20)+"\nstderr-end\n" {
			t.Fatal("output was truncated or changed by buffer recycling")
		}
	}
}
