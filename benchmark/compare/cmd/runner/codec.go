package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"luxo-benchmark/internal/environment"
)

func validateCodec(c config) error {
	if c.Rounds < 2 || c.Rounds > 20 || c.Rounds%2 != 0 || c.Timeout < time.Minute || c.TLS || c.RequestLogs != "" || c.QueryAssets != "" || c.QueryGraphQL || c.QueryConnect || c.QueryConnectCodecs {
		return fmt.Errorf("codec requires even paired rounds, a quiet timeout >=1m and no transport/query options")
	}
	return nil
}
func runCodecs(ctx context.Context, c config) error {
	if err := validateCodec(c); err != nil {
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
	if c.Image, err = captureImage(ctx, c.Image, root); err != nil {
		return err
	}
	if err = writeJSON(filepath.Join(root, "manifest.json"), struct {
		Image  string
		Rounds int
		Go     string
		Policy environment.Policy
		Scope  string
	}{c.Image, c.Rounds, runtime.Version(), environment.DefaultPolicy(), "Generated Go codec only; serial benchmark loops, GOMAXPROCS=2, 2 CPUs, virtual cores 0/1, 512MiB; sampled resources cover the complete benchmark process, not individual operations"}); err != nil {
		return err
	}
	for round := 0; round < c.Rounds; round++ {
		names := []string{"Luxo", "Proto"}
		if round%2 != 0 {
			names = []string{"Proto", "Luxo"}
		}
		for _, name := range names {
			if err = runCodecCase(ctx, c, root, round, name); err != nil {
				return err
			}
		}
	}
	return nil
}
func runCodecCase(ctx context.Context, c config, root string, round int, kind string) (err error) {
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
	if err = settle(ctx, c.Timeout, path, environment.DefaultPolicy()); err != nil {
		return err
	}
	name := fmt.Sprintf("luxo-bench-client-codec-%d", time.Now().UnixNano())
	_, err = docker(ctx, "create", "--name", name, "--label", "luxo.benchmark=true", "--cpus=2", "--cpuset-cpus=0,1", "--memory=512m", "--network=none", "--read-only", c.Image, kind)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, removeContainer(name)) }()
	fmt.Printf("round %d %s: codec measurement\n", round+1, kind)
	if _, err = docker(ctx, "start", name); err != nil {
		return err
	}
	return measureCodec(ctx, name, kind, path)
}
