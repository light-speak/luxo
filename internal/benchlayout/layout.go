// Package benchlayout preserves benchmark identities across adapter moves.
package benchlayout

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var moves = []struct{ current, original string }{
	{"pkg/lux/cache/redis", "pkg/lux/cache"},
	{NATSQueuePackage, QueuePackage},
	{"pkg/lux/nats/event", "pkg/lux/event"},
	{"pkg/lux/storage/s3", "pkg/lux/storage"},
	{"pkg/lux/dialect/pg", "pkg/lux/pg"},
	{"pkg/lux/pg/migrate", "pkg/lux/migrate"},
}

func Canonical(path string) string {
	for _, move := range moves {
		if path == move.current {
			return move.original
		}
	}
	return path
}

// Packages returns all physical packages belonging to one historical identity.
// A split is a group, not a fallback: both memory and Redis must be measured.
func Packages(root, logical string) ([]string, error) {
	if _, err := os.Stat(root); err != nil {
		return nil, err
	}
	if (!strings.HasPrefix(logical, "pkg/") && !strings.HasPrefix(logical, "scripts/")) || filepath.ToSlash(filepath.Clean(logical)) != logical || strings.ContainsAny(logical, "\\\t\r\n") {
		return nil, fmt.Errorf("invalid benchmark package %q", logical)
	}
	candidates := []string{logical}
	for _, move := range moves {
		if move.original == logical {
			candidates = append(candidates, move.current)
		}
	}
	var found []string
	for _, path := range candidates {
		info, err := os.Stat(filepath.Join(root, path))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if info.IsDir() {
			found = append(found, path)
		}
	}
	if len(found) == 0 {
		return nil, fmt.Errorf("missing benchmark package %s in %s", logical, root)
	}
	return found, nil
}

// SamplePairs and MaxTimeRegression bind the PR median envelope to the
// same thresholds as the full comparison gate.
const (
	SamplePairs       = 10
	MaxTimeRegression = 5.0
)

// Companion identifies the sibling a benchmark needs for its reference
// output. Names omit the Benchmark prefix and retain the CPU suffix.
func Companion(pkg, name string) string {
	switch {
	case strings.HasSuffix(name, "/after-2"):
		return strings.TrimSuffix(name, "/after-2") + "/before-2"
	case strings.HasSuffix(name, "/After-2"):
		return strings.TrimSuffix(name, "/After-2") + "/Before-2"
	case pkg == "pkg/lux/api" && strings.HasPrefix(name, "BinaryJSONDocuments/") && strings.HasSuffix(name, "/typed-2"):
		return strings.TrimSuffix(name, "/typed-2") + "/boxed-2"
	}
	return ""
}

// BenchmarkLeaf identifies a measured row, including its Benchmark prefix and CPU suffix.
type BenchmarkLeaf struct {
	Package string
	Name    string
}

// SelectedAncestor returns a shorter filter that would also run this row.
// Go matches slash-delimited components, including empty ones in URI names.
func (leaf BenchmarkLeaf) SelectedAncestor(leaves map[BenchmarkLeaf]bool) string {
	for i := len(leaf.Name) - 1; i >= 0; i-- {
		if leaf.Name[i] == '/' && leaves[BenchmarkLeaf{leaf.Package, leaf.Name[:i] + "-2"}] {
			return leaf.Name[:i] + "-2"
		}
	}
	return ""
}

// ExpandBenchmarkSelection includes measured descendants and reference fixtures.
// Look up path components instead of comparing every pair in the inventory.
// A newly selected fixture can itself select descendants, so repeat until stable.
func ExpandBenchmarkSelection(leaves map[BenchmarkLeaf]bool) {
	for changed := true; changed; {
		changed = false
		for leaf, selected := range leaves {
			if !selected {
				if leaf.SelectedAncestor(leaves) == "" {
					continue
				}
				leaves[leaf] = true
				changed = true
			}
			companion := Companion(leaf.Package, strings.TrimPrefix(leaf.Name, "Benchmark"))
			if companion == "" {
				continue
			}
			key := BenchmarkLeaf{leaf.Package, "Benchmark" + companion}
			if keep, available := leaves[key]; available && !keep {
				leaves[key] = true
				changed = true
			}
		}
	}
}
