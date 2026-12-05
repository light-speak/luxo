package report

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"luxo-benchmark/internal/load"
)

func Read(root string) (Summary, error) {
	var manifest Manifest
	if err := readJSON(filepath.Join(root, "manifest.json"), &manifest); err != nil {
		return Summary{}, err
	}
	out := Summary{Config: manifest.Config}
	if err := validateManifest(manifest); err != nil {
		out.Issues = append(out.Issues, err.Error())
		return out, nil
	}
	for _, kind := range Frameworks {
		var results []load.Result
		for round := 1; round <= manifest.Config.Rounds; round++ {
			path := casePath(round, kind)
			result, err := readCase(filepath.Join(root, path), manifest, round, kind)
			if err != nil {
				out.Issues = append(out.Issues, path+": "+err.Error())
				continue
			}
			results = append(results, result.Measurement)
		}
		if len(results) == manifest.Config.Rounds {
			out.Rows = append(out.Rows, summarize(kind, results))
		}
	}
	out.Complete = len(out.Issues) == 0 && len(out.Rows) == len(Frameworks)
	if !out.Complete {
		out.Rows = nil
	}
	return out, nil
}

func readJSON(path string, target any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() > 1<<20 {
		return fmt.Errorf("metadata exceeds 1 MiB: %s", path)
	}
	d := json.NewDecoder(f)
	if err = d.Decode(target); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	var trailing json.RawMessage
	if err = d.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("trailing or malformed metadata: %s", path)
	}
	return nil
}

func casePath(round int, kind string) string { return fmt.Sprintf("%02d-%s", round, kind) }

func payloadHash(size int) string {
	payload := make([]byte, size)
	for i := range payload {
		payload[i] = byte(i * 31)
	}
	return fmt.Sprintf("%x", sha256.Sum256(payload))
}

func summarize(kind string, results []load.Result) Row {
	rps, p50, p95, p99 := make([]float64, 0, len(results)), make([]float64, 0, len(results)), make([]float64, 0, len(results)), make([]float64, 0, len(results))
	for _, r := range results {
		rps = append(rps, r.Throughput)
		p50 = append(p50, float64(r.P50Ns))
		p95 = append(p95, float64(r.P95Ns))
		p99 = append(p99, float64(r.P99Ns))
	}
	return Row{Framework: kind, Rounds: len(results), RPS: distribution(rps), P50Ns: distribution(p50), P95Ns: distribution(p95), P99Ns: distribution(p99)}
}

func distribution(values []float64) Distribution {
	slices.Sort(values)
	n := len(values)
	median := (values[(n-1)/2] + values[n/2]) / 2
	return Distribution{Min: values[0], Median: median, Max: values[n-1]}
}
