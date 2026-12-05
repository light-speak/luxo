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

func runCase(ctx context.Context, c config, root string, round int, kind string) (err error) {
	path := filepath.Join(root, fmt.Sprintf("%02d-%s", round+1, kind))
	if err = os.Mkdir(path, 0755); err != nil {
		return err
	}
	record := runRecord{Round: round + 1, Framework: kind, Started: time.Now()}
	defer func() {
		record.Finished = time.Now()
		record.Valid = err == nil
		if err != nil {
			record.Error = err.Error()
		}
		err = errors.Join(err, writeJSON(filepath.Join(path, "status.json"), record))
	}()
	server, client, err := startContainers(ctx, c, path, kind)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, removeContainer(client), removeContainer(server)) }()
	if err = settle(ctx, c.Timeout, path, c.environmentPolicy()); err != nil {
		return err
	}
	fmt.Printf("round %d %s: quiet window accepted; warming then measuring\n", round+1, kind)
	if err = os.WriteFile(filepath.Join(path, "start"), nil, 0644); err != nil {
		return err
	}
	var extra []string
	if c.DatabaseContainer != "" {
		extra = append(extra, c.DatabaseContainer)
	}
	exit, err := waitMeasured(ctx, client, server, path, c.ResourceObserver, c.ObserveHostCPU, extra...)
	if err != nil {
		return err
	}
	if c.RequestLogs != "" {
		if err = stopLogServer(ctx, server); err != nil {
			return errors.Join(err, saveLogs(ctx, client, server, path))
		}
	}
	if err = saveLogs(ctx, client, server, path); err != nil {
		return err
	}
	if strings.TrimSpace(string(exit)) != "0" {
		return fmt.Errorf("client failed with exit %s", exit)
	}
	if err = validateReport(path); err != nil {
		return err
	}
	if c.RequestLogs != "" {
		if err = validateRequestLogs(path, c.RequestLogs); err != nil {
			return err
		}
	}
	if err = summarizeResources(path); err != nil {
		return err
	}
	if c.ObserveHostCPU {
		if err = summarizeCapturedHostCPU(path); err != nil {
			return err
		}
	}
	sample := environment.Probe(ctx)
	if err = writeJSON(filepath.Join(path, "after.json"), sample); err != nil {
		return err
	}
	if sample.Error != "" || !sample.ThermalOK || sample.SwapOut > 0 {
		return fmt.Errorf("post-measurement host check failed: %+v", sample)
	}
	return nil
}

func settle(ctx context.Context, timeout time.Duration, path string, policy environment.Policy) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	f, err := os.OpenFile(filepath.Join(path, "environment.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	defer f.Close()
	gate := environment.NewGate(policy)
	encoder := json.NewEncoder(f)
	for {
		sample := environment.Probe(ctx)
		ready, reason := gate.Observe(time.Now(), sample)
		if err = encoder.Encode(struct {
			Sample environment.Sample
			Ready  bool
			Reason string
		}{sample, ready, reason}); err != nil {
			return err
		}
		if ready {
			return nil
		}
		fmt.Println("waiting:", reason)
		timer := time.NewTimer(5 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("environment not stable: %w", ctx.Err())
		case <-timer.C:
		}
	}
}

func saveLogs(ctx context.Context, client, server, path string) error {
	for name, file := range map[string]string{client: "result.json", server: "server.log"} {
		raw, err := docker(ctx, "logs", name)
		if err != nil {
			return err
		}
		if err = os.WriteFile(filepath.Join(path, file), raw, 0644); err != nil {
			return err
		}
	}
	return nil
}
