package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	scopeCoreModule = "github.com/light-speak/luxo"
	scopeCoreZip    = "h1:0f8ijjOXN65sVXBaHsgyq+SMtZ0gWRtvbc/oqu/7W4g="
	scopeNewCoreZip = "h1:t6IemOalUAkA+THWydGd9Z6+//j1FTZ7bXsgY+b1/k4="
	scopePGZip      = "h1:361QwZja8KQ6NTqx0t5NE5oG3IWHhF5NFtvDvsSw23I="
	scopeNewPGZip   = "h1:bSMSgYj6VMsZ/LklCs9P0JlMtSWVJB7DhcOygd1Ow1s="
	scopeModSum     = "h1:S2FGarP+3iiTMhQJMBr+3ISkzn0NH5LtzGapZGNrW9k="
)

func TestScopeCommandVerifiesLocalSums(t *testing.T) {
	t.Setenv("GOENV", "off")
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOWORK", "off")
	t.Setenv("GOPROXY", "off")
	workspace := generatedScopeWorkspace(t)
	root := scopeTestDirectory(t)
	base, head := filepath.Join(root, "base"), filepath.Join(root, "head")
	writeScopeFixtureFiles(t, base, scopeChecksumFiles(workspace, scopeCoreZip, scopePGZip))
	writeScopeFixtureFiles(t, head, scopeChecksumFiles(workspace, scopeNewCoreZip, scopeNewPGZip))
	args := []string{"--verify-local-sums", base, head, "pkg/lux/pg/go.sum", "cmd/luxo/go.sum"}
	lister := func(string, []string) (map[string][]string, error) {
		t.Fatal("local checksum verification listed benchmark packages")
		return nil, nil
	}
	var output, diagnostics strings.Builder
	if code := scopeCommand(args, &output, &diagnostics, lister); code != 0 || output.Len() != 0 || diagnostics.Len() != 0 {
		t.Fatalf("valid check exited %d, output %q, diagnostics %q", code, &output, &diagnostics)
	}
	if code := scopeCommand(args[:len(args)-1], &output, &diagnostics, lister); code != 1 || output.Len() != 0 ||
		!strings.Contains(diagnostics.String(), "could not verify a local workspace checksum rebinding") {
		t.Fatalf("incomplete check exited %d, output %q, diagnostics %q", code, &output, &diagnostics)
	}
}

func TestSelectAffectedPackagesVerifiesLocalModuleZipSums(t *testing.T) {
	t.Setenv("GOENV", "off")
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOWORK", "off")
	t.Setenv("GOPROXY", "off")
	workspace := generatedScopeWorkspace(t)
	const pgSums = "pkg/lux/pg/go.sum"
	benchmarks := []string{"pkg/added", "pkg/removed", "pkg/unaffected"}
	tests := []struct {
		name   string
		mutate func(base, head map[string]string) []string
		link   string
		flags  string
		mode   string
		want   []string
	}{
		{name: "local ZIP hashes and documentation only", want: []string{}},
		{name: "manifest comments remain valid", mutate: editSharedFixtureLine("pkg/lux/pg/go.mod", "go 1.27.4", "// Candidate module.\ngo 1.27.4"), want: []string{}},
		{name: "local ZIP hashes with standard trimpath flag", flags: "-trimpath", want: []string{}},
		{name: "local ZIP hashes and production changes", mutate: func(_, _ map[string]string) []string {
			return []string{"pkg/added/head.go", "pkg/removed/base.go"}
		}, want: []string{"pkg/added", "pkg/removed"}},
		{name: "changed own manifest checksum", mutate: editFixtureLine(pgSums, scopeModSum, scopePGZip)},
		{name: "external ZIP hash alongside a local ZIP hash", mutate: editFixtureLine(pgSums, " v1.0.0 "+scopePGZip, " v1.0.0 "+scopeNewPGZip)},
		{name: "candidate version differs in a checksum", mutate: editFixtureLine(pgSums, "v1.0.0-beta.3 "+scopeNewCoreZip, "v1.0.0-beta.4 "+scopeNewCoreZip)},
		{name: "replace hash with another algorithm", mutate: editFixtureLine(pgSums, scopeNewCoreZip, "h2:"+scopeNewCoreZip[3:])},
		{name: "inconsistent ZIP digest across modules", mutate: editFixtureLine(pgSums, scopeNewCoreZip, scopeNewPGZip)},
		{name: "noncanonical base64", mutate: editFixtureLine(pgSums, "/k4=", "/k5=")},
		{name: "invalid base64", mutate: editFixtureLine(pgSums, "/k4=", "/?4=")},
		{name: "invalid hash size", mutate: editFixtureLine(pgSums, scopeNewCoreZip, "h1:YWJjZA==")},
		{name: "checksum whitespace differs too", mutate: editFixtureLine(pgSums, " "+scopeNewCoreZip, "\t"+scopeNewCoreZip)},
		{name: "identical file reported as changed", mutate: func(base, head map[string]string) []string {
			head[pgSums] = base[pgSums]
			return nil
		}},
		{name: "missing final newline", mutate: editFixtureLine(pgSums, scopeModSum+"\n", scopeModSum)},
		{name: "byte changes outside checksum fields", mutate: editFixtureLine(pgSums, scopeModSum+"\n", scopeModSum+"\r\n")},
		{name: "added sum row", mutate: editFixtureLine(pgSums, scopeModSum+"\n", scopeModSum+"\nexample.com/extra v1.0.0 "+scopePGZip+"\n")},
		{name: "duplicated entry in both files", mutate: func(base, head map[string]string) []string {
			row := scopeCoreModule + " v1.0.0-beta.3 " + scopeCoreZip + "\n"
			base[pgSums] += row
			head[pgSums] += row
			return nil
		}},
		{name: "removed sum file", mutate: func(_, head map[string]string) []string {
			delete(head, pgSums)
			return nil
		}},
		{name: "missing tracked sum despite equal input count", mutate: func(_, head map[string]string) []string {
			delete(head, pgSums)
			head["go.work.sum"] = ""
			return nil
		}},
		{name: "unnormalized changed path", mutate: func(_, _ map[string]string) []string {
			return []string{"pkg/lux/pg/../pg/go.sum"}
		}},
		{name: "sum path is symlink", link: pgSums},
		{name: "local module directory is symlink", link: "pkg/lux/pg"},
		{name: "workspace file is symlink", link: "go.work"},
		{name: "root sums changed", mutate: func(base, head map[string]string) []string {
			base["go.sum"], head["go.sum"] = base[pgSums], head[pgSums]
			return []string{"go.sum"}
		}},
		{name: "external module sums changed", mutate: func(base, head map[string]string) []string {
			base["external/go.sum"], head["external/go.sum"] = base[pgSums], head[pgSums]
			return []string{"external/go.sum"}
		}},
		{name: "unknown Go flags", flags: "-modfile=alternate.mod"},
		{name: "Go modules disabled", mode: "off"},
		{name: "manifest reported alongside sums", mutate: func(_, _ map[string]string) []string {
			return []string{"go.mod"}
		}},
		{name: "nested manifest differs", mutate: editFixtureLine("pkg/lux/pg/go.mod", "go 1.27.4", "go 1.27.3")},
		{name: "VERSION differs", mutate: func(_, head map[string]string) []string {
			head["VERSION"] = "1.0.0-beta.4\n"
			return []string{"VERSION"}
		}},
		{name: "setup scripts differ", mutate: func(_, _ map[string]string) []string {
			return []string{"scripts/setup-modules.sh"}
		}},
		{name: "benchmark compiler differs", mutate: func(_, _ map[string]string) []string {
			return []string{"scripts/benchrun/main.go"}
		}},
		{name: "benchmark compiler helper added", mutate: func(_, _ map[string]string) []string {
			return []string{"scripts/benchrun/internal/profile/compile.go"}
		}},
		{name: "benchmark compiler tests only", mutate: func(_, _ map[string]string) []string {
			return []string{"scripts/benchrun/main_test.go"}
		}, want: []string{}},
		{name: "benchmark execution profile differs", mutate: func(_, _ map[string]string) []string {
			return []string{"internal/benchlayout/profile.go"}
		}},
		{name: "benchmark execution profile tests only", mutate: func(_, _ map[string]string) []string {
			return []string{"internal/benchlayout/layout_test.go"}
		}, want: []string{}},
		{name: "workspace sums differ", mutate: func(_, head map[string]string) []string {
			head["go.work.sum"] = head[pgSums]
			return nil
		}},
		{name: "workspace differs on disk", mutate: editFixtureLine("go.work", "go 1.27.4", "go 1.27.3")},
		{name: "workspace is absent", mutate: func(base, head map[string]string) []string {
			delete(base, "go.work")
			delete(head, "go.work")
			return nil
		}},
		{name: "workspace path recorded as changed", mutate: func(_, _ map[string]string) []string {
			return []string{"go.work"}
		}},
		{name: "workspace is malformed in both revisions", mutate: editSharedFixtureLine("go.work", "go 1.27.4", "invalid")},
		{name: "workspace omits a replacement", mutate: editSharedFixtureLine("go.work", "replace "+scopeCoreModule+" v1.0.0-beta.3 => .\n", "")},
		{name: "workspace replacement uses a different version", mutate: editSharedFixtureLine("go.work", scopeCoreModule+" v1.0.0-beta.3 => .", scopeCoreModule+" v1.0.0-beta.1 => .")},
		{name: "workspace replaces from outside checkout", mutate: editSharedFixtureLine("go.work", scopeCoreModule+" v1.0.0-beta.3 => .", scopeCoreModule+" v1.0.0-beta.3 => ../../other")},
		{name: "workspace changes the toolchain", mutate: editSharedFixtureLine("go.work", "go 1.27.4", "go 1.27.4\n\ntoolchain go1.27.4")},
		{name: "workspace uses a different checkout", mutate: editSharedFixtureLine("go.work", "./pkg/lux/pg\n", "../another\n")},
		{name: "workspace has another module", mutate: editSharedFixtureLine("go.work", "use (\n", "use (\n\t../foreign\n")},
		{name: "workspace also replaces a third-party module", mutate: editSharedFixtureLine("go.work", "go 1.27.4\n", "go 1.27.4\n\nreplace example.com/dep => ./other\n")},
		{name: "same manifests name someone else's module", mutate: editSharedFixtureLine("pkg/lux/pg/go.mod", "module "+scopeCoreModule+"/pkg/lux/pg", "module example.com/foreign")},
		{name: "invalid manifest directive", mutate: editSharedFixtureLine("pkg/lux/pg/go.mod", "go 1.27.4", "invalid")},
		{name: "dependency graph unavailable", mutate: editSharedFixtureLine("pkg/lux/pg/go.mod", "require ", "require example.invalid/benchscope-unavailable v1.0.0\nrequire ")},
		{name: "module manifest redirects to another directory", mutate: editSharedFixtureLine("pkg/lux/pg/go.mod", "require ", "replace example.com/dep => ../other\nrequire ")},
		{name: "vendored workspace", mutate: func(_, head map[string]string) []string {
			head["vendor/modules.txt"] = ""
			return nil
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := scopeTestDirectory(t)
			t.Setenv("GOFLAGS", tc.flags)
			t.Setenv("GO111MODULE", tc.mode)
			baseFiles, headFiles := scopeChecksumFiles(workspace, scopeCoreZip, scopePGZip), scopeChecksumFiles(workspace, scopeNewCoreZip, scopeNewPGZip)
			changed := []string{pgSums, "cmd/luxo/go.sum", "README.md"}
			if tc.mutate != nil {
				changed = append(changed, tc.mutate(baseFiles, headFiles)...)
			}
			base, head := filepath.Join(root, "base"), filepath.Join(root, "head")
			writeScopeFixtureFiles(t, base, baseFiles)
			writeScopeFixtureFiles(t, head, headFiles)
			if tc.link != "" {
				replaceScopeFixtureWithSymlink(t, head, tc.link)
			}
			verifyChecksumScope(t, base, head, changed, benchmarks, tc.want)
		})
	}
}

func TestSelectAffectedPackagesKeepsTestEmbedWithLocalModuleZipSums(t *testing.T) {
	t.Setenv("GOENV", "off")
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOWORK", "off")
	t.Setenv("GOPROXY", "off")
	root, workspace := scopeTestDirectory(t), generatedScopeWorkspace(t)
	base, head := filepath.Join(root, "base"), filepath.Join(root, "head")
	const corpus = "pkg/parser/testdata/compiler-demo-v2.luxo"
	benchmark := `package parser
import (_ "embed"; "testing")
//go:embed testdata/compiler-demo-v2.luxo
var corpus string
func BenchmarkParseDemoFileV2(b *testing.B) { b.SetBytes(int64(len(corpus))) }
`
	for _, revision := range []struct{ path, zip, content string }{
		{base, scopeCoreZip, "model First { id: Int }\n"},
		{head, scopeNewCoreZip, "model Second { id: Int }\n"},
	} {
		files := scopeChecksumFiles(workspace, revision.zip, scopePGZip)
		files["pkg/parser/parser.go"] = "package parser\n"
		files["pkg/parser/parser_test.go"] = benchmark
		files["pkg/consumer/consumer.go"] = "package consumer\nimport _ \"" + scopeCoreModule + "/pkg/parser\"\n"
		files[corpus] = revision.content
		writeScopeFixtureFiles(t, revision.path, files)
	}
	changed := []string{corpus, "pkg/lux/pg/go.sum", "cmd/luxo/go.sum"}
	packages := []string{"pkg/consumer", "pkg/parser"}
	got, err := selectAffectedPackages(base, head, changed, packages, listBenchmarkInputs)
	if want := []string{"pkg/parser"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("affected = %v, error = %v, want %v", got, err, want)
	}
}

func verifyChecksumScope(t *testing.T, base, head string, changed, benchmarks, want []string) {
	t.Helper()
	var checked []string
	lister := func(root string, _ []string) (map[string][]string, error) {
		checked = append(checked, root)
		if root == base {
			return map[string][]string{"pkg/removed": {"pkg/removed/base.go"}}, nil
		}
		return map[string][]string{"pkg/added": {"pkg/added/head.go"}}, nil
	}
	var wantChecked []string
	if want == nil {
		want = benchmarks
	} else {
		wantChecked = []string{base, head}
		if len(want) == 0 {
			want = nil
		}
	}
	got, err := selectAffectedPackages(base, head, changed, benchmarks, lister)
	if err != nil || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(checked, wantChecked) {
		t.Fatalf("affected = %v, revisions checked = %v, error = %v, want %v with revisions %v", got, checked, err, want, wantChecked)
	}
}

func generatedScopeWorkspace(t *testing.T) string {
	t.Helper()
	root := scopeTestDirectory(t)
	writeScopeFixtureFiles(t, root, scopeChecksumFiles("", scopeCoreZip, scopePGZip))
	cmd := exec.Command("sh", "../setup-modules.sh", root)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("setup modules: %v\n%s", err, output)
	}
	data, err := os.ReadFile(filepath.Join(root, "go.work"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func scopeChecksumFiles(workspace, coreZip, pgZip string) map[string]string {
	const version = " v1.0.0-beta.3"
	const pg = scopeCoreModule + "/pkg/lux/pg"
	coreSums := scopeCoreModule + version + " " + coreZip + "\n" +
		scopeCoreModule + version + "/go.mod " + scopeModSum + "\n"
	files := map[string]string{
		"VERSION":           "1.0.0-beta.3\n",
		"go.mod":            "module " + scopeCoreModule + "\n\ngo 1.27.4\n",
		"pkg/lux/pg/go.mod": "module " + pg + "\n\ngo 1.27.4\n\nrequire " + scopeCoreModule + version + "\n",
		"pkg/lux/pg/go.sum": "example.com/dep v1.0.0 " + scopePGZip + "\n" + coreSums,
		"cmd/luxo/go.mod":   "module " + scopeCoreModule + "/cmd/luxo\n\ngo 1.27.4\n\nrequire " + pg + version + "\n",
		"cmd/luxo/go.sum":   coreSums + pg + version + " " + pgZip + "\n" + pg + version + "/go.mod " + scopeModSum + "\n",
	}
	if workspace != "" {
		files["go.work"] = workspace
	}
	return files
}

func writeScopeFixtureFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, data := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		writeScopeFile(t, path, data)
	}
}

func editFixtureLine(path, before, after string) func(base, head map[string]string) []string {
	return func(_, head map[string]string) []string {
		head[path] = strings.Replace(head[path], before, after, 1)
		return nil
	}
}

func editSharedFixtureLine(path, before, after string) func(base, head map[string]string) []string {
	return func(base, head map[string]string) []string {
		for _, files := range []map[string]string{base, head} {
			files[path] = strings.Replace(files[path], before, after, 1)
		}
		return nil
	}
}

func replaceScopeFixtureWithSymlink(t *testing.T, root, name string) {
	t.Helper()
	path := filepath.Join(root, name)
	moved := filepath.Join(filepath.Dir(root), "linked")
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	target, err := filepath.Abs(moved)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}
