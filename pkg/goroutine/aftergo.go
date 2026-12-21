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
	spawns  []*spawnControl
	entries []*entryControl
	timeout time.Duration
	edgesMu sync.Mutex
	edges   []aftergo.EntryEdge
}

type spawnControl struct {
	target  aftergo.Target
	timeout time.Duration
	bound   atomic.Int64
	childID atomic.Int64
	gate    barrierGate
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
	path   aftergo.Path
}

func parseSpawnInput() {
	raw := []byte(os.Getenv(aftergo.BatchEnv))
	trace := os.Getenv(aftergo.TraceEnv) == "1"
	var batch aftergo.Batch
	if path := os.Getenv(aftergo.BatchFileEnv); len(raw) == 0 && path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			fmt.Fprintln(os.Stderr, "[GOPIE] cannot read scheduling batch:", err)
			return
		}
		raw = data
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &batch); err != nil {
			fmt.Fprintln(os.Stderr, "[GOPIE] invalid", aftergo.BatchEnv)
			batch = aftergo.Batch{}
		}
	} else if raw := os.Getenv(aftergo.InputEnv); raw != "" {
		var target aftergo.Target
		if err := json.Unmarshal([]byte(raw), &target); err != nil {
			fmt.Fprintln(os.Stderr, "[GOPIE] invalid InputSpawn")
		} else {
			batch.Spawns = append(batch.Spawns, target)
		}
	} else if raw := os.Getenv(aftergo.EntryInputEnv); raw != "" {
		var target aftergo.EntryTarget
		if err := json.Unmarshal([]byte(raw), &target); err != nil {
			fmt.Fprintln(os.Stderr, "[GOPIE] invalid InputEntry")
		} else {
			batch.Entries = append(batch.Entries, target)
		}
	}
	if batch.Empty() && !trace {
		return
	}
	run := &spawnRun{trace: trace, timeout: cfg.BarrierTimeout}
	seenSpawn := make(map[aftergo.Target]bool)
	for index, target := range batch.Spawns {
		valid := target.Valid()
		if batch.Global {
			valid = target.ValidGlobal()
		}
		if valid && !seenSpawn[target] {
			seenSpawn[target] = true
			run.spawns = append(run.spawns, &spawnControl{target: target,
				timeout: aftergo.TargetWait(batch.SpawnWaitMS, index), gate: barrierGate{release: make(chan struct{})}})
		}
	}
	seenEntry := make(map[aftergo.EntryTarget]bool)
	for index, target := range batch.Entries {
		target = aftergo.NewEntryTarget(target.Left, target.Right)
		if target.Valid() && (!batch.Global || !target.AncestorPair()) &&
			!seenEntry[target] {
			seenEntry[target] = true
			run.entries = append(run.entries, &entryControl{target: target,
				timeout: aftergo.TargetWait(batch.EntryWaitMS, index), gate: barrierGate{release: make(chan struct{})}})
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
	for _, control := range run.spawns {
		target := control.target
		if target.EntryPath == "" && parent.gid == target.Owner &&
			(target.OwnerPath == "" || parent.path == target.OwnerPath) &&
			site == target.ChildSite && launch.seq == target.ChildSeq {
			control.bound.CompareAndSwap(0, int64(instance))
		}
	}
	return launch
}

// ChildSpawnEntry is the first hook in the new goroutine.
func ChildSpawnEntry(launch Spawn) {
	if launch.run != nil {
		launch.run.enterChild(launch, getCurrentGoroutineID())
	}
}

func (run *spawnRun) enterChild(launch Spawn, instance int) {
	if instance <= 0 {
		return
	}
	if launch.path != "" {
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
	}
	var pending []func()
	for _, control := range run.entries {
		if finish := control.begin(launch.path, instance, run.timeout); finish != nil {
			pending = append(pending, finish)
		}
	}
	for _, control := range run.spawns {
		target := control.target
		if target.EntryPath == "" {
			if launch.seq == target.ChildSeq && launch.site == target.ChildSite &&
				control.bound.Load() == int64(launch.parent.instance) {
				pending = append(pending, control.begin(1, launch.parent.instance, run.timeout))
			}
		} else if launch.path == target.EntryPath && control.childID.CompareAndSwap(0, int64(instance)) {
			pending = append(pending, control.begin(1, instance, run.timeout))
		}
	}
	// Enter follows this hook in instrumented goroutines. Register its site
	// arrivals before blocking on a path-selected target in the same batch.
	if len(pending) > 0 {
		reportSiteArrivals(cfg.beginSiteArrivals(launch.site))
		for _, finish := range pending {
			finish()
		}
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
	var pending []func()
	for _, control := range run.spawns {
		target := control.target
		if launch.site != target.AfterSite || launch.seq != target.AfterSeq {
			continue
		}
		if target.EntryPath != "" {
			if parent.path != target.OwnerPath || !control.bound.CompareAndSwap(0, int64(parent.instance)) {
				continue
			}
		} else if control.bound.Load() != int64(parent.instance) {
			continue
		}
		pending = append(pending, control.begin(2, parent.instance, run.timeout))
	}
	for _, finish := range pending {
		finish()
	}
}

func (c *spawnControl) begin(side int32, instance int, timeout time.Duration) func() {
	arrival := c.gate.beginTarget(side, c.timeout, timeout)
	return func() {
		event := aftergo.Event{Target: c.target}
		switch arrival.wait() {
		case gateCovered:
			event.Status = aftergo.Covered
			event.Instance = int(c.bound.Load())
			event.EntryInstance = int(c.childID.Load())
		case gateTimeout:
			event.Status = aftergo.Timeout
			if c.target.EntryPath != "" && side == 1 {
				event.EntryInstance = instance
			} else {
				event.Instance = instance
			}
		default:
			return
		}
		event.WaitMicros = arrival.waitMicros()
		aftergo.Write(os.Stdout, aftergo.EventLine, event)
	}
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
	fmt.Fprintln(os.Stderr, aftergo.TraceReadyLine)
}
