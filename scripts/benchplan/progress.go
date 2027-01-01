package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/light-speak/luxo/internal/benchlayout"
)

// For PR screening only. Rebuild every decision from the raw, ordered samples
// so a missing measurement cannot be inferred to be an early stop.
type prProof struct {
	sampleKey
	Pairs int
	sampleBounds
}

type prHistory struct {
	keys    []sampleKey
	active  map[sampleKey]bool
	stopped map[sampleKey]bool
	proofs  []prProof
	sides   [2]*prLog
}

func readPRProgress(args []string, out io.Writer) error {
	if len(args) != 3 {
		return errors.New("usage: benchplan --pr-progress <completed pairs> <directory>")
	}
	n, err := strconv.Atoi(args[1])
	if err != nil || n <= benchlayout.SamplePairs/2 || n > benchlayout.SamplePairs {
		return errors.New("invalid PR sample count")
	}
	dir := args[2]
	expected, err := readExpectedSamples(filepath.Join(dir, "benchmark-expected.json"))
	if err != nil {
		return err
	}
	return replayPR(expected, dir, n, out)
}

func replayPR(expected expectedSamples, dir string, n int, out io.Writer) error {
	if _, err := shardForExpected(expected); err != nil {
		return err
	}
	membership, err := pairedSampleKeys(expected)
	if err != nil {
		return err
	}
	history := prHistory{active: make(map[sampleKey]bool), stopped: make(map[sampleKey]bool), proofs: []prProof{}}
	for key, mask := range membership {
		history.keys = append(history.keys, key)
		if mask == 3 {
			history.active[key] = true
		}
	}
	if len(history.active) == 0 {
		return errors.New("PR screening requires a paired benchmark")
	}
	slices.SortFunc(history.keys, compareSampleKeys)
	var platform prPlatform
	for side, keys := range [][]sampleKey{expected.Base, expected.Head} {
		log, err := readPRLog(dir, side, keys, &platform)
		if err != nil {
			return err
		}
		history.sides[side] = log
	}
	for i := 1; i <= n; i++ {
		for _, log := range history.sides {
			if err := log.consume(i, history.stopped); err != nil {
				return err
			}
		}
		if i > benchlayout.SamplePairs/2 && i < benchlayout.SamplePairs {
			history.retire(i)
		}
	}
	for _, log := range history.sides {
		if len(log.rounds) != n {
			return fmt.Errorf("unexpected measurements after pair %d", n)
		}
	}
	if n < benchlayout.SamplePairs {
		return history.next(dir)
	}
	return history.finish(dir, out)
}

func (h *prHistory) retire(n int) {
	candidates := map[sampleKey]sampleBounds{}
	for key := range h.active {
		a, b := h.sides[0].metrics[key], h.sides[1].metrics[key]
		if !a.extra && !b.extra {
			if proof, ok := boundedPair(a.observed, b.observed); ok {
				candidates[key] = proof
			}
		}
	}
	// Leave a full pair in every shard, even if every bound is conclusive.
	if len(candidates) == len(h.active) {
		for _, k := range h.keys {
			if h.active[k] {
				delete(candidates, k)
				break
			}
		}
	}
	// One-sided leaves remain selected and can require a paired descendant.
	keep := make(map[benchlayout.BenchmarkLeaf]bool, len(h.keys)-len(h.stopped))
	for _, key := range h.keys {
		if !h.stopped[key] {
			_, retiring := candidates[key]
			keep[benchlayout.BenchmarkLeaf(key)] = !retiring
		}
	}
	benchlayout.ExpandBenchmarkSelection(keep)
	for _, k := range h.keys {
		if bounds, ok := candidates[k]; ok && !keep[benchlayout.BenchmarkLeaf(k)] {
			h.proofs = append(h.proofs, prProof{k, n, bounds})
			delete(h.active, k)
			h.stopped[k] = true
		}
	}
}

func (h *prHistory) next(dir string) error {
	var next []sampleKey
	for _, k := range h.keys {
		if !h.stopped[k] {
			next = append(next, k)
		}
	}
	return os.WriteFile(filepath.Join(dir, "benchmark-pr-next.tsv"), []byte(formatConfirmationBatch(next)), 0o644)
}

// Keep a separate, replayable proof. Never pad samples, lower benchstat's
// minimum or pass an incomplete comparison to the confirmation gate.
func (h *prHistory) finish(dir string, out io.Writer) error {
	var complete expectedSamples
	for i, dst := range []*[]sampleKey{&complete.Base, &complete.Head} {
		log := h.sides[i]
		for _, k := range log.keys {
			if !h.stopped[k] {
				*dst = append(*dst, k)
			}
		}
		data := log.filter(h.stopped)
		if err := os.WriteFile(filepath.Join(dir, "benchmark-primary-"+prSide(i)+".txt"), data, 0o644); err != nil {
			return err
		}
	}
	if err := writePlanJSON(filepath.Join(dir, "benchmark-pr-complete.json"), complete); err != nil {
		return err
	}
	if err := writePlanJSON(filepath.Join(dir, "benchmark-pr-bounds.json"), h.proofs); err != nil {
		return err
	}
	saved := 0
	for _, p := range h.proofs {
		saved += 2 * (benchlayout.SamplePairs - p.Pairs)
	}
	_, err := fmt.Fprintf(out, "PR benchmarks cleared by median bounds %d, full comparisons %d, %d measurements avoided\n", len(h.proofs), len(h.active), saved)
	return err
}
