package scripts_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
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

func TestCodegenCoverageShardAndComplementRecordExactInventories(t *testing.T) {
	inventory := []string{"ExampleFixture", "FuzzFixture", "TestApply", "TestApplyAgain", "TestΩ"}
	listing := "TestΩ\nTestApply\nExampleFixture\nTestApplyAgain\nFuzzFixture\n" + codegenShardSummary
	for _, tc := range []struct {
		name, selection string
		mode, profile   []string
		want            []string
	}{
		{"primary", "-run=^(ExampleFixture|TestApplyAgain)$ -skip=", nil,
			[]string{"-coverprofile=codegen-coverage.out"}, []string{"ExampleFixture", "TestApplyAgain"}},
		{"complement", "-run=^(Test|Fuzz|Example) -skip=^(ExampleFixture|TestApplyAgain)$", []string{"--complement"},
			[]string{"-coverprofile", "codegen-coverage.out"}, []string{"FuzzFixture", "TestApply", "TestΩ"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manifest := filepath.Join(codegenShardDir(t), "codegen manifest.json")
			args := slices.Concat(tc.mode, []string{"--manifest", manifest, "-v", "-tags=fixture", "-covermode=set", "-coverpkg=./pkg/codegen"},
				tc.profile, []string{"-run=^TestOther$", "-skip=^TestApply$"})
			log, output, code := runCodegenShard(t, listing, 0, 0, "0", "3", args...)
			if code != 0 {
				t.Fatalf("coverage shard failed: %s\n%s", output, log)
			}
			lines := strings.Split(strings.TrimSuffix(log, "\n"), "\n")
			if len(lines) != 2 || !strings.Contains(lines[0], "-list=") || strings.Contains(lines[0], "codegen-coverage.out") || !strings.Contains(lines[0], "-coverprofile= ") {
				t.Fatalf("inventory may write the coverage profile:\n%s", log)
			}
			const options = "-v -tags=fixture -covermode=set -coverpkg=./pkg/codegen"
			if !strings.Contains(lines[0], options) || !strings.Contains(lines[1], options+" "+strings.Join(tc.profile, " ")) {
				t.Fatalf("inventory and execution must share the build flags:\n%s", log)
			}
			if !strings.HasSuffix(lines[1], tc.selection) {
				t.Fatalf("run flags = %q, want %q", lines[1], tc.selection)
			}
			contents, err := os.ReadFile(manifest)
			if err != nil {
				t.Fatal(err)
			}
			var got map[string][]string
			if err := json.Unmarshal(contents, &got); err != nil {
				t.Fatal(err)
			}
			if len(got) != 2 || !slices.Equal(got["inventory"], inventory) || !slices.Equal(got["selected"], tc.want) {
				t.Fatalf("manifest = %v, want inventory %v and selected %v", got, inventory, tc.want)
			}
		})
	}
}

func TestCodegenShardListingPreservesConfiguredProfile(t *testing.T) {
	fixture := newQualityFixture(t)
	fixture.write(t, "go.mod", "module github.com/light-speak/luxo\n\ngo 1.23\n")
	fixture.write(t, "pkg/codegen/a.go", "package codegen\n\nfunc a() {}\n")
	fixture.write(t, "pkg/codegen/a_test.go", "package codegen\n\nimport \"testing\"\n\nfunc TestOnly(t *testing.T) {a()}\n")
	fixture.write(t, "shard.sh", readQualityFile(t, "test-codegen-shard.sh"))
	fixture.write(t, "go.env", "GOFLAGS=-coverprofile=previous.out\n")
	fixture.write(t, "previous.out", "previous coverage\n")

	// An empty slice stops after -list; no test was run to replace this profile.
	command := exec.CommandContext(t.Context(), "bash", "shard.sh", "1", "2")
	command.Dir = string(fixture)
	command.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=", "GOPROXY=off",
		"GOENV="+filepath.Join(command.Dir, "go.env"))
	output, err := command.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "empty codegen test shard") {
		t.Fatalf("expected an empty shard after listing: %v\n%s", err, output)
	}
	if got := readQualityFile(t, filepath.Join(command.Dir, "previous.out")); got != "previous coverage\n" {
		t.Fatalf("listing replaced the configured coverage profile: %q", got)
	}
}

func codegenShardDir(t *testing.T) string {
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
	return dir
}

func runCodegenShard(t *testing.T, listing string, listFailure, runFailure int, shard, total string, flags ...string) (string, string, int) {
	t.Helper()
	dir := codegenShardDir(t)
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
	if len(flags) == 0 {
		flags = []string{"-cover"}
	}
	command := exec.CommandContext(t.Context(), "bash", append([]string{"test-codegen-shard.sh", shard, total}, flags...)...)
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
