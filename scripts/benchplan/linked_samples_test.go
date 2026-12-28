package main

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func memoryGroup(pkg, name string) benchGroup {
	return benchGroup{Package: "pkg/lux/" + pkg, Name: name, Base: 1, Head: 1, Common: true,
		BaseNames: []string{name + "-2"}, HeadNames: []string{name + "-2"}}
}

func TestLinkedProgramsOnlyReduceReviewedMemoryGroups(t *testing.T) {
	schema := memoryGroup("schema", "BenchmarkStructuredJSONInput")
	api := memoryGroup("api", "BenchmarkStaticValueParams")
	other := memoryGroup("schema", "BenchmarkUnknown")
	split := memoryGroup("cache", "BenchmarkMemoryCacheSet")
	ioWork := memoryGroup("rpc", "BenchmarkLRPCBytesEcho")
	groups := []benchGroup{schema, api, other, split, ioWork}
	root := benchmarkTempDir(t)
	inv := filepath.Join(root, "inventory")
	if err := os.Mkdir(inv, 0700); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(root, "changed-files.txt"), "pkg/lux/query.go\npkg/lux/pg/go.sum\n")
	var seen []string
	pick := func(file string) (string, bool) {
		path, err := filepath.Rel(root, file)
		if err != nil {
			t.Fatal(err)
		}
		seen = append(seen, filepath.ToSlash(path))
		return strings.Repeat("2", 64), true
	}
	got, err := reduceLinkedSamples(groups, inv, pick)
	if err != nil || !reflect.DeepEqual(got, groups[2:]) {
		t.Fatalf("selected %v: %v", got, err)
	}
	want := []string{
		"bin/base/pkg-lux-schema.test", "bin/head/pkg-lux-schema.test",
		"bin/base/pkg-lux-api-api-static-value-params.test", "bin/head/pkg-lux-api-api-static-value-params.test",
	}
	if !slices.Equal(seen, want) {
		t.Fatalf("checked binaries %q", seen)
	}
	report, err := os.ReadFile(filepath.Join(inv, "pr-identical.tsv"))
	if err != nil || strings.Count(string(report), "\n") != 2 || !strings.Contains(string(report), "api-static-value-params\tBenchmarkStaticValueParams\t1\t"+strings.Repeat("2", 64)) {
		t.Fatalf("evidence %q: %v", report, err)
	}
}

func TestLinkedProgramsKeepUncertainAndChangedInputs(t *testing.T) {
	for _, name := range []string{"missing list", "unknown", "tools", "workspace", "module", "same package", "different", "missing image", "unpaired", "renamed", "all equal", "missing pair", "report error"} {
		t.Run(name, func(t *testing.T) {
			root := benchmarkTempDir(t)
			inv := filepath.Join(root, "inventory")
			if err := os.Mkdir(inv, 0700); err != nil {
				t.Fatal(err)
			}
			a := memoryGroup("schema", "BenchmarkPreparedLookup")
			b := memoryGroup("rpc", "BenchmarkLRPCBytesEcho")
			change := "pkg/lux/query.go\n"
			switch name {
			case "unknown":
				change = "pkg/lux/query.go\nfixtures/user.json\n"
			case "tools":
				change = "scripts/benchrun/main.go\n"
			case "module":
				change = "pkg/lux/pg/go.mod\n"
			case "workspace":
				change = "go.work\n"
			case "same package":
				change = "pkg/lux/schema/lookup_test.go\n"
			case "unpaired":
				a.Common = false
			case "renamed":
				a.HeadNames = []string{"BenchmarkPreparedLookup/extra-2"}
			case "all equal":
				b = memoryGroup("schema", "BenchmarkAsModelCopy")
			case "missing pair":
				b.Common = false
			case "report error":
				if err := os.Mkdir(filepath.Join(inv, "pr-identical.tsv"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if name != "missing list" {
				writeFixture(t, filepath.Join(root, "changed-files.txt"), change)
			}
			groups := []benchGroup{a, b}
			n := 0
			got, err := reduceLinkedSamples(groups, inv, func(path string) (string, bool) {
				n++
				if name == "missing image" {
					return "", false
				}
				if name == "different" && strings.Contains(filepath.ToSlash(path), "/head/") {
					return "different", true
				}
				return "same", true
			})
			if name == "report error" {
				if err == nil {
					t.Fatal("lost evidence must stop the plan")
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, groups) {
				t.Fatalf("removed required sample: %v %v", got, err)
			}
			if name == "all equal" && n != 2 {
				t.Fatalf("re-read same profile %d times", n)
			}
			if _, err := os.Stat(filepath.Join(inv, "pr-identical.tsv")); !os.IsNotExist(err) {
				t.Fatalf("unexpected evidence %v", err)
			}
		})
	}
}

func TestLinkedProgramsRequireExplicitPRMode(t *testing.T) {
	root, pkg := inventoryFixture(t)
	args := []string{"--compare-images", pkg, root, filepath.Join(root, "plan")}
	if err := run(args, io.Discard); err == nil {
		t.Fatal("release accepted PR-only input")
	}
	if err := run(append([]string{"--pr"}, args...), io.Discard); err != nil {
		t.Fatal(err)
	}
}

func TestLinkedImageDigestRequiresAStockProgram(t *testing.T) {
	standardLoader(t)
	root := benchmarkTempDir(t)
	path := filepath.Join(root, "program.test")
	for _, file := range []string{root, path} {
		if _, ok := linkedImageDigest(file); ok {
			t.Fatalf("accepted %s", file)
		}
	}
	writeFixture(t, path, "")
	if _, ok := linkedImageDigest(path); ok {
		t.Fatal("accepted empty program")
	}
	writeFixture(t, path, "abc")
	if _, ok := linkedImageDigest(path); ok {
		t.Fatal("matched a non-executable")
	}
	image, want := stockFixture(t, 600, false)
	writeFixture(t, path, string(image))
	if digest, ok := linkedImageDigest(path); !ok || digest != want {
		t.Fatalf("digest %q %t", digest, ok)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	// Privileged test users may still have read access.
	if _, err := os.ReadFile(path); err != nil {
		if _, ok := linkedImageDigest(path); ok {
			t.Fatal("accepted unreadable file")
		}
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(root, "link")
	if err := os.Symlink(path, other); err != nil {
		t.Fatal(err)
	}
	if _, ok := linkedImageDigest(other); ok {
		t.Fatal("accepted symbolic link")
	}
}

func TestLinkedImagePlanUsesPhysicalProfiles(t *testing.T) {
	standardLoader(t)
	root := benchmarkTempDir(t)
	inv := filepath.Join(root, "inventory")
	packages := filepath.Join(root, "packages.txt")
	writeFixture(t, packages, "pkg/lux/schema\n")
	writeFixture(t, filepath.Join(root, "changed-files.txt"), "pkg/lux/query.go\n")
	for _, side := range []string{"base", "head"} {
		writeFixture(t, filepath.Join(inv, side, "pkg-lux-schema.log"), "BenchmarkAsModelCopy-2 1 12 ns/op 0 B/op 0 allocs/op\nBenchmarkOther-2 1 11 ns/op 0 B/op 0 allocs/op\nPASS\n")
		image, _ := stockFixture(t, 600, false)
		writeFixture(t, filepath.Join(root, "bin", side, "pkg-lux-schema.test"), string(image))
	}
	report := filepath.Join(inv, "pr-identical.tsv")
	args := []string{"--pr", "--compare-images", packages, inv, filepath.Join(root, "plans")}
	if err := os.Mkdir(report, 0700); err != nil {
		t.Fatal(err)
	}
	if err := run(args, io.Discard); err == nil {
		t.Fatal("report error was ignored")
	}
	if err := os.Remove(report); err != nil {
		t.Fatal(err)
	}
	if err := run(args, io.Discard); err != nil {
		t.Fatal(err)
	}
	plan, err := os.ReadFile(filepath.Join(root, "plans", "shard-01.tsv"))
	if err != nil || string(plan) != "pkg/lux/schema\tdefault\t^(BenchmarkOther)$\n" {
		t.Fatalf("unexpected plan %q %v", plan, err)
	}
}

func TestLinkedCompilerProgramsKeepAmbientInputs(t *testing.T) {
	root := benchmarkTempDir(t)
	writeFixture(t, filepath.Join(root, "changed-files.txt"), "pkg/lux/query.go\n")
	inv := filepath.Join(root, "inventory")
	if err := os.Mkdir(inv, 0700); err != nil {
		t.Fatal(err)
	}
	group := func(pkg, name string) benchGroup {
		g := memoryGroup("", name)
		g.Package = "pkg/" + pkg
		return g
	}
	keep := []benchGroup{group("lsp", "BenchmarkEditorRelation"), group("lockfile", "BenchmarkSaveLoad"), group("semantic", "BenchmarkFutureAnalysis")}
	for _, name := range []string{"QueryOrder", "APILocalBoundary", "VariableBindings", "GenericWhen", "WhenDatabaseContext", "LoopScopes", "QueryTerminalArguments"} {
		keep = append(keep, group("semantic", "BenchmarkAnalyze"+name))
	}
	reviewed := []benchGroup{group("ast", "BenchmarkCloneFiles"), group("semantic", "BenchmarkAnalyzeDemoFile"), group("semantic", "BenchmarkScopeLookup"), group("semantic", "BenchmarkFieldDefaultValidation")}
	got, err := reduceLinkedSamples(append(slices.Clone(keep), reviewed...), inv, func(string) (string, bool) { return "program", true })
	if err != nil || !reflect.DeepEqual(got, keep) {
		t.Errorf("retained %d groups, want %d: %v", len(got), len(keep), err)
	}
}

func TestLinkedImageKeepsNonstandardRuntime(t *testing.T) {
	standardLoader(t)
	program := filepath.Join(benchmarkTempDir(t), "example.test")
	image, _ := stockFixture(t, 600, false)
	writeFixture(t, program, string(image))
	for _, key := range []string{"LD_LIBRARY_PATH", "LD_PRELOAD", "LD_AUDIT"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, ".")
			if got, ok := linkedImageDigest(program); ok || got != "" {
				t.Fatalf("compared image with %s set", key)
			}
		})
	}
}

func standardLoader(t *testing.T) {
	t.Helper()
	for _, key := range []string{"LD_LIBRARY_PATH", "LD_PRELOAD", "LD_AUDIT"} {
		t.Setenv(key, "")
	}
}
