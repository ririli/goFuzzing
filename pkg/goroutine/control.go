package goroutine

import (
	"fmt"
	"sync/atomic"
	"time"
)

// barrierGate 表示一对goroutine的双栏栅栏。
// 两个goroutine都到达时 release channel 被关闭，同时放行。
type barrierGate struct {
	id1, id2 uint64        // 该 barrier 对应的两个 goroutine ID
	arrived  int32         // 位图：1/2=各侧到达，3=覆盖，4=超时
	release  chan struct{} // 计数到 2 时关闭
}

type gateResult uint8

const (
	gatePending gateResult = iota
	gateCovered
	gateTimeout
)

// pointControl requires one arrival per distinct side and a single terminal result.
func (c *Config) pointControl(gid uint64) {
	if atomic.LoadUint32(&c.hasActive) == 0 {
		return
	}
	if !c.isActive(gid) {
		return
	}

	c.mu.RLock()
	gates := append([]*barrierGate(nil), c.barriers[gid]...)
	c.mu.RUnlock()

	for _, gate := range gates {
		bit := int32(1)
		if gid == gate.id2 {
			bit = 2
		}
		switch gate.arrive(bit, c.BarrierTimeout) {
		case gateCovered:
			fmt.Printf("{COVERED} {%v, %v}\n", gate.id1, gate.id2)
		case gateTimeout:
			fmt.Printf("{TIMEOUT} {%v, %v}\n", gate.id1, gate.id2)
		}
	}
}

// Only the arrival that transitions the gate to a terminal state reports it.
func (gate *barrierGate) arrive(bit int32, timeout time.Duration) gateResult {
	for {
		state := atomic.LoadInt32(&gate.arrived)
		// Each side participates once; a completed gate never delays loops.
		if state >= 3 || state&bit != 0 {
			return gatePending
		}
		next := state | bit
		if !atomic.CompareAndSwapInt32(&gate.arrived, state, next) {
			continue
		}
		if next == 3 {
			close(gate.release)
			return gateCovered
		}
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case <-gate.release:
		case <-timer.C:
			if atomic.CompareAndSwapInt32(&gate.arrived, bit, 4) {
				close(gate.release)
				return gateTimeout
			}
		}
		return gatePending
	}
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
