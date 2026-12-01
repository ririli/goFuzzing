package aftergo

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

const (
	TraceEnv  = "GOPIE_AFTERGO_TRACE"
	InputEnv  = "InputSpawn"
	TraceLine = "[AFTERGO_TRACE] "
	EventLine = "{AFTERGO} "
)

// Trace contains one parent's confirmed launches in order. Only the prefix
// through the last AfterGo reached by this parent is reported.
type Trace struct {
	Owner    uint64   `json:"owner"`
	Instance int      `json:"instance"`
	Path     Path     `json:"path,omitempty"`
	Sites    []uint64 `json:"sites"`
}

// Target selects two ordered occurrences within one dynamic parent. Sequence
// numbers are one-based within that parent's instrumented launches.
type Target struct {
	Owner     uint64 `json:"owner"`
	OwnerPath Path   `json:"owner_path,omitempty"`
	ChildSite uint64 `json:"child_site"`
	ChildSeq  int    `json:"child_seq"`
	AfterSite uint64 `json:"after_site"`
	AfterSeq  int    `json:"after_seq"`
}

func (t Target) Valid() bool {
	return t.ChildSite != 0 && t.AfterSite != 0 && t.ChildSeq > 0 &&
		(t.OwnerPath == "" || t.OwnerPath.Valid() && t.OwnerPath.Site() == t.Owner) &&
		(t.ChildSeq < t.AfterSeq || (t.ChildSeq == t.AfterSeq && t.ChildSite == t.AfterSite))
}

func (t Target) String() string {
	data, _ := json.Marshal(t)
	return string(data)
}

const (
	Covered     = "covered"
	Timeout     = "timeout"
	Unmatched   = "unmatched"
	Interrupted = "interrupted"
)

type Event struct {
	Target   Target `json:"target"`
	Instance int    `json:"instance"`
	Status   string `json:"status"`
}

func Write(w io.Writer, prefix string, value any) {
	data, err := json.Marshal(value)
	if err == nil {
		fmt.Fprintf(w, "%s%s\n", prefix, data)
	}
}

func ReadLines[T any](ctx context.Context, content, prefix string, visit func(T)) {
	for line := range strings.SplitSeq(content, "\n") {
		if ctx.Err() != nil {
			return
		}
		if payload, ok := strings.CutPrefix(line, prefix); ok {
			var value T
			if json.Unmarshal([]byte(payload), &value) == nil {
				visit(value)
			}
		}
	}
}
