package goroutine

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// barrierGate 表示一对goroutine的双栏栅栏。
// 两个goroutine都到达时 release channel 被关闭，同时放行。
type barrierGate struct {
	id1, id2 uint64        // 该 barrier 对应的两个 goroutine ID
	arrived  int32         // 位图：1/2=各侧到达，3=覆盖，4=超时
	release  chan struct{} // 计数到 2 时关闭
	timedMu  sync.Mutex
	started  time.Time
	waited   time.Duration
}

type gateResult uint8

const (
	gatePending gateResult = iota
	gateCovered
	gateTimeout
)

// pointControl requires one arrival per distinct side and a single terminal result.
func (c *Config) pointControl(gid uint64) {
	reportSiteArrivals(c.beginSiteArrivals(gid))
}

func (c *Config) beginSiteArrivals(gid uint64) []gateArrival {
	if atomic.LoadUint32(&c.hasActive) == 0 {
		return nil
	}
	if !c.isActive(gid) {
		return nil
	}

	c.mu.RLock()
	gates := append([]*barrierGate(nil), c.barriers[gid]...)
	c.mu.RUnlock()

	// Register every matching arrival before any of them can block this hook.
	arrivals := make([]gateArrival, 0, len(gates))
	for _, gate := range gates {
		bit := int32(1)
		if gid == gate.id2 {
			bit = 2
		}
		arrivals = append(arrivals, gate.begin(bit, c.BarrierTimeout))
	}
	return arrivals
}

func reportSiteArrivals(arrivals []gateArrival) {
	for _, arrival := range arrivals {
		switch arrival.wait() {
		case gateCovered:
			fmt.Printf("{COVERED} {%v, %v}\n", arrival.gate.id1, arrival.gate.id2)
		case gateTimeout:
			fmt.Printf("{TIMEOUT} {%v, %v}\n", arrival.gate.id1, arrival.gate.id2)
		}
	}
}

type gateArrival struct {
	gate    *barrierGate
	bit     int32
	timer   *time.Timer
	covered bool
	timed   bool
}

// beginTarget enforces the deadline even when the first side is still
// registering or waiting on another gate at the same hook.
func (gate *barrierGate) beginTarget(bit int32, timeout, fallback time.Duration) gateArrival {
	if timeout <= 0 {
		return gate.begin(bit, fallback)
	}
	gate.timedMu.Lock()
	defer gate.timedMu.Unlock()
	state := atomic.LoadInt32(&gate.arrived)
	now := time.Now()
	switch {
	case state >= 3 || state&bit != 0:
		return gateArrival{}
	case state == 0:
		gate.started = now
		atomic.StoreInt32(&gate.arrived, bit)
		return gateArrival{gate: gate, bit: bit, timer: time.NewTimer(time.Until(now.Add(timeout))), timed: true}
	}
	gate.waited = now.Sub(gate.started)
	covered := gate.waited < timeout
	if covered {
		atomic.StoreInt32(&gate.arrived, 3)
	} else {
		gate.waited = timeout
		atomic.StoreInt32(&gate.arrived, 4)
	}
	close(gate.release)
	return gateArrival{gate: gate, covered: covered, timed: true}
}

func (gate *barrierGate) begin(bit int32, timeout time.Duration) gateArrival {
	for {
		state := atomic.LoadInt32(&gate.arrived)
		// Each side participates once; a completed gate never delays loops.
		if state >= 3 || state&bit != 0 {
			return gateArrival{}
		}
		next := state | bit
		if !atomic.CompareAndSwapInt32(&gate.arrived, state, next) {
			continue
		}
		if next == 3 {
			close(gate.release)
			return gateArrival{gate: gate, covered: true}
		}
		return gateArrival{gate: gate, bit: bit, timer: time.NewTimer(timeout)}
	}
}

// Only the arrival that transitions a gate to a terminal state reports it.
func (a gateArrival) wait() gateResult {
	if a.covered {
		return gateCovered
	}
	if a.timer == nil {
		return gatePending
	}
	defer a.timer.Stop()
	if a.timed {
		return a.waitTarget()
	}
	select {
	case <-a.gate.release:
	case <-a.timer.C:
		if atomic.CompareAndSwapInt32(&a.gate.arrived, a.bit, 4) {
			close(a.gate.release)
			return gateTimeout
		}
	}
	return gatePending
}

func (a gateArrival) waitTarget() gateResult {
	select {
	case <-a.gate.release:
	case deadline := <-a.timer.C:
		a.gate.timedMu.Lock()
		if atomic.LoadInt32(&a.gate.arrived) == a.bit {
			a.gate.waited = deadline.Sub(a.gate.started)
			atomic.StoreInt32(&a.gate.arrived, 4)
			close(a.gate.release)
		}
		a.gate.timedMu.Unlock()
	}
	if atomic.LoadInt32(&a.gate.arrived) == 4 {
		return gateTimeout
	}
	return gatePending
}

func (a gateArrival) waitMicros() int64 {
	if !a.timed {
		return 0
	}
	return a.gate.waited.Microseconds()
}

// isActive 判断goroutine是否处于活动调度状态
func (c *Config) isActive(gid uint64) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	_, ok := c.activeMap[gid]
	return ok
}

// HasActive 返回是否有活跃的断点配置
func (c *Config) HasActive() bool {
	return atomic.LoadUint32(&c.hasActive) == 1
}
