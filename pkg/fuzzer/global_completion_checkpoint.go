package fuzzer

import (
	"encoding/gob"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"toolkit/internal/aftergo"
)

const completionCheckpointVersion = 3

type checkpointPoint struct {
	Path aftergo.Path
	Site uint64
	Seq  int
}

func savePoint(point instancePoint) checkpointPoint {
	return checkpointPoint{point.path, point.site, point.seq}
}

func (point checkpointPoint) restore() instancePoint {
	return instancePoint{point.Path, point.Site, point.Seq}
}

func checkpointPoints(points []instancePoint) []checkpointPoint {
	result := make([]checkpointPoint, len(points))
	for i, point := range points {
		result[i] = savePoint(point)
	}
	return result
}

func restorePoints(points []checkpointPoint) []instancePoint {
	result := make([]instancePoint, len(points))
	for i, point := range points {
		result[i] = point.restore()
	}
	return result
}

type checkpointPair struct {
	First, Second checkpointPoint
}

type checkpointProduct struct {
	Witness     int
	Left, Right []checkpointPoint
	Triangular  bool
	Row, Column int
}

type completionCheckpoint struct {
	Groups                            [][2]uint64
	Pool                              [][]checkpointPoint
	MainInstances, MainInstanceHits   int
	ExtraInstances, ExtraInstanceHits int
	Filter                            entryFilter
	TimeoutPolicy                     string
	TimeoutPruned                     int
	Graph                             timeoutGraph
	Version                           int
	MainReason                        string
	MainRuns                          int32
	MainHits, MainSent                int
	Runs, Started, Hits               int
	Timeouts, Unmatched, Interrupted  int
	Elapsed                           time.Duration
	Witnesses                         map[[32]byte]bool
	Seen                              map[checkpointPair]bool
	Products                          []checkpointProduct
	Complete                          bool
}

func (c *globalCompletion) save(path string) error {
	state := completionCheckpoint{
		MainInstances: c.mainInstances, MainInstanceHits: c.mainInstanceHits, ExtraInstances: c.extraInstances, ExtraInstanceHits: c.extraInstanceHits,
		Filter: c.filter, TimeoutPolicy: c.timeoutPolicy, TimeoutPruned: c.timeoutPruned, Graph: c.graph,
		Version: completionCheckpointVersion, MainReason: c.mainReason, MainRuns: c.mainRuns,
		MainHits: c.mainHits, MainSent: c.mainSent, Runs: c.runs, Started: c.started, Hits: c.hits,
		Timeouts: c.timeouts, Unmatched: c.unmatched, Interrupted: c.interrupted, Witnesses: c.witnesses,
		Elapsed:  c.elapsed,
		Complete: c.exhausted(),
	}
	if state.Complete {
		// A completed checkpoint needs counts and identity only.
		state.Filter.Rejected = nil
		state.Graph = timeoutGraph{}
	} else {
		for ids := range c.groups {
			state.Groups = append(state.Groups, [2]uint64{ids.first, ids.second})
		}
		for _, w := range c.pool {
			var entries []checkpointPoint
			for _, points := range w {
				entries = append(entries, checkpointPoints(points)...)
			}
			state.Pool = append(state.Pool, entries)
		}
		state.Seen = make(map[checkpointPair]bool, len(c.seen))
		for pair, started := range c.seen {
			state.Seen[checkpointPair{savePoint(pair.first), savePoint(pair.second)}] = started
		}
		for _, product := range c.products {
			// A triangular product reuses its left slice.
			left := checkpointPoints(product.left)
			var right []checkpointPoint
			if !product.triangular {
				right = checkpointPoints(product.right)
			}
			state.Products = append(state.Products, checkpointProduct{product.witness, left, right, product.triangular, product.row, product.column})
		}
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".coverage-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	writeErr := gob.NewEncoder(tmp).Encode(state)
	closeErr := tmp.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp.Name(), path)
}

func loadGlobalCompletion(path string) (*globalCompletion, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var state completionCheckpoint
	if err := gob.NewDecoder(file).Decode(&state); err != nil {
		return nil, err
	}
	if state.Version != completionCheckpointVersion {
		return nil, fmt.Errorf("unsupported coverage checkpoint version %d", state.Version)
	}
	c := &globalCompletion{
		groups: make(map[pairIDs]bool), mainInstances: state.MainInstances, mainInstanceHits: state.MainInstanceHits, extraInstances: state.ExtraInstances, extraInstanceHits: state.ExtraInstanceHits,
		filter: state.Filter, timeoutPolicy: state.TimeoutPolicy, timeoutPruned: state.TimeoutPruned, graph: state.Graph,
		mainReason: state.MainReason, mainRuns: state.MainRuns, mainHits: state.MainHits, mainSent: state.MainSent,
		runs: state.Runs, started: state.Started, hits: state.Hits, timeouts: state.Timeouts, unmatched: state.Unmatched,
		interrupted: state.Interrupted, elapsed: state.Elapsed, witnesses: state.Witnesses,
		seen: make(map[instancePair]bool, len(state.Seen)),
	}
	for _, ids := range state.Groups {
		c.groups[unorderedPairIDs(ids[0], ids[1])] = true
	}
	for _, entries := range state.Pool {
		w, _ := groupEntries(restorePoints(entries))
		c.pool = append(c.pool, w)
	}
	if c.witnesses == nil {
		c.witnesses = make(map[[32]byte]bool)
	}
	for key, started := range state.Seen {
		pair := instancePair{key.First.restore(), key.Second.restore()}
		c.seen[pair] = started
		if !started {
			c.queue = append(c.queue, pair)
		}
	}
	sortCoverageQueue(c.queue)
	for _, product := range state.Products {
		left := restorePoints(product.Left)
		right := left
		if !product.Triangular {
			right = restorePoints(product.Right)
		}
		if product.Witness < 0 || product.Witness > len(c.pool) || product.Row < 0 || product.Column < 0 || product.Row > len(left) || product.Column > len(right) {
			return nil, fmt.Errorf("invalid coverage checkpoint cursor")
		}
		c.products = append(c.products, instanceProduct{left, right, product.Triangular, product.Row, product.Column, product.Witness})
	}
	if state.Complete != c.exhausted() {
		return nil, fmt.Errorf("invalid coverage checkpoint completion status")
	}
	return c, nil
}

func (c *globalCompletion) attach(s *globalSearch) error {
	if c.timeoutPolicy != s.timeoutPolicy || c.filter.Mode != s.filter.Mode || c.filter.Digest != s.filter.Digest {
		return fmt.Errorf("coverage policy or SSA manifest changed")
	}
	c.filter.index = s.filter.index
	return nil
}
