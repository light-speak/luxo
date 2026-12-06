package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"luxo-benchmark/internal/querysuite"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func runQueries(ctx context.Context, c config) (err error) {
	suite := querysuite.Suite{GraphQL: c.QueryGraphQL, Connect: c.QueryConnect, ConnectCodecs: c.QueryConnectCodecs}
	if err = validateQueryConfig(c); err != nil {
		return err
	}
	c.QueryAssets, err = filepath.Abs(c.QueryAssets)
	if err != nil {
		return err
	}
	if err = validateQueryBundle(c.QueryAssets, suite); err != nil {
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
	recordedImage, err := os.ReadFile(filepath.Join(c.QueryAssets, "image-id.txt"))
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(recordedImage)) != c.Image {
		return fmt.Errorf("query image does not match verified bundle")
	}
	databaseDir := filepath.Join(root, "database")
	if err = os.Mkdir(databaseDir, 0755); err != nil {
		return err
	}
	if c.QueryDatabase, err = captureImage(ctx, c.QueryDatabase, databaseDir); err != nil {
		return err
	}
	c.DatabaseContainer = "luxo-bench-db-" + fmt.Sprint(time.Now().UnixNano())
	if err = startQueryDatabase(ctx, c); err != nil {
		return err
	}
	defer func() {
		_, cleanup := docker(context.Background(), "rm", "-fv", c.DatabaseContainer)
		err = errors.Join(err, cleanup)
	}()
	if err = seedQueryDatabase(ctx, c); err != nil {
		return err
	}
	if err = writeJSON(filepath.Join(root, "manifest.json"), c); err != nil {
		return err
	}
	for round := 0; round < c.Rounds; round++ {
		for _, kind := range suite.Order(round) {
			if err = runCase(ctx, c, root, round, kind); err != nil {
				return err
			}
		}
	}
	return validateQueryBundle(c.QueryAssets, suite)
}

func validateQueryBundle(path string, suite querysuite.Suite) error {
	raw, err := os.ReadFile(filepath.Join(path, "bundle-sha256.json"))
	if err != nil {
		return err
	}
	var hashes map[string]string
	if err = json.Unmarshal(raw, &hashes); err != nil {
		return err
	}
	for _, name := range suite.Files() {
		raw, err := os.ReadFile(filepath.Join(path, name))
		if err != nil {
			return err
		}
		if fmt.Sprintf("%x", sha256.Sum256(raw)) != hashes[name] {
			return fmt.Errorf("query bundle mismatch: %s", name)
		}
	}
	return nil
}

func startQueryDatabase(ctx context.Context, c config) error {
	_, err := docker(ctx, "run", "-d", "--pull=never", "--name", c.DatabaseContainer, "--label", "luxo.benchmark=true",
		"--cpuset-cpus", "2", "--cpus", "1", "--memory", "512m", "--memory-swap", "512m", "--pids-limit", "128",
		"-e", "POSTGRES_USER=bench", "-e", "POSTGRES_PASSWORD=bench", "-e", "POSTGRES_DB=fixture", c.QueryDatabase)
	return err
}

func seedQueryDatabase(ctx context.Context, c config) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := docker(ctx, "exec", c.DatabaseContainer, "pg_isready", "-h", "127.0.0.1", "-U", "bench", "-d", "fixture"); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
	seed, err := os.ReadFile(filepath.Join(c.QueryAssets, "seed.sql"))
	if err != nil {
		return err
	}
	command := exec.CommandContext(ctx, "docker", "exec", "-i", c.DatabaseContainer, "psql", "-h", "127.0.0.1", "-U", "bench", "-d", "fixture", "-v", "ON_ERROR_STOP=1")
	command.Stdin = strings.NewReader(string(seed))
	output, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("seed owned query database: %w: %s", err, output)
	}
	return nil
}

func validateQueryConfig(c config) error {
	suite := querysuite.Suite{GraphQL: c.QueryGraphQL, Connect: c.QueryConnect, ConnectCodecs: c.QueryConnectCodecs}
	if (c.QueryCase != "stable page" && c.QueryCase != "projected list" && c.QueryCase != "wide list") || c.TLS || !suite.Balanced(c.Rounds) || c.Concurrency < 1 || c.Concurrency > 64 || c.Timeout < time.Minute || (c.QueryProtocol != "h1" && c.QueryProtocol != "h2") {
		return fmt.Errorf("invalid query run configuration")
	}
	return nil
}
