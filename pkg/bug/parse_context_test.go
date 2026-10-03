package bug

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

type oracleParserContext struct {
	context.Context
	cancel context.CancelFunc
	checks int
	limit  int
}

func (c *oracleParserContext) Err() error {
	c.checks++
	if c.limit > 0 && c.checks > c.limit {
		c.cancel()
	}
	return c.Context.Err()
}

func oracleContext(limit int) *oracleParserContext {
	ctx, cancel := context.WithCancel(context.Background())
	return &oracleParserContext{Context: ctx, cancel: cancel, limit: limit}
}

func TestParseContextEquivalent(t *testing.T) {
	for _, stream := range []string{
		raceReport,
		nilReceiverPanicReport,
		"panic: outer [recovered]\n\tpanic: inner [recovered]\n\tpanic: outer\napp.run()\n/work/app.go:10",
		"WARNING: DATA RACE\nframes unavailable\n==================",
		"panic: test timed out after 30s\nfatal error: concurrent map writes\napp.run()\n/work/app.go:10",
		"ordinary panic: text\n{TIMEOUT} {1, 2}",
	} {
		ctx, cancel := context.WithCancel(context.Background())
		got := ParseContext(ctx, stream, stream)
		cancel()
		want := Parse(stream, stream)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("context changed oracle parsing for %q: got %#v, want %#v", stream, got, want)
		}
	}
}

func TestParseContextAlreadyCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if events := ParseContext(ctx, raceReport, nilReceiverPanicReport); len(events) != 0 {
		t.Fatalf("canceled parser returned unfinished events: %#v", events)
	}
}

func TestRaceParserContextPreservesCompletedEvent(t *testing.T) {
	first := strings.Split(raceReport, "\n")
	counter := oracleContext(0)
	defer counter.cancel()
	want := parseRaceEventsContext(counter, first)
	ctx := oracleContext(counter.checks + 8)
	defer ctx.cancel()
	lines := append(first, strings.Split("WARNING: DATA RACE\n"+strings.Repeat("ordinary output\n", 10000), "\n")...)
	got := parseRaceEventsContext(ctx, lines)
	if !reflect.DeepEqual(got, want) || ctx.Context.Err() == nil {
		t.Fatalf("completed race lost or long scan did not cancel: got %#v, want %#v, err %v", got, want, ctx.Context.Err())
	}
}

func TestCrashParserContextPreservesCompletedEvent(t *testing.T) {
	first := strings.Split("panic: first\napp.first()\n/work/first.go:10\n--- FAIL: First", "\n")
	counter := oracleContext(0)
	defer counter.cancel()
	want := parseCrashEventsContext(counter, first)
	ctx := oracleContext(counter.checks + 8)
	defer ctx.cancel()
	lines := append(first, strings.Split("panic: second\n"+strings.Repeat("ordinary output\n", 10000), "\n")...)
	got := parseCrashEventsContext(ctx, lines)
	if !reflect.DeepEqual(got, want) || ctx.Context.Err() == nil {
		t.Fatalf("completed panic lost or long scan did not cancel: got %#v, want %#v, err %v", got, want, ctx.Context.Err())
	}
}

func TestCrashNestedScansObserveCancellation(t *testing.T) {
	lines := strings.Split(strings.Repeat("ordinary output\n", 10000), "\n")
	ctx := oracleContext(8)
	defer ctx.cancel()
	if end := crashReportEndContext(ctx, lines, 0, "failure"); end != 8 {
		t.Fatalf("crash report scan reached %d lines, want cancellation after 8", end)
	}
	ctx = oracleContext(8)
	defer ctx.cancel()
	if frame, ok := firstApplicationFrameContext(ctx, lines, 0, len(lines)); ok || frame != (stackFrame{}) || ctx.checks != 9 {
		t.Fatalf("application-frame scan failed to stop: frame=%#v ok=%v checks=%d", frame, ok, ctx.checks)
	}
}
