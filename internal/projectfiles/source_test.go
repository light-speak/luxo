package projectfiles

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMarkerRequiresRegularFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "go.mod"), 0700); err != nil {
		t.Fatal(err)
	}
	if HasMarker(dir, os.Lstat) || IsMarker("README.md") {
		t.Fatal("a directory or unrelated file cannot own a nested project")
	}
	for _, name := range []string{"luxo.cache.json", "go.mod", "luxo.lock"} {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
		if !IsMarker(name) || !HasMarker(root, os.Lstat) {
			t.Fatalf("missing regular project marker %q", name)
		}
	}
}

func TestSourcePaths(t *testing.T) {
	for _, test := range []struct {
		path   string
		source bool
	}{
		{"origin/shop.luxo", true},
		{"origin/shop/count.luxo", true},
		{"origin/shop/.count.luxo", true},
		{"origin/.private/count.luxo", true},
		{"origin/shop/deeper/count.luxo", false},
		{"origin/shop/count.luxo.bak", false},
		{"other/count.luxo", false},
	} {
		if got := IsSource(test.path); got != test.source {
			t.Errorf("IsSource(%q) = %v, want %v", test.path, got, test.source)
		}
	}
}
