package main

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestProjectServiceLayoutAmbiguity(t *testing.T) {
	enterCacheGenerationScratch(t)
	root := openPublicationTestRoot(t)
	modules := map[string][]*ast.File{"Shop": nil, "shop": nil}
	if _, err := projectServiceLayout(root, modules); err == nil || !strings.Contains(err.Error(), "differ only in case") {
		t.Fatalf("conflicting source names: %v", err)
	}
	delete(modules, "Shop")
	// Simulate a case-sensitive checkout on every operating system.
	entries, err := fs.ReadDir(fstest.MapFS{"Shop/luxo/user.go": {}, "shop/luxo/user.go": {}}, ".")
	if err != nil {
		t.Fatal(err)
	}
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
