package fuzzer

import "toolkit/pkg/feedback"

type opBucketKey struct {
	kind    feedback.OpKind
	address uint64
	opType  feedback.OpType
}

type opBucketEntry struct {
	op       *feedback.OpInfo
	position int
}

type opGroup struct {
	ops     []*feedback.OpInfo
	buckets map[opBucketKey][]opBucketEntry
}

func (co *CorpusOp) groupOps(ops []*feedback.OpInfo) (*opGroup, bool) {
	group := &opGroup{ops: ops, buckets: make(map[opBucketKey][]opBucketEntry)}
	for position, op := range ops {
		if co.canceled() {
			return nil, false
		}
		key := opBucketKey{kind: op.ObjKind, address: op.ObjAddr, opType: op.OpType}
		group.buckets[key] = append(group.buckets[key], opBucketEntry{op, position})
	}
	return group, !co.canceled()
}

// Cache only within a locked generation batch. New Add calls and callers
// populating the maps directly remain visible on the next batch.
func (co *CorpusOp) cachedOpGroup(id uint64, groups map[uint64]*opGroup, getOps func(uint64) []*feedback.OpInfo) (*opGroup, bool) {
	if co.canceled() {
		return nil, false
	}
	if group, exists := groups[id]; exists {
		return group, true
	}
	group, ok := co.groupOps(getOps(id))
	if ok {
		groups[id] = group
	}
	return group, ok
}

func (co *CorpusOp) generateFromGroupedOps(ops1 []*feedback.OpInfo, group2 *opGroup, seen map[string]struct{}) {
	for _, op1 := range ops1 {
		if co.canceled() {
			return
		}
		key := opBucketKey{kind: op1.ObjKind, address: op1.ObjAddr}
		var otherType feedback.OpType
		switch op1.ObjKind {
		case feedback.OpKindChannel:
			switch op1.OpType {
			case feedback.OpTypeClose:
				key.opType, otherType = feedback.OpTypeClose, feedback.OpTypeSend
			case feedback.OpTypeSend:
				key.opType = feedback.OpTypeClose
			default:
				continue
			}
		case feedback.OpKindWaitGroup:
			switch op1.OpType {
			case feedback.OpTypeDone:
				key.opType = feedback.OpTypeAdd
			case feedback.OpTypeAdd:
				key.opType = feedback.OpTypeDone
			default:
				continue
			}
		default:
			continue
		}
		first := group2.buckets[key]
		var second []opBucketEntry
		if otherType != "" {
			key.opType = otherType
			second = group2.buckets[key]
		}
		// Merge matching type buckets in the original ops2 order. This keeps
		// first-occurrence deduplication and both original direction checks.
		for len(first) > 0 || len(second) > 0 {
			if co.canceled() {
				return
			}
			var op2 *feedback.OpInfo
			if len(second) == 0 || len(first) > 0 && first[0].position < second[0].position {
				op2, first = first[0].op, first[1:]
			} else {
				op2, second = second[0].op, second[1:]
			}
			if !op2.IsSelect {
				co.addGeneratedOp(feedback.MatchOpPair(op1, op2), seen)
			}
			if !op1.IsSelect {
				co.addGeneratedOp(feedback.MatchOpPair(op2, op1), seen)
			}
		}
	}
}

func (co *CorpusOp) addGeneratedOp(pair *feedback.OpPair, seen map[string]struct{}) {
	if pair == nil || co.terminal[opSitePair(pair)] != "" {
		return
	}
	key := opPairKey(pair)
	if _, exists := seen[key]; !exists {
		seen[key] = struct{}{}
		// Deliberately retain the existing per-batch deduplication policy.
		co.SusConPairs[key] = pair
	}
}

func (co *CorpusOp) generateFromGortGroups(pair *feedback.GortPairInfo, seen map[string]struct{}, groups map[uint64]*opGroup) {
	first, ok := co.cachedOpGroup(pair.Gid1, groups, co.getOpsByGid)
	if !ok {
		return
	}
	second, ok := co.cachedOpGroup(pair.Gid2, groups, co.getOpsByGid)
	if ok {
		co.generateFromGroupedOps(first.ops, second, seen)
	}
}

func (co *CorpusOp) generateFromFuncGroups(pair *feedback.SuspiciousPairInfo, seen map[string]struct{}, groups map[uint64]*opGroup) {
	first, ok := co.cachedOpGroup(pair.FuncID1, groups, co.getOpsByFunc)
	if !ok {
		return
	}
	second, ok := co.cachedOpGroup(pair.FuncID2, groups, co.getOpsByFunc)
	if ok {
		co.generateFromGroupedOps(first.ops, second, seen)
	}
}
