package scripts_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

const codegenShardSummary = "ok\tgithub.com/light-speak/luxo/pkg/codegen\t0.033s\n"

func TestCodegenShardsPartitionTheGoTestInventory(t *testing.T) {
	tests := []string{"TestApply", "ExampleFixture", "FuzzFixture", "TestApplyAgain", "Example", "TestΩ"}
	listing := strings.Join(tests, "\n") + "\n" + codegenShardSummary
	seen := make(map[string]int)
	for shard := range 4 {
		log, output, code := runCodegenShard(t, listing, 0, 0, strconv.Itoa(shard), "4")
		if code != 0 {
			t.Fatalf("shard %d failed: %s\n%s", shard, output, log)
		}
		const flags = "-trimpath -race|test ./pkg/codegen -timeout=95m -cover -count=1 "
		wantListing := flags + "-list=^(Test|Fuzz|Example)\n"
		pattern, ok := strings.CutPrefix(log, wantListing+flags+"-run=")
		if !ok {
			t.Fatalf("listing and testing did not use identical build options:\n%s", log)
		}
		selector := regexp.MustCompile(strings.TrimSpace(pattern))
		for _, name := range tests {
			if selector.MatchString(name) {
				seen[name]++
			}
		}
		if selector.MatchString("PrefixTestApply") || selector.MatchString("TestApplyAgainAndAgain") {
			t.Fatalf("shard %d did not anchor its selector: %s", shard, selector)
		}
	}
	for _, name := range tests {
		if seen[name] != 1 {
			t.Errorf("%s ran on %d shards, want 1", name, seen[name])
		}
	}
}

func TestCodegenShardRejectsInvalidInventoryAndPropagatesGoFailures(t *testing.T) {
	for _, tc := range []struct {
		name, listing, shard          string
		listFailure, runFailure, want int
		runs                          bool
	}{
		{"invalid shard", "TestOnly\n" + codegenShardSummary, "4", 0, 0, 1, false},
		{"missing inventory", codegenShardSummary, "0", 0, 0, 1, false},
		{"missing summary", "TestOnly\n", "0", 0, 0, 1, false},
		{"duplicate name", "TestOnly\nTestOnly\n" + codegenShardSummary, "0", 0, 0, 1, false},
		{"invalid name", "Test.*\n" + codegenShardSummary, "0", 0, 0, 1, false},
		{"empty shard", "TestOnly\n" + codegenShardSummary, "3", 0, 0, 1, false},
		{"listing failed", "", "0", 17, 0, 17, false},
		{"test failed", "TestOnly\n" + codegenShardSummary, "0", 0, 23, 23, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log, output, code := runCodegenShard(t, tc.listing, tc.listFailure, tc.runFailure, tc.shard, "4")
			if code != tc.want || strings.Contains(log, "-run=") != tc.runs {
				t.Fatalf("exit status %d, want %d\n%s\n%s", code, tc.want, output, log)
			}
		})
	}
}

func runCodegenShard(t *testing.T, listing string, listFailure, runFailure int, shard, total string) (string, string, int) {
	t.Helper()
	tmp, err := filepath.Abs("../.tmp")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(tmp, "codegen-shard-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if filepath.Dir(dir) != tmp {
			t.Fatal("refusing to remove a directory outside project .tmp")
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	const fakeGo = `#!/bin/sh
printf '%s|%s\n' "$GOFLAGS" "$*" >> "$SHARD_LOG"
case "$*" in
  *-list=*) printf '%s' "$SHARD_LIST"; exit "$SHARD_LIST_FAILURE" ;;
  *-run=*) exit "$SHARD_RUN_FAILURE" ;;
  *) exit 99 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(fakeGo), 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "calls.log")
	command := exec.CommandContext(t.Context(), "bash", "test-codegen-shard.sh", shard, total, "-cover")
	command.Env = append(os.Environ(),
		"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "GOFLAGS=-trimpath -race",
		"SHARD_LOG="+logPath, "SHARD_LIST="+listing,
		fmt.Sprintf("SHARD_LIST_FAILURE=%d", listFailure), fmt.Sprintf("SHARD_RUN_FAILURE=%d", runFailure),
	)
	output, err := command.CombinedOutput()
	code := 0
	if err != nil {
		exit, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatal(err)
		}
		code = exit.ExitCode()
	}
	log, err := os.ReadFile(logPath)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(log), string(output), code
}
