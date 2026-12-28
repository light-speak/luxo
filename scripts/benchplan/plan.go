package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

const (
	defaultShardCount = 8
	maxShardCount     = 256
	// Two rounds of ten 200 ms samples for 480 leaves target 32 minutes
	// of measurements, leaving time for compilation and calibration.
	targetMeasurementsPerShard = 480
)

type benchGroup struct {
	Package, Name        string
	Base, Head           int
	Common               bool
	BaseNames, HeadNames []string
}

type benchShard struct {
	ID     string       `json:"shard"`
	Groups []benchGroup `json:"-"`
	Weight int          `json:"-"`
}

func workflowShardLimit(groups []benchGroup, pr bool) int {
	total := 0
	for _, group := range groups {
		total += group.Base + group.Head
	}
	shards := func(size int) int { return (total + size - 1) / size }
	target := shards(targetMeasurementsPerShard)
	if !pr {
		return min(maxShardCount, max(defaultShardCount, target))
	}
	// Avoid paying for eight builds for a handful of measurements. For larger
	// PRs, shorten the longest batch without unbounded extra compilation.
	// Keep the time-budget floor for inventories that already need >16 jobs.
	small := min(defaultShardCount, shards(32))
	parallel := min(16, shards(320))
	return min(maxShardCount, max(1, small, parallel, target))
}

func makePlan(groups []benchGroup, limit int) ([]benchShard, error) {
	if limit < 1 || limit > maxShardCount {
		return nil, errors.New("shard limit must be in 1..256")
	}
	groups = slices.Clone(groups)
	slices.SortFunc(groups, compareGroups)
	paired := 0
	for _, group := range groups {
		if group.Common {
			paired++
		}
	}
	if paired == 0 {
		return nil, errors.New("affected benchmarks have no common baseline measurements")
	}
	shards := make([]benchShard, min(limit, paired))
	seeded := 0
	for _, group := range groups {
		index := lightestShard(shards)
		if seeded < len(shards) {
			index = seeded
			seeded++
		}
		shards[index].Groups = append(shards[index].Groups, group)
		shards[index].Weight += group.Base + group.Head
	}
	for i := range shards {
		shards[i].ID = fmt.Sprintf("%02d", i+1)
	}
	return shards, nil
}

func compareGroups(a, b benchGroup) int {
	if a.Common != b.Common {
		if a.Common {
			return -1
		}
		return 1
	}
	if a.Base+a.Head != b.Base+b.Head {
		return b.Base + b.Head - a.Base - a.Head
	}
	if order := strings.Compare(a.Package, b.Package); order != 0 {
		return order
	}
	return strings.Compare(a.Name, b.Name)
}

func lightestShard(shards []benchShard) int {
	index := 0
	for i := range shards {
		if shards[i].Weight < shards[index].Weight {
			index = i
		}
	}
	return index
}

// A package and profile need a fresh pair of binaries on every runner. Keep
// the original common baseline seed on each runner, then try to reuse builds
// without exceeding the original peak measurements or peak build count.
func packPRBatches(original []benchShard) []benchShard {
	next := make([]benchShard, len(original))
	built := make([]map[benchmarkProfile]bool, len(original))
	var rest []benchGroup
	limit := 0
	for i, shard := range original {
		first := shard.Groups[0]
		built[i] = map[benchmarkProfile]bool{profileFor(first.Package, first.Name): true}
		next[i] = benchShard{ID: shard.ID, Groups: []benchGroup{first}, Weight: first.Base + first.Head}
		rest = append(rest, shard.Groups[1:]...)
		limit = max(limit, shard.Weight)
	}
	slices.SortFunc(rest, compareGroups)
	for _, group := range rest {
		weight := group.Base + group.Head
		key := profileFor(group.Package, group.Name)
		i := preferredShard(next, built, key, limit-weight)
		if next[i].Weight+weight > limit {
			return original
		}
		next[i].Groups = append(next[i].Groups, group)
		next[i].Weight += weight
		built[i][key] = true
	}
	before, peak := batchCounts(original)
	if after, highest := batchCounts(next); after < before && highest <= peak {
		return next
	}
	return original
}

func preferredShard(shards []benchShard, built []map[benchmarkProfile]bool, profile benchmarkProfile, maxWeight int) int {
	best := -1
	for i, shard := range shards {
		if built[i][profile] && shard.Weight <= maxWeight && (best < 0 || shard.Weight < shards[best].Weight) {
			best = i
		}
	}
	if best >= 0 {
		return best
	}
	return lightestShard(shards)
}

func batchCounts(shards []benchShard) (total, peak int) {
	for _, shard := range shards {
		seen := make(map[benchmarkProfile]struct{})
		for _, group := range shard.Groups {
			seen[profileFor(group.Package, group.Name)] = struct{}{}
		}
		total += len(seen)
		peak = max(peak, len(seen))
	}
	return total, peak
}
