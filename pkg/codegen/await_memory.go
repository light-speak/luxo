package codegen

import "slices"

type awaitMemoryScope struct {
	count      int
	resumable  bool
	unverified bool
}

// Only a component with a known post-suspension access needs a lock. Every
// conflicting participant must be able to release that lock before blocking.
func awaitMemoryLocks(cuts []awaitPhaseCut, effects []awaitTaskEffects, storage []int) []int {
	if !slices.ContainsFunc(cuts, func(cut awaitPhaseCut) bool { return cut.kind == awaitResumableBoundary }) {
		return nil
	}
	writers := make(map[awaitRegion]int)
	for index, effect := range effects {
		for _, access := range effect.accesses {
			if access.write {
				writers[access.region] = index
			}
		}
	}
	var localParents [8]int
	parents := slices.Grow(localParents[:0], len(effects))[:len(effects)]
	for index := range parents {
		parents[index] = index
	}
	for index, effect := range effects {
		for _, access := range effect.accesses {
			if writer, found := writers[access.region]; found {
				left, right := awaitMemoryRoot(parents, index), awaitMemoryRoot(parents, writer)
				parents[max(left, right)] = min(left, right)
			}
		}
	}
	return awaitMemoryScopeLocks(parents, cuts, effects, storage)
}

func awaitMemoryRoot(parents []int, index int) int {
	for parents[index] != index {
		parents[index] = parents[parents[index]]
		index = parents[index]
	}
	return index
}

func awaitMemoryScopeLocks(parents []int, cuts []awaitPhaseCut, effects []awaitTaskEffects, storage []int) []int {
	var localScopes [8]awaitMemoryScope
	scopes := slices.Grow(localScopes[:0], len(parents))[:len(parents)]
	for index, effect := range effects {
		scope := &scopes[awaitMemoryRoot(parents, index)]
		scope.count++
		switch cuts[index].kind {
		case awaitResumableBoundary:
			scope.resumable = true
		case awaitWholeTask:
			scope.unverified = scope.unverified || effect.synchronizes || effect.diagnostic
		}
	}
	var locks []int
	for index := range parents {
		root := awaitMemoryRoot(parents, index)
		scope := scopes[root]
		if scope.resumable && scope.count > 1 && !scope.unverified {
			if locks == nil {
				locks = slices.Grow(storage[:0], len(parents))[:len(parents)]
				clear(locks)
			}
			locks[index] = root + 1
		}
	}
	return locks
}
