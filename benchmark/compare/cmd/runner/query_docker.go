package main

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"luxo-benchmark/internal/querysuite"
)

func startQueryContainers(ctx context.Context, c config, path, kind string) (string, string, error) {
	suffix := fmt.Sprint(time.Now().UnixNano())
	server, client := "luxo-bench-server-"+suffix, "luxo-bench-client-"+suffix
	args := queryLimits(server, "0", "512m", c.DatabaseContainer)
	args = append(args, "--entrypoint", "/"+querysuite.ServerBinary(kind), c.Image, "-dsn", "postgres://bench:bench@127.0.0.1:5432/fixture?sslmode=disable", "-pool", "2", "-listen", "0.0.0.0:8080")
	if _, err := docker(ctx, args...); err != nil {
		return "", "", err
	}
	args = queryLimits(client, "1", "256m", c.DatabaseContainer)
	args = append(args, "--mount", "type=bind,src="+path+",dst=/control,readonly",
		"--mount", "type=bind,src="+filepath.Join(c.QueryAssets, kind+"-"+c.QueryProtocol+"-cases.json")+",dst=/cases.json,readonly",
		"--entrypoint", "/query-client", c.Image, "-cases", "/cases.json", "-case", c.QueryCase, "-address", "http://127.0.0.1:8080",
		"-protocol", c.QueryProtocol, "-concurrency", fmt.Sprint(c.Concurrency), "-start-file", "/control/start")
	if kind == "connect-json-pg" {
		args = append(args, "-bind-json-response")
	}
	if _, err := docker(ctx, args...); err != nil {
		_ = removeContainer(server)
		return "", "", err
	}
	return server, client, nil
}

func queryLimits(name, cpu, memory, database string) []string {
	return []string{"run", "-d", "--pull=never", "--name", name, "--label", "luxo.benchmark=true", "--network", "container:" + database,
		"--cpuset-cpus", cpu, "--cpus", "1", "--memory", memory, "--memory-swap", memory, "--pids-limit", "128", "--read-only", "-e", "GOMAXPROCS=1"}
}
