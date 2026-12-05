package profile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRun(t *testing.T) {
	want := errors.New("workload failure")
	if err := Run("", func() error { return want }); !errors.Is(err, want) {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp("../../../../.tmp", "compare-profile-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	prefix := filepath.Join(root, "sample")
	if err := Run(prefix, func() error { return want }); !errors.Is(err, want) {
		t.Fatal(err)
	}
	for _, suffix := range []string{".cpu", ".allocs"} {
		info, err := os.Stat(prefix + suffix)
		if err != nil || info.Size() == 0 {
			t.Fatalf("missing profile %s: %v", suffix, err)
		}
	}
	if err := Run(filepath.Join(root, "missing", "sample"), func() error { t.Fatal("unexpected workload"); return nil }); err == nil {
		t.Fatal("missing directory accepted")
	}
}
