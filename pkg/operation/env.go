package operation

import "sync"

type Config struct {
	waitMap  map[uint64]uint64
	preOpMap map[uint64][]uint64
	timed    map[uint64]*timedOperation
	mu       sync.RWMutex
}

func NewConfig() *Config {
	config := Config{}
	config.preOpMap = make(map[uint64][]uint64)
	config.waitMap = make(map[uint64]uint64)
	return &config
}
