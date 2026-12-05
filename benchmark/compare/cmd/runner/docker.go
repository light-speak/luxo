package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func docker(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	if err != nil {
		return raw, fmt.Errorf("docker %s: %w: %s", args[0], err, raw)
	}
	return raw, nil
}

func captureImage(ctx context.Context, image, root string) (string, error) {
	raw, err := docker(ctx, "image", "inspect", image)
	if err != nil {
		return "", err
	}
	var images []struct{ ID string }
	if err = json.Unmarshal(raw, &images); err != nil {
		return "", err
	}
	if len(images) != 1 || !strings.HasPrefix(images[0].ID, "sha256:") {
		return "", fmt.Errorf("missing immutable image ID")
	}
	return images[0].ID, os.WriteFile(filepath.Join(root, "image.json"), raw, 0644)
}

func startContainers(ctx context.Context, c config, path, kind string) (string, string, error) {
	if c.QueryAssets != "" {
		return startQueryContainers(ctx, c, path, kind)
	}
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	tlsEnv := "LUXO_BENCH_TLS=0"
	if c.TLS {
		tlsEnv = "LUXO_BENCH_TLS=1"
	}
	server, client := "luxo-bench-server-"+suffix, "luxo-bench-client-"+suffix
	logEnv := "LUXO_BENCH_REQUEST_LOGS=" + c.RequestLogs
	_, err := docker(ctx, "run", "-d", "--pull=never", "--name", server, "--label", "luxo.benchmark=true", "--cpuset-cpus", "0,1", "--cpus", "2", "--memory", "1g", "--memory-swap", "1g", "--pids-limit", "128", "--read-only", "-e", "GOMAXPROCS=2", "-e", tlsEnv, "-e", logEnv, c.Image, "-framework", kind)
	if err != nil {
		return "", "", err
	}
	_, err = docker(ctx, "run", "-d", "--pull=never", "--name", client, "--label", "luxo.benchmark=true", "--network", "container:"+server, "--cpuset-cpus", "2,3", "--cpus", "2", "--memory", "512m", "--memory-swap", "512m", "--pids-limit", "128", "--read-only", "-e", "GOMAXPROCS=2", "-e", tlsEnv, "-e", logEnv, "--mount", "type=bind,src="+path+",dst=/control,readonly", "--entrypoint", "/client", c.Image, "-framework", kind, "-size", fmt.Sprint(c.Size), "-concurrency", fmt.Sprint(c.Concurrency), "-start-file", "/control/start")
	if err != nil {
		_ = removeContainer(server)
		return "", "", err
	}
	return server, client, nil
}

func removeContainer(name string) error {
	if !strings.HasPrefix(name, "luxo-bench-server-") && !strings.HasPrefix(name, "luxo-bench-client-") {
		return fmt.Errorf("refusing unrelated container %q", name)
	}
	_, err := docker(context.Background(), "rm", "-f", name)
	return err
}
