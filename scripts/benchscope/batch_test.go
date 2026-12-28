package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestListBenchmarkInputsMatchesSeparateQueries(t *testing.T) {
	root := scopeTestDirectory(t)
	files := map[string]string{
		"go.mod":                         "module example.com/scope\n\ngo 1.27.4\n",
		"go.work":                        "go 1.27.4\n\nuse (\n .\n ./pkg/lux/cache/redis\n)\n",
		"pkg/shared/shared.go":           "package shared\nimport _ \"embed\"\n//go:embed testdata/production_test.go\nvar production string\n",
		"pkg/helper/helper.go":           "package helper\n",
		"pkg/helper/helper_test.go":      "package helper\nimport (_ \"example.com/scope/pkg/helpertarget\"; _ \"embed\")\n//go:embed testdata/helper_test.go\nvar fixture string\n",
		"pkg/helpertarget/target.go":     "package helpertarget\n",
		"pkg/copied/copied.go":           "package copied\nimport _ \"example.com/scope/pkg/first\"\n",
		"pkg/first/first.go":             "package first\nimport _ \"example.com/scope/pkg/shared\"\n",
		"pkg/first/first_test.go":        "package first\nimport _ \"example.com/scope/pkg/helper\"\n",
		"pkg/first/external_test.go":     "package first_test\nimport (_ \"example.com/scope/pkg/copied\"; _ \"embed\")\n//go:embed testdata/external.txt\nvar fixture string\n",
		"pkg/onlyexternal/prod.go":       "package onlyexternal\n",
		"pkg/onlyexternal/prod_test.go":  "package onlyexternal_test\nimport _ \"example.com/scope/pkg/helper\"\n",
		"pkg/testonly/bench_test.go":     "package testonly\nimport _ \"example.com/scope/pkg/shared\"\n",
		"pkg/second/second.go":           "package second\nimport _ \"example.com/scope/pkg/first\"\n",
		"pkg/lux/cache/cache.go":         "package cache\n",
		"pkg/lux/cache/redis/go.mod":     "module example.com/scope/pkg/lux/cache/redis\n\ngo 1.27.4\n",
		"pkg/lux/cache/redis/redis.go":   "package redis\nimport _ \"embed\"\n//go:embed config.txt\nvar config string\n",
		"pkg/lux/cache/redis/config.txt": "fixture",

		"pkg/shared/testdata/production_test.go": "embedded production data",
		"pkg/helper/testdata/helper_test.go":     "embedded internal test data",
		"pkg/first/testdata/external.txt":        "embedded external test data",
	}
	for name, contents := range files {
		writeBenchmarkInputFixture(t, root, name, contents)
	}
	packages := []string{"pkg/first", "pkg/second", "pkg/copied", "pkg/onlyexternal", "pkg/helper", "pkg/testonly", "pkg/lux/cache", "pkg/lux/cache/redis"}
	got, err := listBatchInputs(root, packages)
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range packages {
		want, err := listProductionInputs(root, pkg)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got[pkg], want) {
			t.Errorf("%s inputs = %v, want %v", pkg, got[pkg], want)
		}
	}
	if !containsString(got["pkg/first"], "pkg/helper/helper.go") ||
		containsString(got["pkg/first"], "pkg/helpertarget/target.go") ||
		containsString(got["pkg/first"], "pkg/copied/copied.go") ||
		containsString(got["pkg/second"], "pkg/helper/helper.go") ||
		!containsString(got["pkg/onlyexternal"], "pkg/helper/helper.go") ||
		containsString(got["pkg/onlyexternal"], "pkg/helpertarget/target.go") ||
		!containsString(got["pkg/helper"], "pkg/helpertarget/target.go") ||
		!containsString(got["pkg/testonly"], "pkg/shared/shared.go") ||
		!containsString(got["pkg/lux/cache"], "pkg/lux/cache/redis/config.txt") {
		t.Fatalf("unexpected fixture scopes: %v", got)
	}
	if !containsString(got["pkg/helper"], "pkg/helper/testdata/helper_test.go") ||
		!containsString(got["pkg/first"], "pkg/first/testdata/external.txt") ||
		!containsString(got["pkg/second"], "pkg/shared/testdata/production_test.go") ||
		containsString(got["pkg/first"], "pkg/helper/testdata/helper_test.go") ||
		containsString(got["pkg/second"], "pkg/first/testdata/external.txt") ||
		containsString(got["pkg/first"], "pkg/first/external_test.go") {
		t.Fatalf("unexpected embedded inputs: %v", got)
	}
	selected, err := listBenchmarkInputs(root, packages)
	if err != nil || !reflect.DeepEqual(selected, got) {
		t.Fatalf("batched dependency selection = %v, error = %v, want %v", selected, err, got)
	}
	selected, err = listBenchmarkInputs(root, []string{"pkg/lux/cache"})
	want := map[string][]string{"pkg/lux/cache": got["pkg/lux/cache"]}
	if err != nil || !reflect.DeepEqual(selected, want) {
		t.Fatalf("single dependency selection = %v, error = %v, want %v", selected, err, want)
	}
}

func TestListBenchmarkInputsIdentifiesFailingPackage(t *testing.T) {
	root := scopeTestDirectory(t)
	writeBenchmarkInputFixture(t, root, "go.mod", "module example.com/scope\n\ngo 1.27.4\n")
	writeBenchmarkInputFixture(t, root, "pkg/ok/ok.go", "package ok\n")
	writeBenchmarkInputFixture(t, root, "pkg/broken/broken.go", "package broken\n")
	writeBenchmarkInputFixture(t, root, "pkg/broken/external_test.go", "package broken_test\nimport _ \"example.com/scope/missing\"\n")
	got, err := listBenchmarkInputs(root, []string{"pkg/ok", "pkg/broken"})
	if err == nil || !strings.Contains(err.Error(), "pkg/broken") || got != nil {
		t.Fatalf("inputs = %v, error = %v", got, err)
	}
}

func TestListBenchmarkInputsFallsBackForPGO(t *testing.T) {
	t.Setenv("GOFLAGS", strings.TrimSpace(os.Getenv("GOFLAGS")+" -pgo=auto"))
	root := scopeTestDirectory(t)
	writeBenchmarkInputFixture(t, root, "go.mod", "module example.com/scope\n\ngo 1.27.4\n")
	writeBenchmarkInputFixture(t, root, "pkg/shared/shared.go", "package shared\n")
	writeBenchmarkInputFixture(t, root, "pkg/first/main.go", "package main\nimport _ \"example.com/scope/pkg/shared\"\nfunc main() {}\n")
	writeBenchmarkInputFixture(t, root, "pkg/first/default.pgo", "")
	writeBenchmarkInputFixture(t, root, "pkg/second/second.go", "package second\nimport _ \"example.com/scope/pkg/shared\"\n")
	packages := []string{"pkg/first", "pkg/second"}
	if _, err := listBatchInputs(root, packages); err == nil || !strings.Contains(err.Error(), "has a build variant") {
		t.Fatalf("PGO batch error = %v", err)
	}
	inputs, err := listBenchmarkInputs(root, packages)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range packages {
		if !containsString(inputs[path], "pkg/shared/shared.go") {
			t.Fatalf("missing shared input for %s: %v", path, inputs[path])
		}
	}
}

func TestListBatchInputsRejectsInvalidWorkspace(t *testing.T) {
	root := scopeTestDirectory(t)
	packages := []string{"pkg/first", "pkg/second"}
	if _, err := listBatchInputs(root, packages); err == nil || !strings.Contains(err.Error(), "missing benchmark package pkg/first") {
		t.Fatalf("missing package error = %v", err)
	}
	for _, pkg := range packages {
		writeBenchmarkInputFixture(t, root, pkg+"/pkg.go", "package pkg\n")
	}
	if err := os.Symlink("go.work", filepath.Join(root, "go.work")); err != nil {
		t.Fatal(err)
	}
	if _, err := listBatchInputs(root, packages); err == nil || !strings.Contains(err.Error(), "go.work") {
		t.Fatalf("invalid workspace error = %v", err)
	}
	if _, err := listBenchmarkInputs(root, packages); err == nil || !strings.Contains(err.Error(), "pkg/first") || !strings.Contains(err.Error(), "go.work") {
		t.Fatalf("invalid workspace fallback error = %v", err)
	}
}

func TestParseBatchInputsRejectsUnprovenDependencies(t *testing.T) {
	const ordinary = `{"ImportPath":"example.com/scope/pkg/first","Match":["./pkg/first"]}`
	cases := []struct {
		name, input, want string
	}{
		{"invalid JSON", "{", "unexpected EOF"},
		{"missing identity", `{}`, "ambiguous go list package"},
		{"duplicate identity", ordinary + ordinary, "ambiguous go list package"},
		{"build variant", `{"ImportPath":"example.com/scope/pkg/first [variant]"}`, "has a build variant"},
		{"unexpected root", `{"ImportPath":"unexpected"}`, "unrecognized go list root"},
		{"missing argument", "", "missing go list argument ./pkg/first"},
		{"duplicate argument", ordinary + `{"ImportPath":"elsewhere","Match":["./pkg/first"]}`, "ambiguous go list argument"},
		{"missing dependency", `{"ImportPath":"example.com/scope/pkg/first","Match":["./pkg/first"],"Deps":["absent"]}`, "missing go list dependency absent"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseBatchInputs("/workspace", map[string][]string{"./pkg/first": {"pkg/first"}}, strings.NewReader(tc.input))
			if err == nil || !strings.Contains(err.Error(), tc.want) || got != nil {
				t.Fatalf("inputs = %v, error = %v, want %s", got, err, tc.want)
			}
		})
	}
}

func writeBenchmarkInputFixture(t *testing.T, root, name, contents string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	writeScopeFile(t, path, contents)
}
