package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"luxo-benchmark/internal/environment"
)

func captureHostCPU(ctx context.Context, path string) (time.Time, func() error, error) {
	anchor := time.Now()
	first, err := sampleHostCPU(anchor)
	if err != nil {
		return time.Time{}, nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		samples, err := collectHostCPU(ctx, anchor, first)
		done <- errors.Join(err, writeJSON(filepath.Join(path, "host-cpu.json"), samples))
	}()
	return anchor, func() error {
		cancel()
		return <-done
	}, nil
}

func sampleHostCPU(anchor time.Time) (hostCPUSample, error) {
	start := time.Since(anchor)
	ticks, err := environment.ReadHostCPUTicks()
	return hostCPUSample{start, time.Since(anchor), ticks}, err
}

func collectHostCPU(ctx context.Context, anchor time.Time, first hostCPUSample) ([]hostCPUSample, error) {
	samples := []hostCPUSample{first}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return samples, nil
		case <-ticker.C:
			sample, err := sampleHostCPU(anchor)
			if err != nil {
				return samples, err
			}
			samples = append(samples, sample)
		}
	}
}

func summarizeCapturedHostCPU(path string) error {
	raw, err := os.ReadFile(filepath.Join(path, "host-cpu.json"))
	if err != nil {
		return err
	}
	var samples []hostCPUSample
	if err := json.Unmarshal(raw, &samples); err != nil {
		return err
	}
	f, err := os.Open(filepath.Join(path, "resources.jsonl"))
	if err != nil {
		return err
	}
	defer f.Close()
	probes, err := readHostClockProbes(f)
	if err != nil {
		return err
	}
	start, end, err := readMeasurementWindow(path)
	if err != nil {
		return err
	}
	summary, err := summarizeHostCPU(samples, probes, start, end)
	if err != nil {
		return err
	}
	return writeJSON(filepath.Join(path, "host-cpu-summary.json"), summary)
}

func readHostClockProbes(r io.Reader) ([]resourceObservation, error) {
	var probes []resourceObservation
	decoder := json.NewDecoder(r)
	for {
		var probe resourceObservation
		if err := decoder.Decode(&probe); err != nil {
			if errors.Is(err, io.EOF) {
				return probes, nil
			}
			return nil, err
		}
		probes = append(probes, probe)
	}
}
