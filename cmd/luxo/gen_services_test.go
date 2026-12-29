package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
)

func TestGenKeepsActiveServiceDirectoryLinks(t *testing.T) {
	const resolver = "package resolver\n\nimport luxo \"example.com/generated/service/shop/luxo\"\n\nfunc Setup(app *luxo.App) {}\n"
	tests := []struct {
		name  string
		setup func(*testing.T) string
	}{
		{"relative active alias", func(t *testing.T) string {
			const path = "service/shop/resolver/resolver.go"
			writeCoverageFile(t, path, resolver)
			makePublicationSymlink(t, "shop", "service/alias")
			return path
		}},
		{"absolute active alias", func(t *testing.T) string {
			const path = "service/shop/resolver/resolver.go"
			writeCoverageFile(t, path, resolver)
			root := openPublicationTestRoot(t)
			makePublicationSymlink(t, filepath.Join(root.Name(), "service", "shop"), "service/alias")
			return path
		}},
		{"absolute service directory", func(t *testing.T) string {
			const path = "backing/shop/resolver/resolver.go"
			writeCoverageFile(t, path, resolver)
			root := openPublicationTestRoot(t)
			makePublicationSymlink(t, filepath.Join(root.Name(), "backing"), "service")
			return path
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			writeGlobalGenerationProject(t, map[string]string{"shop/main": "api quantity(): Int { return 7 }"})
			path := test.setup(t)
			for pass := 1; pass <= 2; pass++ {
				if _, _, err := generateProject(t.Context(), io.Discard, generationOptions{}); err != nil {
					t.Errorf("gen pass %d: %v", pass, err)
				}
				if err := checkGeneratedFiles(t.Context()); err != nil {
					t.Errorf("gen --check pass %d: %v", pass, err)
				}
			}
			assertPublicationContent(t, path, resolver)
		})
	}
}

func TestExactServiceDirectoriesNeedNoLayout(t *testing.T) {
	modules := make(map[string][]*ast.File)
	var entries []string
	for i := range 16 {
		name := fmt.Sprintf("worker%02d", i)
		modules[name] = nil
		entries = append(entries, name)
	}
	// Missing directories are checked separately when planning generated files.
	for _, dirs := range [][]string{nil, entries[:15], entries} {
		var got *codegen.ServiceLayout
		var err error
		allocs := testing.AllocsPerRun(20, func() { got, err = matchServiceDirectories(nil, modules, dirs) })
		if err != nil || got != nil || allocs != 0 {
			t.Fatalf("%d directories: layout=%+v err=%v allocs=%v", len(dirs), got, err, allocs)
		}
	}
	for _, dirs := range [][]string{{entries[0], entries[0]}, {entries[0], entries[1], entries[0]}} {
		if _, err := matchServiceDirectories(nil, modules, dirs); err == nil || !strings.Contains(err.Error(), "ambiguous service directories") {
			t.Fatalf("missed duplicate %q: %v", dirs, err)
		}
	}
	modules["Worker00"] = nil
	if _, err := matchServiceDirectories(nil, modules, entries); err == nil || !strings.Contains(err.Error(), "differ only in case") {
		t.Fatalf("missed source spelling conflict: %v", err)
	}
}

func TestProjectServiceLayoutAmbiguity(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	modules := map[string][]*ast.File{"Shop": nil, "shop": nil}
	if _, err := projectServiceLayout(root, modules); err == nil || !strings.Contains(err.Error(), "differ only in case") {
		t.Fatalf("conflicting source names: %v", err)
	}
	delete(modules, "Shop")
	// Simulate a case-sensitive checkout on every operating system.
	entries := []string{"Shop", "shop"}
	if _, err := matchServiceDirectories(root, modules, entries); err == nil || !strings.Contains(err.Error(), "ambiguous service directories") {
		t.Fatalf("conflicting physical directories: %v", err)
	}
	writeCoverageFile(t, "service", "blocked")
	if _, err := projectServiceLayout(root, modules); err == nil {
		t.Fatal("a file cannot hold service modules")
	}
}

func TestGenDetachedServiceRefusesUnreadableOrEscapingOutputs(t *testing.T) {
	for _, tc := range []struct{ label, path string }{
		{"service root", "service"},
		{"directory", "service/old/luxo"},
		{"file", "service/old/luxo/model.gen.go"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if os.Geteuid() <= 0 {
				t.Skip("requires unprivileged Unix file permissions")
			}
			enterCacheGenerationScratch(t)
			root := openPublicationTestRoot(t)
			writeCoverageFile(t, "service/old/luxo/model.gen.go", "package old\n")
			restrictCoveragePath(t, tc.path, 0)
			if _, err := projectServiceLayout(root, nil); !errors.Is(err, fs.ErrPermission) {
				t.Fatalf("ignored inaccessible path: %v", err)
			}
		})
	}
	t.Run("link outside project", func(t *testing.T) {
		enterCacheGenerationScratch(t)
		root := openPublicationTestRoot(t)
		if err := os.MkdirAll("service/old/luxo", 0700); err != nil {
			t.Fatal(err)
		}
		makePublicationSymlink(t, "../../../../target", "service/old/luxo/app.gen.go")
		if _, err := projectServiceLayout(root, nil); err == nil || !strings.Contains(err.Error(), "app.gen.go") {
			t.Fatalf("escaped generation root: %v", err)
		}
	})
}

func TestProjectServiceLayoutDirectoryBoundaries(t *testing.T) {
	t.Run("reserved package name", func(t *testing.T) {
		enterCacheGenerationScratch(t)
		entries := []string{"con"}
		if _, err := matchServiceDirectories(openPublicationTestRoot(t), map[string][]*ast.File{"Con": nil}, entries); err == nil || !strings.Contains(err.Error(), "invalid Go service directory") {
			t.Fatalf("accepted a reserved package directory: %v", err)
		}
	})
	t.Run("service directory outside project", func(t *testing.T) {
		enterCacheGenerationScratch(t)
		makePublicationSymlink(t, "../other", "service")
		if _, err := projectServiceLayout(openPublicationTestRoot(t), nil); err == nil || !strings.Contains(err.Error(), "project file") {
			t.Fatalf("service root was not checked: %v", err)
		}
	})
	t.Run("unrelated file link", func(t *testing.T) {
		enterCacheGenerationScratch(t)
		writeCoverageFile(t, "service/README", "unrelated")
		makePublicationSymlink(t, "README", "service/readme-link")
		if _, err := projectServiceLayout(openPublicationTestRoot(t), nil); err != nil {
			t.Fatalf("unrelated file link rejected: %v", err)
		}
	})
	t.Run("unresolvable active directory", func(t *testing.T) {
		enterCacheGenerationScratch(t)
		writeCoverageFile(t, "service/old/luxo/item.gen.go", publicationTestGeneratedHeader)
		makePublicationSymlink(t, "../../other", "service/shop")
		if _, err := projectServiceLayout(openPublicationTestRoot(t), map[string][]*ast.File{"shop": nil}); err == nil || !strings.Contains(err.Error(), "project file") {
			t.Fatalf("expected resolution error instead of an obsolete service: %v", err)
		}
	})
}

func TestProjectServiceLayoutReadsOnlyUnmatchedNames(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	if _, err := serviceDirectories(root, "missing", nil); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing observed directory: %v", err)
	}
	writeCoverageFile(t, "plain", "not a directory")
	if _, err := serviceDirectories(root, "plain", nil); err == nil {
		t.Fatal("read package names from a regular file")
	}
	writeCoverageFile(t, "service/shop/README", "existing")
	writeCoverageFile(t, "service/Summary", "notes")
	layout, err := projectServiceLayout(root, map[string][]*ast.File{"Shop": nil, "summary": nil})
	if err != nil || layout.Directory("Shop") != "shop" || layout.Directory("summary") != "summary" {
		t.Fatalf("case-only module rename confused with unrelated files: %v, %v", layout, err)
	}
	if os.Geteuid() <= 0 {
		return
	}
	restrictCoveragePath(t, "service", 0400)
	if _, err := serviceDirectories(root, "service", nil); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("missing error for inaccessible entry: %v", err)
	}
}
