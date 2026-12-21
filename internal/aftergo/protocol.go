package aftergo

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
)

const (
	TraceEnv       = "GOPIE_AFTERGO_TRACE"
	BatchEnv       = "GOPIE_INSTANCE_PAIRS"
	BatchFileEnv   = "GOPIE_INSTANCE_PAIRS_FILE"
	InputEnv       = "InputSpawn"
	TraceLine      = "[AFTERGO_TRACE] "
	TraceReadyLine = "[GOPIE_INSTANCE_TRACE_READY]"
	EventLine      = "{AFTERGO} "
)

// Batch carries the path-selected targets in one scheduling execution.
type Batch struct {
	Entries     []EntryTarget `json:"entries,omitempty"`
	Spawns      []Target      `json:"spawns,omitempty"`
	Global      bool          `json:"global,omitempty"`
	EntryWaitMS []int         `json:"entry_wait_ms,omitempty"`
	SpawnWaitMS []int         `json:"spawn_wait_ms,omitempty"`
}

const MaxTargetWaitMS = 2000

func TargetWait(waits []int, index int) time.Duration {
	if index >= 0 && index < len(waits) && waits[index] > 0 && waits[index] <= MaxTargetWaitMS {
		return time.Duration(waits[index]) * time.Millisecond
	}
	return 0
}

func (b Batch) Empty() bool {
	return len(b.Entries) == 0 && len(b.Spawns) == 0
}

func (b Batch) String() string {
	data, _ := json.Marshal(b)
	return string(data)
}

// Trace contains one parent's confirmed launches in order. Only the prefix
// through the last AfterGo reached by this parent is reported.
type Trace struct {
	Owner    uint64   `json:"owner"`
	Instance int      `json:"instance"`
	Path     Path     `json:"path,omitempty"`
	Sites    []uint64 `json:"sites"`
}

// Target pairs an AfterGo hook with a goroutine entry. Legacy
// inputs without EntryPath select a direct child by site and sequence.
type Target struct {
	Owner     uint64 `json:"owner"`
	OwnerPath Path   `json:"owner_path,omitempty"`
	ChildSite uint64 `json:"child_site,omitempty"`
	ChildSeq  int    `json:"child_seq,omitempty"`
	AfterSite uint64 `json:"after_site"`
	AfterSeq  int    `json:"after_seq"`
	EntryPath Path   `json:"entry_path,omitempty"`
}

func (t Target) Valid() bool {
	if t.AfterSite == 0 || t.AfterSeq < 1 ||
		t.OwnerPath != "" && (!t.OwnerPath.Valid() || t.OwnerPath.Site() != t.Owner) {
		return false
	}
	if t.EntryPath == "" {
		return t.ChildSite != 0 && t.ChildSeq > 0 && t.ChildSeq < t.AfterSeq
	}
	branch := t.OwnerPath.BranchTo(t.EntryPath)
	return t.ChildSite == 0 && t.ChildSeq == 0 && branch != "" && t.EntryPath.Valid() &&
		t.EntryPath != t.OwnerPath.Child(t.AfterSite, t.AfterSeq) &&
		(branch.Seq() < t.AfterSeq || branch.Seq() == t.AfterSeq && branch.Site() == t.AfterSite)
}

func (t Target) ValidGlobal() bool {
	if t.AfterSite == 0 || t.AfterSeq < 1 || !t.OwnerPath.Valid() || t.OwnerPath.Site() != t.Owner ||
		!t.EntryPath.Valid() || t.EntryPath.Site() == 0 || t.ChildSite != 0 || t.ChildSeq != 0 ||
		t.EntryPath == t.OwnerPath || t.EntryPath.AncestorOf(t.OwnerPath) {
		return false
	}
	if branch := t.OwnerPath.BranchTo(t.EntryPath); branch != "" {
		return t.EntryPath != t.OwnerPath.Child(t.AfterSite, t.AfterSeq) &&
			(branch.Seq() < t.AfterSeq || branch.Seq() == t.AfterSeq && branch.Site() == t.AfterSite)
	}
	return true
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
	Target        Target `json:"target"`
	Instance      int    `json:"instance"`
	EntryInstance int    `json:"entry_instance,omitempty"`
	Status        string `json:"status"`
	WaitMicros    int64  `json:"wait_us,omitempty"`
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
