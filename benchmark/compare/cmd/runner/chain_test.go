package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServiceChainRequiresCleartextAndKnownAdapters(t *testing.T) {
	settings := config{ServiceChain: true, BaselineFramework: "luxo-rpc", CandidateFramework: "kitex-ttheader", Size: 4096}
	if err := validatePairEnvironmentMode(settings, "sha256:test", false); err != nil {
		t.Fatal(err)
	}
	tls := settings
	tls.TLS = true
	unsupported := settings
	unsupported.CandidateFramework = "rest"
	empty := settings
	empty.Size = 0
	for _, invalid := range []config{tls, unsupported, empty} {
		if err := validatePairEnvironmentMode(invalid, "sha256:test", false); err == nil {
			t.Fatalf("accepted invalid service chain: %+v", invalid)
		}
	}
}

func TestServiceChainCleansUpPartialClientStart(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
verb=$1
printf '%s\n' "$*" >> "$DOCKER_TEST_LOG"
if [ "$verb" = "run" ]; then
  while [ "$#" -gt 0 ]; do
    if [ "$1" = "--entrypoint" ]; then exit 1; fi
    shift
  done
fi
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "docker.log")
	t.Setenv("DOCKER_TEST_LOG", log)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	settings := config{Image: "sha256:test", Size: 4096, Concurrency: 8}
	names, err := startServiceChain(context.Background(), settings, dir, "luxo-rpc")
	if err == nil {
		t.Fatal("expected a client start failure")
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 6 {
		t.Fatalf("unexpected launch or cleanup commands: %s", raw)
	}
	for i, name := range []string{names.client, names.server, names.downstream} {
		if name == "" || lines[i+3] != "rm -f "+name {
			t.Fatalf("incorrect cleanup order: %s", raw)
		}
	}
	if !strings.HasSuffix(lines[0], "-listen 127.0.0.1:8081 -transform") ||
		!strings.HasSuffix(lines[1], "-downstream 127.0.0.1:8081") ||
		!strings.HasSuffix(lines[2], "-start-file /control/start -transform") {
		t.Fatalf("incorrect downstream path: %s", raw)
	}
}
