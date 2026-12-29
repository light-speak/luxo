package main

import (
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestMainSelectsAffectedPackagesAndPropagatesStatus(t *testing.T) {
	dir := scopeTestDirectory(t)
	files, inventory := filepath.Join(dir, "files"), filepath.Join(dir, "packages")
	writeScopeFile(t, files, "scripts/benchscope/main.go\n")
	writeScopeFile(t, inventory, "scripts/benchscope\npkg/token\n")
	output, err := os.Create(filepath.Join(dir, "output"))
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	args, stdout, stderr, exit := os.Args, os.Stdout, os.Stderr, exitScope
	defer func() { os.Args, os.Stdout, os.Stderr, exitScope = args, stdout, stderr, exit }()
	os.Stdout, os.Stderr = output, output
	var statuses []int
	exitScope = func(status int) { statuses = append(statuses, status) }
	os.Args = []string{"benchscope", "../..", "../..", files, inventory}
	main()
	os.Args = os.Args[:1]
	main()
	got, err := os.ReadFile(output.Name())
	if err != nil || !reflect.DeepEqual(statuses, []int{0, 1}) || !strings.HasPrefix(string(got), "scripts/benchscope\nusage: benchscope ") {
		t.Fatalf("statuses=%v output=%q error=%v", statuses, got, err)
	}
}

func TestSelectAffectedPackages(t *testing.T) {
	tests := []struct {
		name       string
		changed    []string
		benchmarks []string
		base       map[string][]string
		head       map[string][]string
		want       []string
	}{
		{
			name:       "direct production change",
			changed:    []string{"pkg/lux/codec/codec.go"},
			benchmarks: []string{"pkg/lux/codec", "pkg/parser"},
			base: map[string][]string{
				"pkg/lux/codec": {"pkg/lux/codec/codec.go"},
				"pkg/parser":    {"pkg/parser/parser.go"},
			},
			want: []string{"pkg/lux/codec"},
		},
		{
			name:       "transitive dependency change",
			changed:    []string{"pkg/token/token.go"},
			benchmarks: []string{"pkg/lexer", "pkg/lux/codec"},
			base: map[string][]string{
				"pkg/lexer":     {"pkg/lexer/lexer.go", "pkg/token/token.go"},
				"pkg/lux/codec": {"pkg/lux/codec/codec.go"},
			},
			want: []string{"pkg/lexer"},
		},
		{
			name:       "added and removed production inputs",
			changed:    []string{"pkg/codegen/removed.go", "pkg/semantic/added.go"},
			benchmarks: []string{"pkg/codegen", "pkg/semantic"},
			base: map[string][]string{
				"pkg/codegen":  {"pkg/codegen/removed.go"},
				"pkg/semantic": {"pkg/semantic/analyzer.go"},
			},
			head: map[string][]string{
				"pkg/codegen":  {"pkg/codegen/generator.go"},
				"pkg/semantic": {"pkg/semantic/analyzer.go", "pkg/semantic/added.go"},
			},
			want: []string{"pkg/codegen", "pkg/semantic"},
		},
		{
			name:       "test-only files do not affect production scope",
			changed:    []string{"pkg/lux/codec/protocol_conformance_test.go", "pkg/lux/codec/testdata/protocol-v1.json"},
			benchmarks: []string{"pkg/lux/codec"},
			base:       map[string][]string{"pkg/lux/codec": {"pkg/lux/codec/codec.go"}},
			want:       nil,
		},
		{
			name:       "module dependency change runs every benchmark",
			changed:    []string{"go.mod"},
			benchmarks: []string{"pkg/parser", "pkg/lux/codec"},
			want:       []string{"pkg/lux/codec", "pkg/parser"},
		},
		{
			name:       "adapter dependency change runs every benchmark",
			changed:    []string{"pkg/lux/pg/go.mod"},
			benchmarks: []string{"pkg/parser", "pkg/lux/pg"},
			want:       []string{"pkg/lux/pg", "pkg/parser"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			lister := fakeDependencyLister(test.base, test.head, nil)
			got, err := selectAffectedPackages("base", "head", test.changed, test.benchmarks, lister)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("affected packages = %v, want %v", got, test.want)
			}
		})
	}
}

func TestSelectAffectedPackagesRejectsDependencyListingFailure(t *testing.T) {
	tests := []struct {
		name     string
		failRoot string
		wantRoot string
	}{
		{name: "base", failRoot: "base", wantRoot: "base revision"},
		{name: "head", failRoot: "head", wantRoot: "head revision"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			lister := func(root string, packages []string) (map[string][]string, error) {
				if root == test.failRoot {
					return nil, errors.New(packages[0] + ": list failure")
				}
				return nil, nil
			}
			_, err := selectAffectedPackages("base", "head", []string{"pkg/parser/parser.go"}, []string{"pkg/parser"}, lister)
			if err == nil || !strings.Contains(err.Error(), "pkg/parser") || !strings.Contains(err.Error(), test.wantRoot) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestSelectAffectedPackagesSkipsEmptyInventory(t *testing.T) {
	lister := func(string, []string) (map[string][]string, error) {
		t.Fatal("dependency lister called for empty inventory")
		return nil, nil
	}
	got, err := selectAffectedPackages("base", "head", []string{"pkg/file.go"}, nil, lister)
	if err != nil || len(got) != 0 {
		t.Fatalf("affected packages = %v, error = %v", got, err)
	}
}

func TestParseProductionInputs(t *testing.T) {
	root := filepath.Clean("/workspace/revision")
	input := strings.Join([]string{
		`{"ImportPath":"example/pkg","Dir":"/workspace/revision/pkg","GoFiles":["main.go","ignored_test.go"],"CFiles":["fast.c"],"EmbedFiles":["assets/schema.bin"]}`,
		`{"ImportPath":"example/pkg [example/pkg.test]","ForTest":"example/pkg","Dir":"/workspace/revision/pkg","GoFiles":["main.go","main_test.go"]}`,
		`{"ImportPath":"example/pkg.test","Dir":"/workspace/revision/pkg","GoFiles":["_testmain.go"]}`,
		`{"ImportPath":"external/pkg","Dir":"/go/pkg/mod/external/pkg","GoFiles":["external.go"]}`,
	}, "\n")

	got, err := parseProductionInputs(root, strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"pkg/assets/schema.bin", "pkg/fast.c", "pkg/main.go"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("production inputs = %v, want %v", got, want)
	}
}

func TestParseProductionInputsRejectsInvalidJSON(t *testing.T) {
	if _, err := parseProductionInputs("root", strings.NewReader("{")); err == nil {
		t.Fatal("invalid JSON error = nil")
	}
}

func TestListProductionInputs(t *testing.T) {
	inputs, err := listProductionInputs(filepath.Join("..", ".."), "scripts/benchscope")
	if err != nil {
		t.Fatal(err)
	}
	if !containsString(inputs, "scripts/benchscope/main.go") {
		t.Fatalf("production inputs = %v", inputs)
	}
	if containsString(inputs, "scripts/benchscope/main_test.go") {
		t.Fatalf("test input leaked into production inputs: %v", inputs)
	}
}

func TestListProductionInputsRejectsInvalidRoot(t *testing.T) {
	if _, err := listProductionInputs("missing-root", "pkg/parser"); err == nil {
		t.Fatal("invalid root error = nil")
	}
}

func TestListProductionInputsRejectsRemovedWorkingDirectory(t *testing.T) {
	directory, err := filepath.Abs(scopeTestDirectory(t))
	if err != nil {
		t.Fatal(err)
	}
	working := filepath.Join(directory, "working")
	if err := os.Mkdir(working, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(working)
	if err := os.Remove(working); err != nil {
		t.Fatal(err)
	}
	inputs, err := listProductionInputs(".", "pkg/parser")
	if !errors.Is(err, os.ErrNotExist) || inputs != nil {
		t.Fatalf("removed working directory: inputs=%v error=%v", inputs, err)
	}
	batch, err := listBatchInputs(".", []string{"pkg/parser", "pkg/lexer"})
	if !errors.Is(err, os.ErrNotExist) || batch != nil {
		t.Fatalf("removed working directory: batched inputs=%v error=%v", batch, err)
	}
	if output := moduleGoOutput(".", []string{"mod", "graph"}); output != nil {
		t.Fatalf("missing absolute module directory returned graph: %v", output)
	}
	if inputs := zipProofInputs("."); inputs != nil {
		t.Fatalf("missing absolute module directory returned checksum inputs: %v", inputs)
	}
	if matchesLocalWorkspace(".\x00", nil, "v1.0.0-beta.3") {
		t.Fatal("missing absolute module directory matched the expected workspace")
	}
}

func TestRunScopeWritesSortedAffectedPackages(t *testing.T) {
	directory := scopeTestDirectory(t)
	changedPath := filepath.Join(directory, "changed.txt")
	benchmarksPath := filepath.Join(directory, "benchmarks.txt")
	writeScopeFile(t, changedPath, "pkg/token/token.go\n")
	writeScopeFile(t, benchmarksPath, "pkg/parser\npkg/lexer\n")
	lister := fakeDependencyLister(
		map[string][]string{
			"pkg/parser": {"pkg/parser/parser.go", "pkg/token/token.go"},
			"pkg/lexer":  {"pkg/lexer/lexer.go", "pkg/token/token.go"},
		},
		nil,
		nil,
	)
	var output strings.Builder

	if err := runScope([]string{"base", "head", changedPath, benchmarksPath}, &output, lister); err != nil {
		t.Fatal(err)
	}
	if got, want := output.String(), "pkg/lexer\npkg/parser\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestRunScopeRejectsInvalidInputs(t *testing.T) {
	directory := scopeTestDirectory(t)
	emptyPath := filepath.Join(directory, "empty.txt")
	writeScopeFile(t, emptyPath, "")

	if err := runScope(nil, io.Discard, fakeDependencyLister(nil, nil, nil)); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("usage error = %v", err)
	}
	if err := runScope([]string{"base", "head", "missing", emptyPath}, io.Discard, fakeDependencyLister(nil, nil, nil)); err == nil {
		t.Fatal("missing changed-files error = nil")
	}
	if err := runScope([]string{"base", "head", emptyPath, "missing"}, io.Discard, fakeDependencyLister(nil, nil, nil)); err == nil {
		t.Fatal("missing benchmark-packages error = nil")
	}
}

func TestRunScopeReportsOutputFailure(t *testing.T) {
	directory := scopeTestDirectory(t)
	changedPath := filepath.Join(directory, "changed.txt")
	benchmarksPath := filepath.Join(directory, "benchmarks.txt")
	writeScopeFile(t, changedPath, "go.sum\n")
	writeScopeFile(t, benchmarksPath, "pkg/parser\n")

	err := runScope([]string{"base", "head", changedPath, benchmarksPath}, failingWriter{}, fakeDependencyLister(nil, nil, nil))
	if err == nil || !strings.Contains(err.Error(), "write affected package") {
		t.Fatalf("error = %v", err)
	}
}

func TestRunScopeReportsDependencyListingFailure(t *testing.T) {
	directory := scopeTestDirectory(t)
	changedPath := filepath.Join(directory, "changed.txt")
	benchmarksPath := filepath.Join(directory, "benchmarks.txt")
	writeScopeFile(t, changedPath, "pkg/parser/parser.go\n")
	writeScopeFile(t, benchmarksPath, "pkg/parser\n")

	err := runScope([]string{"base", "head", changedPath, benchmarksPath}, io.Discard, fakeDependencyLister(nil, nil, errors.New("list failure")))
	if err == nil || !strings.Contains(err.Error(), "list failure") {
		t.Fatalf("error = %v", err)
	}
}

func TestScopeCommandReturnsProcessStatus(t *testing.T) {
	directory := scopeTestDirectory(t)
	changedPath := filepath.Join(directory, "changed.txt")
	benchmarksPath := filepath.Join(directory, "benchmarks.txt")
	writeScopeFile(t, changedPath, "go.mod\n")
	writeScopeFile(t, benchmarksPath, "pkg/parser\n")
	lister := fakeDependencyLister(nil, nil, nil)

	if code := scopeCommand([]string{"base", "head", changedPath, benchmarksPath}, io.Discard, io.Discard, lister); code != 0 {
		t.Fatalf("success status = %d", code)
	}
	var errorOutput strings.Builder
	if code := scopeCommand(nil, io.Discard, &errorOutput, lister); code != 1 {
		t.Fatalf("error status = %d", code)
	}
	if !strings.Contains(errorOutput.String(), "usage") {
		t.Fatalf("error output = %q", errorOutput.String())
	}
}

func TestReadLinesReportsScannerFailure(t *testing.T) {
	directory := scopeTestDirectory(t)
	path := filepath.Join(directory, "large.txt")
	writeScopeFile(t, path, strings.Repeat("x", 70*1024))
	if _, err := readLines(path); err == nil {
		t.Fatal("scanner error = nil")
	}
}

func fakeDependencyLister(base, head map[string][]string, listError error) dependencyLister {
	return func(root string, _ []string) (map[string][]string, error) {
		if listError != nil {
			return nil, listError
		}
		if root == "head" && head != nil {
			return head, nil
		}
		return base, nil
	}
}

func scopeTestDirectory(t *testing.T) string {
	t.Helper()
	root := filepath.Join("..", "..", ".tmp")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	directory, err := os.MkdirTemp(root, "benchscope-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanRoot := filepath.Clean(root) + string(filepath.Separator)
		if !strings.HasPrefix(filepath.Clean(directory), cleanRoot) {
			t.Fatalf("refusing to clean unexpected directory %s", directory)
		}
		if err := os.RemoveAll(directory); err != nil {
			t.Errorf("clean test directory: %v", err)
		}
	})
	return directory
}

func writeScopeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("write failure")
}

func TestSelectAffectedPackagesNarrowsOnlyVerifiedRootIndirectMarkers(t *testing.T) {
	t.Setenv("GOFLAGS", "-trimpath")
	const indirect = `module example.com/root

go 1.27.4

require example.com/leaf v1.0.0
require example.com/dep v1.0.0 // indirect

replace example.com/dep => ./dep
replace example.com/leaf => ./leaf
`
	const direct = `module example.com/root

go 1.27.4

require (
	example.com/dep v1.0.0
	example.com/leaf v1.0.0
)

replace example.com/dep => ./dep
replace example.com/leaf => ./leaf
`
	tests := []struct {
		name      string
		headMod   string
		extra     string
		headFiles map[string]string
		goFlags   string
		workspace string
		narrow    bool
	}{
		{name: "same module graph and root directives", headMod: direct, narrow: true},
		{name: "same selected workspace", headMod: direct, workspace: "go 1.27.4\n\nuse .\n", narrow: true},
		{name: "both workspace inputs invalid", headMod: direct, workspace: "invalid_workspace\n"},
		{name: "unsupported require comment", headMod: strings.Replace(direct, "dep v1.0.0", "dep v1.0.0 // other", 1)},
		{name: "unterminated require block", headMod: "module example.com/root\n\nrequire (\nexample.com/dep v1.0.0\n"},
		{name: "unreadable dependency sums", headMod: direct, headFiles: map[string]string{"go.sum/nested": "not a sum file\n"}},
		{name: "version changed", headMod: strings.Replace(direct, "dep v1.0.0", "dep v1.1.0", 1)},
		{name: "go directive changed", headMod: strings.Replace(direct, "go 1.27.4", "go 1.27.3", 1)},
		{name: "other directive changed", headMod: direct + "\nexclude example.com/leaf v1.2.0\n"},
		{name: "malformed go.mod", headMod: direct + "\nunknown_directive\n"},
		{name: "duplicate requirement", headMod: direct + "\nrequire example.com/dep v1.0.0\n"},
		{name: "no marker changed", headMod: indirect},
		{name: "nested module changed", headMod: direct, extra: "dep/go.mod"},
		{name: "dependency sums changed", headMod: direct, headFiles: map[string]string{"go.sum": "unmatched\n"}},
		{name: "workspace differs", headMod: direct, headFiles: map[string]string{"go.work": "go 1.27.4\nuse .\n"}},
		{name: "workspace sums differ", headMod: direct, headFiles: map[string]string{"go.work.sum": "unmatched\n"}},
		{name: "vendor can affect effective scope", headMod: direct, headFiles: map[string]string{"vendor/modules.txt": ""}},
		{name: "unknown Go flags", headMod: direct, goFlags: "-modfile=alternate.mod"},
		{name: "non-require source changes", headMod: direct + "// unrelated comment\n"},
		{name: "changed graph at same selected versions", headMod: direct, headFiles: map[string]string{
			"dep/go.mod": "module example.com/dep\n\ngo 1.27.4\n\nrequire example.com/leaf v1.0.0\n",
		}},
		{name: "module graph unavailable", headMod: direct, headFiles: map[string]string{"dep/go.mod": "invalid\n"}},
	}
	benchmarks := []string{"pkg/lux/codec", "pkg/parser"}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if test.goFlags != "" {
				t.Setenv("GOFLAGS", test.goFlags)
			}
			if test.workspace != "" {
				t.Setenv("GOENV", "off")
				t.Setenv("GOFLAGS", "")
			}
			dir := scopeTestDirectory(t)
			base, head := filepath.Join(dir, "base"), filepath.Join(dir, "head")
			for root, mod := range map[string]string{base: indirect, head: test.headMod} {
				for name, data := range map[string]string{
					"go.mod": mod, "dep/go.mod": "module example.com/dep\n\ngo 1.27.4\n",
					"leaf/go.mod": "module example.com/leaf\n\ngo 1.27.4\n",
				} {
					file := filepath.Join(root, name)
					if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
						t.Fatal(err)
					}
					writeScopeFile(t, file, data)
				}
				if test.workspace != "" {
					writeScopeFile(t, filepath.Join(root, "go.work"), test.workspace)
				}
			}
			for name, data := range test.headFiles {
				file := filepath.Join(head, name)
				if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
					t.Fatal(err)
				}
				writeScopeFile(t, file, data)
			}

			changed := []string{"go.mod", "pkg/shared/old.go", "pkg/shared/new.go"}
			if test.extra != "" {
				changed = append(changed, test.extra)
			}
			calls := 0
			lister := func(root string, packages []string) (map[string][]string, error) {
				calls++
				if !reflect.DeepEqual(packages, benchmarks) {
					t.Fatalf("queried %v, want %v", packages, benchmarks)
				}
				file := "pkg/shared/new.go"
				if root == base {
					file = "pkg/shared/old.go"
				}
				return map[string][]string{
					"pkg/parser":    {file},
					"pkg/lux/codec": {"pkg/lux/codec/codec.go"},
				}, nil
			}
			want, wantCalls := benchmarks, 0
			if test.narrow {
				want, wantCalls = []string{"pkg/parser"}, 2
			}
			got, err := selectAffectedPackages(base, head, changed, benchmarks, lister)
			if err != nil || !reflect.DeepEqual(got, want) || calls != wantCalls {
				t.Fatalf("affected = %v, closure calls = %d, error = %v, want %v with %d calls", got, calls, err, want, wantCalls)
			}
		})
	}
}

func TestModuleGoOutputRejectsIncompleteEvidence(t *testing.T) {
	dir := scopeTestDirectory(t)
	writeScopeFile(t, filepath.Join(dir, "go.mod"), "module example.com/scope\n\ngo 1.27.4\n")
	t.Setenv("GOENV", "off")
	t.Setenv("GOFLAGS", "")
	if output := moduleGoOutput(dir+"\x00", []string{"mod", "graph"}); output != nil {
		t.Fatalf("invalid workspace yielded module graph: %v", output)
	}
	if output := moduleGoOutput(dir, []string{"mod", "edit", "-fmt"}); output != nil {
		t.Fatalf("a silent Go command yielded module graph evidence: %v", output)
	}
}

func TestIndirectMarkerProofDoesNotWriteWorkspaceSums(t *testing.T) {
	dir, err := filepath.Abs(scopeTestDirectory(t))
	if err != nil {
		t.Fatal(err)
	}
	proxy := filepath.Join(dir, "proxy")
	version := filepath.Join(proxy, "example.com", "benchscope-dependency", "@v")
	if err := os.MkdirAll(version, 0o700); err != nil {
		t.Fatal(err)
	}
	writeScopeFile(t, filepath.Join(version, "v1.0.0.mod"), "module example.com/benchscope-dependency\n\ngo 1.27.4\n")
	writeScopeFile(t, filepath.Join(version, "v1.0.0.info"), `{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}`)
	proxyPath := filepath.ToSlash(proxy)
	if !strings.HasPrefix(proxyPath, "/") {
		proxyPath = "/" + proxyPath
	}
	t.Setenv("GOENV", "off")
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOPROXY", (&url.URL{Scheme: "file", Path: proxyPath}).String())
	t.Setenv("GOMODCACHE", filepath.Join(dir, "module-cache"))
	t.Setenv("GOSUMDB", "off")

	base, head := filepath.Join(dir, "base"), filepath.Join(dir, "head")
	for _, arm := range []string{base, head} {
		if err := os.Mkdir(arm, 0o700); err != nil {
			t.Fatal(err)
		}
		mod := "module example.com/root\n\ngo 1.27.4\n\nrequire example.com/benchscope-dependency v1.0.0"
		if arm == base {
			mod += " // indirect"
		}
		writeScopeFile(t, filepath.Join(arm, "go.mod"), mod+"\n")
		writeScopeFile(t, filepath.Join(arm, "go.work"), "go 1.27.4\n\nuse .\n")
	}

	equivalent := onlyIndirectMarkersChanged(base, head)
	for _, arm := range []string{base, head} {
		for _, name := range []string{"go.sum", "go.work.sum"} {
			if _, err := os.Stat(filepath.Join(arm, name)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("read-only module proof created %s in %s: %v", name, filepath.Base(arm), err)
			}
		}
	}
	if !equivalent {
		t.Error("unchanged module graph did not preserve the affected scope")
	}
}
