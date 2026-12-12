package aftergo

import (
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"
)

const (
	EntryInputEnv  = "InputEntry"
	EntryEdgeLine  = "[GORT_INSTANCE_EDGE] "
	EntryEventLine = "{ENTRY} "
)

// Path identifies an instance across executions of the same instrumented test.
// The encoded test root and each /site:sequence segment have unique spellings.
type Path string

func RootPath(name string) Path {
	if name == "" {
		return ""
	}
	return Path(base64.RawURLEncoding.EncodeToString([]byte(name)))
}

func (p Path) Child(site uint64, seq int) Path {
	if p == "" || site == 0 || seq < 1 {
		return ""
	}
	return p + "/" + Path(strconv.FormatUint(site, 10)) + ":" + Path(strconv.Itoa(seq))
}

func (p Path) Parent() Path {
	if i := strings.LastIndexByte(string(p), '/'); i >= 0 {
		return p[:i]
	}
	return ""
}

func (p Path) Site() uint64 {
	i := strings.LastIndexByte(string(p), '/')
	if i < 0 {
		return 0
	}
	site, _, _ := strings.Cut(string(p[i+1:]), ":")
	id, _ := strconv.ParseUint(site, 10, 64)
	return id
}

func (p Path) Seq() int {
	i := strings.LastIndexByte(string(p), ':')
	if i < 0 {
		return 0
	}
	seq, _ := strconv.Atoi(string(p[i+1:]))
	return seq
}

// BranchTo returns the direct child on the path from p to its descendant.
func (p Path) BranchTo(descendant Path) Path {
	if !p.AncestorOf(descendant) {
		return ""
	}
	if i := strings.IndexByte(string(descendant[len(p)+1:]), '/'); i >= 0 {
		return descendant[:len(p)+1+i]
	}
	return descendant
}

func (p Path) Valid() bool {
	parts := strings.SplitSeq(string(p), "/")
	root := true
	for part := range parts {
		if root {
			name, err := base64.RawURLEncoding.DecodeString(part)
			if err != nil || len(name) == 0 || RootPath(string(name)) != Path(part) {
				return false
			}
			root = false
			continue
		}
		site, seq, ok := strings.Cut(part, ":")
		id, idErr := strconv.ParseUint(site, 10, 64)
		n, seqErr := strconv.Atoi(seq)
		if !ok || idErr != nil || seqErr != nil || id == 0 || n < 1 ||
			strconv.FormatUint(id, 10) != site || strconv.Itoa(n) != seq {
			return false
		}
	}
	return !root
}

func (p Path) AncestorOf(other Path) bool {
	return p != "" && strings.HasPrefix(string(other), string(p)+"/")
}

type EntryEdge struct {
	Parent int    `json:"parent_instance"`
	Child  int    `json:"child_instance"`
	Site   uint64 `json:"site"`
	Seq    int    `json:"seq"`
	Path   Path   `json:"path"`
}

type EntryTarget struct {
	Left  Path `json:"left"`
	Right Path `json:"right"`
}

func NewEntryTarget(left, right Path) EntryTarget {
	if right < left {
		left, right = right, left
	}
	return EntryTarget{Left: left, Right: right}
}

func (t EntryTarget) Valid() bool {
	return t.Left != t.Right && t.Left.Parent() != "" && t.Right.Parent() != "" &&
		t.Left.Valid() && t.Right.Valid()
}

func (t EntryTarget) AncestorPair() bool {
	return t.Left.AncestorOf(t.Right) || t.Right.AncestorOf(t.Left)
}

func (t EntryTarget) String() string {
	data, _ := json.Marshal(t)
	return string(data)
}

type EntryEvent struct {
	Target        EntryTarget `json:"target"`
	Status        string      `json:"status"`
	LeftInstance  int         `json:"left_instance,omitempty"`
	RightInstance int         `json:"right_instance,omitempty"`
	WaitMicros    int64       `json:"wait_us,omitempty"`
}
