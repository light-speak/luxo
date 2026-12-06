package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type caseContainers struct{ server, client, downstream string }

func startCaseContainers(ctx context.Context, c config, path, kind string) (caseContainers, error) {
	if c.ServiceChain {
		return startServiceChain(ctx, c, path, kind)
	}
	server, client, err := startContainers(ctx, c, path, kind)
	return caseContainers{server: server, client: client}, err
}

func (containers caseContainers) remove() error {
	var result error
	for _, name := range []string{containers.client, containers.server, containers.downstream} {
		if name != "" {
			result = errors.Join(result, removeContainer(name))
		}
	}
	return result
}

func (containers caseContainers) saveLogs(ctx context.Context, path string) error {
	err := saveLogs(ctx, containers.client, containers.server, path)
	if containers.downstream == "" {
		return err
	}
	raw, logErr := docker(ctx, "logs", containers.downstream)
	if logErr != nil {
		return errors.Join(err, logErr)
	}
	return errors.Join(err, os.WriteFile(filepath.Join(path, "downstream.log"), raw, 0644))
}

func startServiceChain(ctx context.Context, c config, path, kind string) (started caseContainers, err error) {
	suffix := fmt.Sprint(time.Now().UnixNano())
	names := caseContainers{server: "luxo-bench-server-" + suffix, client: "luxo-bench-client-" + suffix,
		downstream: "luxo-bench-server-downstream-" + suffix}
	defer func() {
		if err != nil {
			err = errors.Join(err, started.remove())
		}
	}()
	const downstreamAddress = "127.0.0.1:8081"
	args := chainRunArgs(names.downstream, "1", "1", "none")
	args = append(args, c.Image, "-framework", kind, "-listen", downstreamAddress, "-transform")
	started.downstream = names.downstream
	if _, err = docker(ctx, args...); err != nil {
		return started, err
	}
	network := "container:" + names.downstream
	args = chainRunArgs(names.server, "0", "1", network)
	args = append(args, c.Image, "-framework", kind, "-downstream", downstreamAddress)
	started.server = names.server
	if _, err = docker(ctx, args...); err != nil {
		return started, err
	}
	args = chainRunArgs(names.client, "2,3", "2", network)
	args = append(args, "--mount", "type=bind,src="+path+",dst=/control,readonly", "--entrypoint", "/client", c.Image,
		"-framework", kind, "-size", fmt.Sprint(c.Size), "-concurrency", fmt.Sprint(c.Concurrency),
		"-start-file", "/control/start", "-transform")
	started.client = names.client
	if _, err = docker(ctx, args...); err != nil {
		return started, err
	}
	return started, nil
}

func chainRunArgs(name, cores, cpus, network string) []string {
	return []string{"run", "-d", "--pull=never", "--name", name, "--label", "luxo.benchmark=true",
		"--network", network, "--cpuset-cpus", cores, "--cpus", cpus, "--memory", "512m", "--memory-swap", "512m",
		"--pids-limit", "128", "--read-only", "-e", "GOMAXPROCS=" + cpus}
}
