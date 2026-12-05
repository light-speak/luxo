package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"luxo-benchmark/internal/transport"
)

func validateLogPair(c config) error {
	if c.RequestLogs == "" {
		return nil
	}
	if c.RequestLogs != "sync" && c.RequestLogs != "async" && c.RequestLogs != "sampled" {
		return fmt.Errorf("invalid request log mode")
	}
	if c.TLS || c.BaselineFramework != c.CandidateFramework || (c.CandidateFramework != "luxo" && c.CandidateFramework != "luxo-h2-prototype") {
		return fmt.Errorf("request log comparison requires identical H2C transports")
	}
	return nil
}

func stopLogServer(ctx context.Context, server string) error {
	if !strings.HasPrefix(server, "luxo-bench-server-") {
		return fmt.Errorf("refusing unrelated server")
	}
	if _, err := docker(ctx, "stop", "--time", "10", server); err != nil {
		return err
	}
	raw, err := docker(ctx, "inspect", "--format", "{{.State.ExitCode}}", server)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(raw)) != "0" {
		return fmt.Errorf("log server did not drain successfully: %s", raw)
	}
	return nil
}

func validateRequestLogs(path, mode string) error {
	client, err := os.ReadFile(filepath.Join(path, "result.json"))
	if err != nil {
		return err
	}
	server, err := os.ReadFile(filepath.Join(path, "server.log"))
	if err != nil {
		return err
	}
	return validateLogAccounting(client, server, mode)
}

func validateLogAccounting(client, server []byte, mode string) error {
	var calls struct {
		Mode                string
		Warmup, Measurement struct{ Success, Failures uint64 }
	}
	if err := json.Unmarshal(client, &calls); err != nil {
		return err
	}
	if !strings.Contains(calls.Mode, "request logs="+mode+";") || calls.Warmup.Failures != 0 || calls.Measurement.Failures != 0 {
		return fmt.Errorf("log workload identity or requests failed")
	}
	if calls.Warmup.Success > ^uint64(0)-calls.Measurement.Success {
		return fmt.Errorf("request counter overflow")
	}
	var logs transport.RequestLogReport
	if err := json.Unmarshal(server, &logs); err != nil {
		return err
	}
	return logs.Validate(mode, calls.Warmup.Success+calls.Measurement.Success)
}
