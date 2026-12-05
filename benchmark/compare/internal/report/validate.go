package report

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"

	"luxo-benchmark/internal/environment"
	"luxo-benchmark/internal/load"
)

func validateManifest(m Manifest) error {
	c := m.Config
	if c.Rounds < 4 || c.Rounds > 20 || c.Rounds%4 != 0 || c.Size < 0 || c.Size > 65536 || c.Concurrency < 1 || c.Concurrency > 64 {
		return fmt.Errorf("invalid configuration or incomplete position-balanced rounds")
	}
	if m.EnvironmentPolicy != environment.DefaultPolicy() {
		return fmt.Errorf("environment policy differs from reviewed local policy")
	}
	return nil
}

func readCase(path string, m Manifest, round int, kind string) (Result, error) {
	var status Status
	var result Result
	if err := readJSON(filepath.Join(path, "status.json"), &status); err != nil {
		return result, err
	}
	if !status.Valid || status.Error != "" || status.Round != round || status.Framework != kind {
		return result, fmt.Errorf("case failed or identity mismatch: %s", status.Error)
	}
	if err := readJSON(filepath.Join(path, "result.json"), &result); err != nil {
		return result, err
	}
	if err := validateResult(result, m.Config, kind); err != nil {
		return result, err
	}
	if err := quietEvidence(filepath.Join(path, "environment.jsonl"), m.EnvironmentPolicy); err != nil {
		return result, err
	}
	var after environment.Sample
	if err := readJSON(filepath.Join(path, "after.json"), &after); err != nil {
		return result, err
	}
	if after.Error != "" || !after.ThermalOK || after.SwapOut != 0 {
		return result, fmt.Errorf("post-measurement environment failed")
	}
	return result, nil
}

func validateResult(r Result, c Configuration, kind string) error {
	if !r.Valid || r.Error != "" || r.Framework != kind || r.Size != c.Size || r.Concurrency != c.Concurrency || r.PayloadSHA256 != payloadHash(c.Size) {
		return fmt.Errorf("invalid response report or workload mismatch")
	}
	if err := validLoad(r.Warmup, 5); err != nil {
		return fmt.Errorf("warm-up: %w", err)
	}
	if err := validLoad(r.Measurement, 10); err != nil {
		return fmt.Errorf("measurement: %w", err)
	}
	l := r.Measurement
	if l.P50Ns <= 0 || l.P95Ns < l.P50Ns || l.P99Ns < l.P95Ns {
		return fmt.Errorf("invalid latency quantiles")
	}
	return nil
}

func validLoad(r load.Result, seconds float64) error {
	if r.Success == 0 || r.Failures != 0 || r.FirstError != "" || !finitePositive(r.ElapsedSeconds) || r.ElapsedSeconds < seconds || !finitePositive(r.Throughput) {
		return fmt.Errorf("failed, empty or incomplete load interval")
	}
	expected := float64(r.Success) / r.ElapsedSeconds
	if math.Abs(expected-r.Throughput) > expected*1e-9 {
		return fmt.Errorf("throughput does not match count and duration")
	}
	return nil
}

func finitePositive(value float64) bool {
	return value > 0 && !math.IsInf(value, 0) && !math.IsNaN(value)
}

func quietEvidence(path string, policy environment.Policy) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	var last Observation
	for scanner.Scan() {
		last = Observation{}
		if err = json.Unmarshal(scanner.Bytes(), &last); err != nil {
			return err
		}
	}
	if err = scanner.Err(); err != nil {
		return err
	}
	if !last.Ready || last.Reason != "" || last.Sample.Reject(policy) != "" {
		return fmt.Errorf("quiet-window acceptance missing or unhealthy")
	}
	return nil
}
