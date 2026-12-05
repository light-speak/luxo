package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type waitResult struct {
	exit []byte
	err  error
}

// Resource observations are outside the timed client and identical for each
// framework. Their Docker-daemon overhead is not subtracted from results.
func waitMeasured(ctx context.Context, client, server, path, observer string, observeHostCPU bool, extra ...string) (exit []byte, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var anchor time.Time
	if observeHostCPU {
		var stopCPU func() error
		anchor, stopCPU, err = captureHostCPU(ctx, path)
		if err != nil {
			return nil, err
		}
		defer func() { err = errors.Join(err, stopCPU()) }()
	}
	sample, stop, err := openResourceCapture(ctx, observer, anchor)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, stop()) }()
	f, err := os.OpenFile(filepath.Join(path, "resources.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	encoder := json.NewEncoder(f)
	names := append([]string{server, client}, extra...)
	done := make(chan waitResult, 1)
	go func() { out, err := docker(ctx, "wait", client); done <- waitResult{out, err} }()
	// Sample at +1, +4, +7, +10 and +13s. The sample at +15s can race
	// normal client exit while Docker's wait notification is still pending.
	start := time.Now()
	next := start.Add(time.Second)
	end := start.Add(15 * time.Second)
	timer := time.NewTimer(time.Until(next))
	defer timer.Stop()
	samples := timer.C
	for {
		select {
		case result := <-done:
			return result.exit, result.err
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-samples:
			if err := sample(names, encoder); err != nil {
				return nil, err
			}
			next = next.Add(3 * time.Second)
			if next.Before(end) {
				timer.Reset(time.Until(next))
			} else {
				samples = nil
			}
		}
	}
}

func validateReport(path string) error {
	raw, err := os.ReadFile(filepath.Join(path, "result.json"))
	if err != nil {
		return err
	}
	var report struct {
		Valid       bool
		Measurement struct{ Success, Failures uint64 }
		Error       string
	}
	if err = json.Unmarshal(raw, &report); err != nil {
		return err
	}
	if !report.Valid || report.Measurement.Failures != 0 || report.Measurement.Success == 0 {
		return fmt.Errorf("invalid client report: %s", report.Error)
	}
	return nil
}
