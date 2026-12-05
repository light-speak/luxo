//go:build unix

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
)

func originalGenerationParentsForTest(root *os.Root, path string) error {
	directory := filepath.Dir(path)
	if directory == "." {
		return nil
	}
	if err := originalGenerationParentsForTest(root, directory); err != nil {
		return err
	}
	info, err := generationPathInfo(root, directory)
	if err != nil {
		return err
	}
	if info != nil && !info.IsDir() {
		return fmt.Errorf("%s: %w", directory, errGenerationParentChanged)
	}
	return nil
}

func TestGenerationParentObservationMatchesOriginal(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.MkdirAll("service/user/luxo", 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("service/user/file", []byte("retained"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink("user", "service/linked"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"service/user/luxo/model.gen.go", "service/missing/luxo/model.gen.go",
		"service/user/file/model.gen.go", "service/linked/luxo/model.gen.go",
		"service/user/../user/luxo/model.gen.go", "service/user/luxo/\x00/model.gen.go",
	} {
		t.Run(path, func(t *testing.T) { assertGenerationParentObservation(t, root, path) })
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	assertGenerationParentObservation(t, root, "service/user/luxo/model.gen.go")
}

func assertGenerationParentObservation(t *testing.T, root *os.Root, path string) {
	t.Helper()
	want, got := originalGenerationParentsForTest(root, path), checkGenerationParents(root, path)
	if (want == nil) != (got == nil) || want != nil && want.Error() != got.Error() {
		t.Fatalf("parent observation differs: original %v; candidate %v", want, got)
	}
}

func TestGenerationParentObservationAvoidsDeepTypeAllocations(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the optimized directory observation is Linux only")
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.MkdirAll("service/user/luxo", 0700); err != nil {
		t.Fatal(err)
	}
	const path = "service/user/luxo/model.gen.go"
	stock := testing.AllocsPerRun(10, func() {
		if err := originalGenerationParentsForTest(root, path); err != nil {
			panic(err)
		}
	})
	candidate := testing.AllocsPerRun(10, func() {
		if err := checkGenerationParents(root, path); err != nil {
			panic(err)
		}
	})
	t.Logf("single deep parent check allocations: original=%g candidate=%g", stock, candidate)
	if candidate >= stock {
		t.Fatalf("deep parent observation allocations: %g, want less than original %g", candidate, stock)
	}
}

func TestGenerationResolverRetainsDeepLeafLinkAndNonDirectoryErrors(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	parent := filepath.Join("service", "user", "luxo")
	if err := root.MkdirAll(parent, 0755); err != nil {
		t.Fatal(err)
	}
	physical := filepath.Join(parent, "model.data")
	if err := root.WriteFile(physical, []byte("existing payload"), 0644); err != nil {
		t.Fatal(err)
	}
	logical := filepath.Join(parent, "model.gen.go")
	if err := root.Symlink(filepath.Base(physical), logical); err != nil {
		t.Fatal(err)
	}
	got, err := resolveGenerationDestination(root, logical, replaceGeneratedFile)
	if err != nil || got.path != physical || got.direct {
		t.Fatalf("linked destination = %+v, %v", got, err)
	}
	broken := filepath.Join(parent, "model.data", "further.gen.go")
	_, err = resolveGenerationDestination(root, broken, replaceGeneratedFile)
	var pathErr *os.PathError
	if !errors.Is(err, syscall.ENOTDIR) || !errors.As(err, &pathErr) || pathErr.Path != physical || pathErr.Op != "resolve" {
		t.Fatalf("non-directory destination returned %v", err)
	}
}

func TestGenerationResolverReducesDeepParentAllocations(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("typed parent observations run on Linux")
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	parent := filepath.Join("service", "user", "luxo")
	if err := root.MkdirAll(parent, 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "model.gen.go")
	if err := root.WriteFile(path, []byte("original payload"), 0644); err != nil {
		t.Fatal(err)
	}
	baseline := testing.AllocsPerRun(100, func() {
		if err := checkGenerationParentsOriginal(root, path); err != nil {
			t.Fatal(err)
		}
		if _, err := generationPathInfo(root, path); err != nil {
			t.Fatal(err)
		}
	})
	actual := testing.AllocsPerRun(100, func() {
		got, err := resolveGenerationDestination(root, path, replaceGeneratedFile)
		if err != nil || !got.direct || got.path != path || !got.info.Mode().IsRegular() {
			t.Fatalf("canonical destination = %+v, %v", got, err)
		}
	})
	t.Logf("deep destination allocations: original %.0f, candidate %.0f", baseline, actual)
	if actual >= baseline {
		t.Fatalf("deep destination must allocate less: original %.0f, candidate %.0f", baseline, actual)
	}
}
