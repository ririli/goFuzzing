package bug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const raceMarker = "WARNING: DATA RACE"

var (
	accessHeaderRE = regexp.MustCompile(`(?i)^(?:Previous )?(Read|Write) at .+ by goroutine [0-9]+:$`)
	fileLineRE     = regexp.MustCompile(`^(.+\.go):([0-9]+)(?:\s+\+0x[0-9a-fA-F]+)?$`)
	hexValueRE     = regexp.MustCompile(`0x[0-9a-fA-F]+`)
	goroutineIDRE  = regexp.MustCompile(`(?i)goroutine\s+[0-9]+`)
	createdByGIDRE = regexp.MustCompile(`(?i)\s+in\s+goroutine\s+[0-9]+$`)
	recoveredRE    = regexp.MustCompile(`(?i)\s*\[\s*recovered(?:\s*,\s*repanicked)?\s*\]\s*$`)
	spaceRE        = regexp.MustCompile(`\s+`)
	boundsExprRE   = regexp.MustCompile(`\[[^]]*\]`)
	boundsSizeRE   = regexp.MustCompile(`(?i)(\b(?:length|capacity)\s+)-?[0-9]+`)
)

type stackFrame struct {
	function string
	file     string
	line     string
}

func (f stackFrame) String() string {
	location := filepath.Base(strings.ReplaceAll(f.file, `\`, "/")) + ":" + f.line
	if f.function == "" {
		return location
	}
	return f.function + "@" + location
}

type raceAccess struct {
	kind  string
	frame stackFrame
}

func (a raceAccess) String() string {
	return strings.ToLower(a.kind) + " " + a.frame.String()
}

// Parse 从一次执行中提取并去重运行时预言机事件。
// 两个输出流都会被检查，因为 Go 可能根据二进制文件的启动方式，
// 将测试输出和诊断信息写入不同的描述符（stderr/stdout）。
func Parse(stdout, stderr string) []Event {
	return ParseContext(context.Background(), stdout, stderr)
}

// ParseContext 与 Parse 使用相同的分类、签名与去重规则。
// 取消只中断尚未完成的报告扫描，已经完整解析的事件仍被保留。
func ParseContext(ctx context.Context, stdout, stderr string) []Event {
	seen := make(map[string]struct{})
	var events []Event
	for _, stream := range []string{stdout, stderr} {
		if ctx.Err() != nil {
			break
		}
		for _, event := range parseStreamContext(ctx, stream) {
			key := string(event.Kind) + "\x00" + event.Signature
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			events = append(events, event)
		}
	}
	return events
}

func parseStream(stream string) []Event {
	return parseStreamContext(context.Background(), stream)
}

func parseStreamContext(ctx context.Context, stream string) []Event {
	if ctx.Err() != nil {
		return nil
	}
	stream = normalizeNewlines(stream)
	if ctx.Err() != nil {
		return nil
	}
	lines := strings.Split(stream, "\n")
	var events []Event
	events = append(events, parseRaceEventsContext(ctx, lines)...)
	events = append(events, parseCrashEventsContext(ctx, lines)...)
	return events
}

func parseRaceEvents(lines []string) []Event {
	return parseRaceEventsContext(context.Background(), lines)
}

func parseRaceEventsContext(ctx context.Context, lines []string) []Event {
	var events []Event
	for i := 0; i < len(lines); i++ {
		if ctx.Err() != nil {
			return events
		}
		if strings.TrimSpace(lines[i]) != raceMarker {
			continue
		}

		end := len(lines)
		for j := i + 1; j < len(lines); j++ {
			if ctx.Err() != nil {
				return events
			}
			trimmed := strings.TrimSpace(lines[j])
			if trimmed == raceMarker {
				end = j
				break
			}
			if trimmed == "==================" {
				end = j + 1
				break
			}
		}
		block := lines[i:end]
		event := newRaceEventContext(ctx, block)
		if ctx.Err() != nil {
			return events
		}
		events = append(events, event)
		i = end - 1
	}
	return events
}

func newRaceEvent(block []string) Event {
	return newRaceEventContext(context.Background(), block)
}

func newRaceEventContext(ctx context.Context, block []string) Event {
	accesses := parseRaceAccessesContext(ctx, block)
	if ctx.Err() != nil {
		return Event{}
	}
	report := strings.TrimSpace(strings.Join(block, "\n"))
	if ctx.Err() != nil {
		return Event{}
	}
	if len(accesses) >= 2 {
		items := []string{accesses[0].String(), accesses[1].String()}
		sort.Strings(items)
		message := strings.Join(items, " <-> ")
		return Event{
			Kind:      KindDataRace,
			Signature: signature(string(KindDataRace) + "\n" + message),
			Message:   message,
			Report:    report,
		}
	}

	normalized := normalizeDynamicTextContext(ctx, report)
	if ctx.Err() != nil {
		return Event{}
	}
	return Event{
		Kind:      KindDataRace,
		Signature: signature(string(KindDataRace) + "\n" + normalized),
		Message:   "data race (access frames unavailable)",
		Report:    report,
	}
}

func parseRaceAccesses(block []string) []raceAccess {
	return parseRaceAccessesContext(context.Background(), block)
}

func parseRaceAccessesContext(ctx context.Context, block []string) []raceAccess {
	var accesses []raceAccess
	for i := 0; i < len(block); i++ {
		if ctx.Err() != nil {
			return accesses
		}
		match := accessHeaderRE.FindStringSubmatch(strings.TrimSpace(block[i]))
		if match == nil {
			continue
		}

		end := len(block)
		for j := i + 1; j < len(block); j++ {
			if ctx.Err() != nil {
				return accesses
			}
			trimmed := strings.TrimSpace(block[j])
			if accessHeaderRE.MatchString(trimmed) || strings.HasPrefix(trimmed, "Goroutine ") || trimmed == "==================" {
				end = j
				break
			}
		}
		if frame, ok := firstApplicationFrameContext(ctx, block, i+1, end); ok {
			accesses = append(accesses, raceAccess{kind: match[1], frame: frame})
		}
		i = end - 1
		if len(accesses) == 2 {
			break
		}
	}
	return accesses
}

func parseCrashEvents(lines []string) []Event {
	return parseCrashEventsContext(context.Background(), lines)
}

func parseCrashEventsContext(ctx context.Context, lines []string) []Event {
	type candidate struct {
		event    Event
		identity string
		hasFrame bool
	}

	var candidates []candidate
	framedIdentities := make(map[string]struct{})
	for i, line := range lines {
		if ctx.Err() != nil {
			break
		}
		headerKind, message, ok := parseCrashHeader(line)
		if !ok {
			continue
		}
		kind := classifyCrash(headerKind, message)
		reportEnd := crashReportEndContext(ctx, lines, i+1, message)
		if ctx.Err() != nil {
			break
		}
		// A nil receiver alone cannot distinguish a race from a test dependency.
		frame, hasFrame := firstCrashApplicationFrameContext(ctx, lines, i+1, message)
		if ctx.Err() != nil {
			break
		}
		key := string(kind) + "\n" + message
		if hasFrame {
			key += "\n" + frame.String()
		}
		sig := signature(key)
		identity := string(kind) + "\x00" + message

		report := strings.TrimSpace(strings.Join(lines[i:reportEnd], "\n"))
		if ctx.Err() != nil {
			break
		}
		if hasFrame {
			framedIdentities[identity] = struct{}{}
		}
		candidates = append(candidates, candidate{
			event: Event{
				Kind:      kind,
				Signature: sig,
				Message:   message,
				Report:    report,
			},
			identity: identity,
			hasFrame: hasFrame,
		})
	}

	// 只整理已经完成的候选；不再扫描输出，避免取消丢失已有报告。
	seen := make(map[string]struct{})
	events := make([]Event, 0, len(candidates))
	for _, candidate := range candidates {
		if !candidate.hasFrame {
			if _, ok := framedIdentities[candidate.identity]; ok {
				continue
			}
		}
		key := string(candidate.event.Kind) + "\x00" + candidate.event.Signature
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		events = append(events, candidate.event)
	}
	return events
}

func parseCrashHeader(line string) (Kind, string, bool) {
	line = strings.TrimSpace(line)
	lower := strings.ToLower(line)
	var kind Kind
	var message string
	switch {
	case strings.HasPrefix(lower, "panic:"):
		kind = KindPanic
		message = strings.TrimSpace(line[len("panic:"):])
	case strings.HasPrefix(lower, "fatal error:"):
		kind = KindFatal
		message = strings.TrimSpace(line[len("fatal error:"):])
	default:
		return "", "", false
	}
	message = normalizeCrashMessage(message)
	if message == "" {
		message = "<empty>"
	}
	return kind, message, true
}

func normalizeCrashMessage(message string) string {
	message = recoveredRE.ReplaceAllString(strings.TrimSpace(message), "")
	message = hexValueRE.ReplaceAllString(message, "0x?")
	message = goroutineIDRE.ReplaceAllString(message, "goroutine ?")
	message = strings.ToLower(spaceRE.ReplaceAllString(message, " "))
	if strings.HasPrefix(message, "test timed out after ") {
		return "test timed out"
	}
	if strings.HasPrefix(message, "runtime error: index out of range") ||
		strings.HasPrefix(message, "runtime error: slice bounds out of range") {
		message = boundsExprRE.ReplaceAllString(message, "[?]")
		return boundsSizeRE.ReplaceAllString(message, "${1}?")
	}
	return message
}

func classifyCrash(headerKind Kind, message string) Kind {
	if strings.HasPrefix(message, "test timed out") || message == "all goroutines are asleep - deadlock!" {
		return KindHangCandidate
	}
	return headerKind
}

func firstCrashApplicationFrame(lines []string, start int, message string) (stackFrame, bool) {
	return firstCrashApplicationFrameContext(context.Background(), lines, start, message)
}

func firstCrashApplicationFrameContext(ctx context.Context, lines []string, start int, message string) (stackFrame, bool) {
	end := crashReportEndContext(ctx, lines, start, message)
	return firstApplicationFrameContext(ctx, lines, start, end)
}

func crashReportEnd(lines []string, start int, message string) int {
	return crashReportEndContext(context.Background(), lines, start, message)
}

func crashReportEndContext(ctx context.Context, lines []string, start int, message string) int {
	for i := start; i < len(lines); i++ {
		if ctx.Err() != nil {
			return i
		}
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == raceMarker || trimmed == "==================" || strings.HasPrefix(trimmed, "FAIL\t") || strings.HasPrefix(trimmed, "--- FAIL:") || strings.HasPrefix(trimmed, "----------------------------------------") {
			return i
		}
		_, nextMessage, ok := parseCrashHeader(lines[i])
		if ok && nextMessage != message {
			return i
		}
	}
	return len(lines)
}

func firstApplicationFrame(lines []string, start, end int) (stackFrame, bool) {
	return firstApplicationFrameContext(context.Background(), lines, start, end)
}

func firstApplicationFrameContext(ctx context.Context, lines []string, start, end int) (stackFrame, bool) {
	var previous string
	for i := start; i < end; i++ {
		if ctx.Err() != nil {
			return stackFrame{}, false
		}
		trimmed := strings.TrimSpace(lines[i])
		match := fileLineRE.FindStringSubmatch(trimmed)
		if match == nil {
			if trimmed != "" {
				previous = trimmed
			}
			continue
		}

		frame := stackFrame{
			function: normalizeFunction(previous),
			file:     strings.ReplaceAll(match[1], `\`, "/"),
			line:     match[2],
		}
		if isApplicationFrame(frame) {
			return frame, true
		}
		previous = ""
	}
	return stackFrame{}, false
}

func normalizeFunction(function string) string {
	function = strings.TrimSpace(strings.TrimPrefix(function, "created by "))
	function = createdByGIDRE.ReplaceAllString(function, "")
	function = hexValueRE.ReplaceAllString(function, "0x?")
	if idx := strings.LastIndex(function, "("); idx > strings.LastIndex(function, ".") {
		function = function[:idx]
	}
	return strings.TrimSpace(function)
}

func isApplicationFrame(frame stackFrame) bool {
	function := frame.function
	file := strings.ToLower(strings.ReplaceAll(frame.file, `\`, "/"))
	excludedFunctions := []string{
		"internal/runtime/",
		"runtime.",
		"runtime/",
		"testing.",
		"testing/",
		"reflect.",
		"reflect/",
		"sync.",
		"sync/",
		"toolkit/pkg/goroutine.",
		"toolkit/pkg/operation.",
		"toolkit/pkg/function.",
		"toolkit/pkg/inst.",
	}
	for _, prefix := range excludedFunctions {
		if strings.HasPrefix(function, prefix) {
			return false
		}
	}
	excludedPaths := []string{
		"/src/internal/runtime/",
		"/src/runtime/",
		"/src/testing/",
		"/src/reflect/",
		"/src/sync/",
		"/toolkit/pkg/goroutine/",
		"/toolkit/pkg/operation/",
		"/toolkit/pkg/function/",
		"/toolkit/pkg/inst/",
	}
	for _, fragment := range excludedPaths {
		if strings.Contains(file, fragment) {
			return false
		}
	}
	return true
}

func normalizeDynamicText(text string) string {
	return normalizeDynamicTextContext(context.Background(), text)
}

func normalizeDynamicTextContext(ctx context.Context, text string) string {
	if ctx.Err() != nil {
		return ""
	}
	text = normalizeNewlines(text)
	if ctx.Err() != nil {
		return ""
	}
	text = hexValueRE.ReplaceAllString(text, "0x?")
	if ctx.Err() != nil {
		return ""
	}
	text = goroutineIDRE.ReplaceAllString(text, "goroutine ?")
	lines := strings.Split(text, "\n")
	for i := range lines {
		if ctx.Err() != nil {
			return ""
		}
		lines[i] = strings.TrimSpace(spaceRE.ReplaceAllString(lines[i], " "))
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func normalizeNewlines(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
}

func signature(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
