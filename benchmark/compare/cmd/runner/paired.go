package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"luxo-benchmark/internal/environment"
)

func pairOrder(round int) [2]int { return [2]int{round % 2, 1 - round%2} }

func pairFramework(candidate string, side int) (string, error) {
	switch candidate {
	case "luxo-static-sized-h2single-buffered-8k", "luxo-static-pooled-h2single-buffered-8k", "luxo-h2-prototype":
	case "kitex-ttheader", "kratos-grpc":
	case "", "luxo", "luxo-buffered", "luxo-server-buffered", "luxo-client-buffered", "luxo-server-buffered-8k", "luxo-server-buffered-16k", "luxo-sized", "luxo-static-sized-h2single", "luxo-h2-engine", "luxo-rpc", "grpc":
	default:
		return "", fmt.Errorf("unsupported paired candidate %q", candidate)
	}
	if side == 1 && candidate != "" {
		return candidate, nil
	}
	return "luxo", nil
}

func validatePaired(c config) error {
	if !(c.MinHostIdle >= 0 && c.MinHostIdle <= 100) {
		return fmt.Errorf("minimum host CPU idle must be between 0 and 100 percent")
	}
	if err := validateLogPair(c); err != nil {
		return err
	}
	if _, err := pairFramework(c.BaselineFramework, 1); err != nil {
		return err
	}
	if c.TLS && c.BaselineFramework != "luxo" && c.BaselineFramework != "luxo-h2-prototype" && c.BaselineFramework != "grpc" {
		return fmt.Errorf("unsupported TLS paired baseline")
	}
	if c.TLS && c.CandidateFramework != "luxo" && c.CandidateFramework != "luxo-server-buffered-8k" && c.CandidateFramework != "luxo-h2-prototype" && c.CandidateFramework != "grpc" {
		return fmt.Errorf("unsupported TLS paired candidate")
	}
	if _, err := pairFramework(c.CandidateFramework, 1); err != nil {
		return err
	}
	if c.Rounds < 2 || c.Rounds > 20 || c.Rounds%2 != 0 || c.Size < 0 || c.Size > 65536 || c.Concurrency < 1 || c.Concurrency > 64 || c.Timeout < time.Minute {
		return fmt.Errorf("invalid paired configuration; require even rounds")
	}
	return nil
}

func validatePairEnvironmentMode(c config, baseline string, codecMode bool) error {
	if c.ServiceChain && (baseline == "" || codecMode || c.QueryAssets != "" || c.TLS || c.RequestLogs != "" || c.Size <= 0 ||
		!chainFramework(c.BaselineFramework) || !chainFramework(c.CandidateFramework)) {
		return fmt.Errorf("service chain requires paired cleartext RPC adapters and a nonempty payload")
	}
	if c.ClockAlignmentRetries < 0 || c.ClockAlignmentRetries > 3 ||
		(c.ClockAlignmentRetries > 0 && (baseline == "" || !c.ObserveHostCPU || codecMode || c.QueryAssets != "")) {
		return fmt.Errorf("clock alignment retries require paired host CPU observation and a limit of 0–3")
	}
	if c.MinHostIdle != 0 && (baseline == "" || codecMode || c.QueryAssets != "") {
		return fmt.Errorf("minimum host CPU idle requires paired transport mode")
	}
	return validateHostCPUObservationMode(c, baseline, codecMode)
}

func chainFramework(kind string) bool {
	switch kind {
	case "luxo-rpc", "grpc", "kitex-ttheader", "kratos-grpc":
		return true
	default:
		return false
	}
}

func (c config) environmentPolicy() environment.Policy {
	policy := environment.DefaultPolicy()
	policy.MinHostIdle = c.MinHostIdle
	return policy
}

// runPaired keeps the old and candidate images fixed and restores the same
// environment gate between cases. Instrumented profiles are never enabled.
func runPaired(ctx context.Context, c config, baseline string) error {
	if c.BaselineFramework == "" {
		c.BaselineFramework = "luxo"
	}
	if err := validatePaired(c); err != nil {
		return err
	}
	base, err := filepath.Abs("../../.tmp")
	if err != nil {
		return err
	}
	root, err := createOutput(base, c.Output)
	if err != nil {
		return err
	}
	if err = writeJSON(filepath.Join(root, "paired.json"), struct {
		Config              config
		Policy              environment.Policy
		Baseline, Candidate string
	}{c, c.environmentPolicy(), baseline, c.Image}); err != nil {
		return err
	}
	names := [2]string{"baseline", "candidate"}
	images := [2]string{baseline, c.Image}
	for i := range names {
		path := filepath.Join(root, names[i])
		if err = os.Mkdir(path, 0755); err != nil {
			return err
		}
		images[i], err = captureImage(ctx, images[i], path)
		if err != nil {
			return err
		}
	}
	for round := range c.Rounds {
		for _, side := range pairOrder(round) {
			current := c
			current.Image = images[side]
			kind, err := pairFramework(c.CandidateFramework, side)
			if err != nil {
				return err
			}
			if side == 0 {
				kind = c.BaselineFramework
				if c.RequestLogs != "" {
					current.RequestLogs = "off"
				}
			}
			fmt.Printf("paired round %d: %s\n", round+1, names[side])
			if err = runPairedArm(ctx, current, root, names[side], round, kind); err != nil {
				return err
			}
		}
	}
	return nil
}

func runPairedArm(ctx context.Context, c config, root, side string, round int, kind string) error {
	for attempt := 0; ; attempt++ {
		err := runCase(ctx, c, filepath.Join(root, side), round, kind)
		if err == nil || ctx.Err() != nil || attempt >= c.ClockAlignmentRetries || !clockAlignmentError(err) {
			return err
		}
		if err := preserveClockRejectedArm(root, side, round, kind, attempt+1); err != nil {
			return err
		}
		fmt.Printf("Clock alignment rejected %s round %d. Repeating the same arm.\n", side, round+1)
	}
}

func clockAlignmentError(err error) bool {
	return err.Error() == "host/guest clock brackets do not intersect" ||
		err.Error() == "host/daemon clock alignment changed"
}

func preserveClockRejectedArm(root, side string, round int, kind string, attempt int) error {
	rejected := filepath.Join(root, "rejected-clock-alignment")
	if err := os.MkdirAll(rejected, 0755); err != nil {
		return err
	}
	name := fmt.Sprintf("%02d-%s", round+1, kind)
	return os.Rename(filepath.Join(root, side, name),
		filepath.Join(rejected, fmt.Sprintf("%s-%s-attempt-%d", side, name, attempt)))
}
