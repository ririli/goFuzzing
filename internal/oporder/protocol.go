package oporder

import (
	"encoding/json"
	"time"
)

const (
	InputEnv   = "GOPIE_OP_WAITS"
	ResultLine = "{OP_RESULT} "
	Covered    = "covered"
	Timeout    = "timeout"
	MaxWaitMS  = 1000
)

// Pair identifies an ordered pair of static operation sites in a test session.
type Pair struct {
	Pre  uint64 `json:"pre"`
	Next uint64 `json:"next"`
}

type Target struct {
	Pair
	WaitMS int `json:"wait_ms"`
}

func (t Target) Valid() bool {
	return t.Pre != 0 && t.Next != 0 && t.Pre != t.Next && t.WaitMS > 0 && t.WaitMS <= MaxWaitMS
}

func (t Target) Wait() time.Duration {
	return time.Duration(t.WaitMS) * time.Millisecond
}

func Encode(targets []Target) string {
	if len(targets) == 0 {
		return ""
	}
	data, _ := json.Marshal(targets)
	return string(data)
}

type Result struct {
	Target
	Status     string `json:"status"`
	WaitMicros int64  `json:"wait_us"`
}
