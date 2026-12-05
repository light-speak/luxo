package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"luxo-benchmark/internal/environment"
)

func measureCodec(ctx context.Context, name, kind, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	sampleErr := captureCodecProcess(ctx, name, path)
	reportErr := saveCodecReport(ctx, name, kind, path)
	if err := errors.Join(sampleErr, reportErr); err != nil {
		return err
	}
	if err := summarizeCodecResources(path); err != nil {
		return err
	}
	after := environment.Probe(ctx)
	if err := writeJSON(filepath.Join(path, "after.json"), after); err != nil {
		return err
	}
	if after.Error != "" || !after.ThermalOK || after.SwapOut > 0 {
		return fmt.Errorf("codec post-measurement host check failed: %+v", after)
	}
	return nil
}
func captureCodecProcess(ctx context.Context, name, path string) (err error) {
	f, err := os.OpenFile(filepath.Join(path, "resources.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	client, err := resourceClient(ctx)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	enc := json.NewEncoder(f)
	for {
		if err = enc.Encode(captureResource(ctx, client, name)); err != nil {
			return err
		}
		raw, inspectErr := docker(ctx, "inspect", "--format", "{{.State.Running}}", name)
		if inspectErr != nil {
			return inspectErr
		}
		if strings.TrimSpace(string(raw)) == "false" {
			return nil
		}
		timer := time.NewTimer(2 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
func saveCodecReport(ctx context.Context, name, kind, path string) error {
	log, err := docker(ctx, "logs", name)
	if err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(path, "bench.txt"), log, 0644); err != nil {
		return err
	}
	state, err := docker(ctx, "inspect", name)
	if err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(path, "container.json"), state, 0644); err != nil {
		return err
	}
	code, err := docker(ctx, "inspect", "--format", "{{.State.ExitCode}} {{.State.OOMKilled}}", name)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(code)) != "0 false" {
		return fmt.Errorf("codec process failed: %s", code)
	}
	return validateCodecOutput(log, kind)
}
func summarizeCodecResources(path string) error {
	f, err := os.Open(filepath.Join(path, "resources.jsonl"))
	if err != nil {
		return err
	}
	defer f.Close()
	summaries, err := readResourceSummaries(f, time.Unix(0, 0), time.Now().Add(24*time.Hour))
	if err != nil {
		return err
	}
	return errors.Join(writeJSON(filepath.Join(path, "resource-summary.json"), summaries), resourceSummaryErrors(summaries))
}
