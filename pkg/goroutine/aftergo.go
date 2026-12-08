package goroutine

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"toolkit/internal/aftergo"
)

var activeSpawnRun atomic.Pointer[spawnRun]

type spawnRun struct {
	parents sync.Map // runtime goroutine ID -> *spawnParent
	trace   bool
	target  aftergo.Target
	bound   atomic.Int64
	childID atomic.Int64
	gate    *barrierGate
	timeout time.Duration
	entry   *entryControl
	edgesMu sync.Mutex
	edges   []aftergo.EntryEdge
}

type spawnParent struct {
	instance int
	gid      uint64
	path     aftergo.Path
	next     int // only the parent goroutine increments its sequence
	mu       sync.Mutex
	sites    []uint64
}

// Spawn identifies one launch to the hooks on both sides of a go statement.
type Spawn struct {
	run    *spawnRun
	parent *spawnParent
	site   uint64
	seq    int
	child  bool
	path   aftergo.Path
}

func parseSpawnInput() {
	raw := os.Getenv(aftergo.InputEnv)
	entry := os.Getenv(aftergo.EntryInputEnv)
	trace := os.Getenv(aftergo.TraceEnv) == "1"
	if raw == "" && entry == "" && !trace {
		return
	}
	run := &spawnRun{trace: trace, timeout: cfg.BarrierTimeout}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &run.target); err != nil || !run.target.Valid() {
			fmt.Fprintln(os.Stderr, "[GOPIE] invalid InputSpawn")
		} else {
			run.gate = &barrierGate{release: make(chan struct{})}
		}
	}
	if entry != "" {
		var target aftergo.EntryTarget
		if err := json.Unmarshal([]byte(entry), &target); err != nil || !target.Valid() || raw != "" {
			fmt.Fprintln(os.Stderr, "[GOPIE] invalid InputEntry")
		} else {
			run.entry = &entryControl{target: target, gate: barrierGate{release: make(chan struct{})}}
		}
	}
	activeSpawnRun.CompareAndSwap(nil, run)
}

// BindSpawnRoot registers a testing goroutine that was not created by a go hook.
// The test name includes the member name for grouped tests.
func BindSpawnRoot(name string) {
	run := activeSpawnRun.Load()
	if run == nil || name == "" {
		return
	}
	instance := getCurrentGoroutineID()
	if instance <= 0 {
		return
	}
	run.parents.LoadOrStore(instance, &spawnParent{instance: instance, path: aftergo.RootPath(name)})
}

// PrepareSpawn runs after the user's call operands have been evaluated.
func PrepareSpawn(site uint64) Spawn {
	run := activeSpawnRun.Load()
	if run == nil {
		return Spawn{}
	}
	return run.prepare(site, getCurrentGoroutineID())
}

func (run *spawnRun) prepare(site uint64, instance int) Spawn {
	if instance <= 0 {
		return Spawn{}
	}
	value, ok := run.parents.Load(instance)
	if !ok {
		parent := &spawnParent{instance: instance}
		if gid, ok := gidMap.Load(instance); ok {
			parent.gid = gid.(uint64)
		}
		value, _ = run.parents.LoadOrStore(instance, parent)
	}
	parent := value.(*spawnParent)
	parent.next++
	launch := Spawn{run: run, parent: parent, site: site, seq: parent.next, path: parent.path.Child(site, parent.next)}
	if run.gate != nil && run.target.EntryPath == "" && parent.gid == run.target.Owner &&
		(run.target.OwnerPath == "" || parent.path == run.target.OwnerPath) &&
		site == run.target.ChildSite && launch.seq == run.target.ChildSeq {
		launch.child = run.bound.CompareAndSwap(0, int64(instance))
	}
	return launch
}

// ChildSpawnEntry is the first hook in the new goroutine.
func ChildSpawnEntry(launch Spawn) {
	if launch.path != "" {
		launch.run.enterChild(launch, getCurrentGoroutineID())
	}
	if launch.child {
		launch.run.arrive(1, launch.parent.instance)
	}
}

func (run *spawnRun) enterChild(launch Spawn, instance int) {
	if instance <= 0 {
		return
	}
	parent := &spawnParent{instance: instance, gid: launch.site, path: launch.path}
	if _, loaded := run.parents.LoadOrStore(instance, parent); loaded {
		return
	}
	if run.trace {
		run.edgesMu.Lock()
		run.edges = append(run.edges, aftergo.EntryEdge{
			Parent: launch.parent.instance, Child: instance, Site: launch.site, Seq: launch.seq, Path: launch.path,
		})
		run.edgesMu.Unlock()
	}
	if run.entry != nil {
		run.entry.arrive(launch.path, instance, run.timeout)
	}
	if run.gate != nil && launch.path == run.target.EntryPath && run.childID.CompareAndSwap(0, int64(instance)) {
		run.arrive(1, instance)
	}
}

// AfterGo confirms creation in the parent's own sequence and then schedules it.
func AfterGo(launch Spawn) {
	if launch.run == nil {
		return
	}
	run, parent := launch.run, launch.parent
	if run.trace {
		parent.mu.Lock()
		parent.sites = append(parent.sites, launch.site)
		parent.mu.Unlock()
	}
	if run.gate == nil || launch.site != run.target.AfterSite || launch.seq != run.target.AfterSeq {
		return
	}
	if run.target.EntryPath != "" {
		if parent.path == run.target.OwnerPath && run.bound.CompareAndSwap(0, int64(parent.instance)) {
			run.arrive(2, parent.instance)
		}
	} else if run.bound.Load() == int64(parent.instance) {
		run.arrive(2, parent.instance)
	}
}

func (run *spawnRun) arrive(side int32, instance int) {
	event := aftergo.Event{Target: run.target}
	switch run.gate.arrive(side, run.timeout) {
	case gateCovered:
		event.Status = aftergo.Covered
		event.Instance = int(run.bound.Load())
		event.EntryInstance = int(run.childID.Load())
	case gateTimeout:
		event.Status = aftergo.Timeout
		if run.target.EntryPath != "" && side == 1 {
			event.EntryInstance = instance
		} else {
			event.Instance = instance
		}
	default:
		return
	}
	aftergo.Write(os.Stdout, aftergo.EventLine, event)
}

func printSpawnTraces() {
	run := activeSpawnRun.Load()
	if run == nil || !run.trace {
		return
	}
	run.edgesMu.Lock()
	edges := append([]aftergo.EntryEdge(nil), run.edges...)
	run.edgesMu.Unlock()
	for _, edge := range edges {
		aftergo.Write(os.Stderr, aftergo.EntryEdgeLine, edge)
	}
	run.parents.Range(func(_, value any) bool {
		parent := value.(*spawnParent)
		parent.mu.Lock()
		sites := append([]uint64(nil), parent.sites...)
		parent.mu.Unlock()
		if len(sites) > 0 {
			aftergo.Write(os.Stderr, aftergo.TraceLine, aftergo.Trace{
				Owner: parent.gid, Instance: parent.instance, Path: parent.path, Sites: sites,
			})
		}
		return true
	})
}
