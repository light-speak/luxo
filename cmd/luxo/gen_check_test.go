package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

func setGenerationFlag(t *testing.T, name, value string) {
	t.Helper()
	flag := genCmd.Flags().Lookup(name)
	if flag == nil {
		t.Fatalf("gen lacks --%s", name)
	}
	old := flag.Value.String()
	t.Cleanup(func() {
		if err := flag.Value.Set(old); err != nil {
			t.Fatal(err)
		}
	})
	if err := flag.Value.Set(value); err != nil {
		t.Fatal(err)
	}
}

func TestGenCheckNeverPublishes(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/main": "api quantity(value: Int = 1): Int {return value}"})
	setGenerationFlag(t, "check", "true")
	if err := runGen(genCmd, nil); err == nil || !strings.Contains(err.Error(), "luxo.lock") {
		t.Fatalf("empty project did not report missing outputs: %v", err)
	}
	for _, p := range []string{"luxo.lock", "luxo.schema.json", "service", "lucis", generationGuardPath, generationTransactionPath} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("check wrote %s: %v", p, err)
		}
	}
	setGenerationFlag(t, "check", "false")
	if err := runGen(genCmd, nil); err != nil {
		t.Fatal(err)
	}
	setGenerationFlag(t, "check", "true")
	if err := runGen(genCmd, nil); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"luxo.schema.json", "service/shop/luxo/handler.gen.go", "lucis/app/main.gen.go"} {
		old := contractFile(t, path)
		stale := append(bytes.Clone(old), ' ')
		writeCoverageFile(t, path, string(stale))
		if err := runGen(genCmd, nil); err == nil || !strings.Contains(err.Error(), path) {
			t.Fatalf("missed drift in %s: %v", path, err)
		}
		if !bytes.Equal(contractFile(t, path), stale) {
			t.Fatal("check repaired stale output")
		}
		writeCoverageFile(t, path, string(old))
	}
	writeCoverageFile(t, "origin/shop/main.luxo", "api quantity(value: Int = 1): Int {return value} api discounted(): Int {return 1}")
	assertContractFailure(t, []string{"luxo.lock", "luxo.schema.json", "service/shop/luxo/handler.gen.go"}, "luxo.lock")
	if err := os.Mkdir(generationTransactionPath, 0700); err != nil {
		t.Fatal(err)
	}
	if err := runGen(genCmd, nil); err == nil || !strings.Contains(err.Error(), generationTransactionPath) {
		t.Fatalf("unfinished publication: %v", err)
	}
	if _, err := os.Stat(generationTransactionPath); err != nil {
		t.Fatal("check attempted recovery", err)
	}
}

func TestGenCheckPropagatesCancellationAndUnreadableOutputs(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/main": "api quantity(): Int {return 1}"})
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := checkGeneratedFiles(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled check: %v", err)
	}
	const path = "luxo.schema.json"
	before := contractFile(t, path)
	if err := os.Chmod(path, 0200); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(path); !errors.Is(err, os.ErrPermission) {
		t.Skip("process can read write-only files")
	}
	if err := checkGeneratedFiles(t.Context()); !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), path) {
		t.Fatalf("unreadable check: %v", err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, contractFile(t, path)) {
		t.Fatal("check changed unreadable output")
	}
}

func TestGenCheckRequiresTheOriginalProjectRoot(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/main": "api quantity(): Int {return 1}"})
	other, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := checkGeneratedFilesAtRoot(t.Context(), other); err == nil || !strings.Contains(err.Error(), "project changed") {
		t.Errorf("checked a different project: %v", err)
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}
	if err := checkGeneratedFilesAtRoot(t.Context(), other); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("ignored unreadable journal: %v", err)
	}
}

func TestGenerationBaselineProtectsTheResultOfAllocation(t *testing.T) {
	const initial = "api price(): Int {return 1} api total(): Int {return 2}"
	writeGlobalGenerationProject(t, map[string]string{"shop/main": initial})
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	writeCoverageFile(t, "protected.lock", string(contractFile(t, "luxo.lock")))
	setGenerationFlag(t, "allow-breaking", "true")
	writeCoverageFile(t, "origin/shop/main.luxo", "api total(): Int {return 2}")
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	// Reintroducing a deleted name would allocate a fresh ID, while both
	// input snapshots still agree about every name they have in common.
	writeCoverageFile(t, "origin/shop/main.luxo", initial)
	setGenerationFlag(t, "base-lock", "protected.lock")
	assertContractFailure(t, []string{"luxo.lock", "luxo.schema.json", "service/shop/luxo/handler.gen.go"}, "apis.price")
}

func TestGenerationRejectsExplicitEmptyBaseline(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/main": "api quote(): Int { return 1 }"})
	flag := genCmd.Flags().Lookup("base-lock")
	changed, path := flag.Changed, baseLockPath
	t.Cleanup(func() { flag.Changed, baseLockPath = changed, path })
	if err := genCmd.Flags().Set("base-lock", ""); err != nil {
		t.Fatal(err)
	}
	for _, check := range []string{"false", "true"} {
		setGenerationFlag(t, "check", check)
		if err := runGen(genCmd, nil); err == nil || !strings.Contains(err.Error(), "--base-lock") {
			t.Errorf("check=%s accepted an explicitly empty baseline: %v", check, err)
		}
	}
	if _, err := os.Lstat("luxo.lock"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("published without the requested baseline", err)
	}
}

func TestGenerationBaselineRefusesValidButConflictingSnapshots(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{"shop/main": "api price(): Int {return 1}"})
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	old := contractFile(t, "luxo.lock")
	setGenerationFlag(t, "base-lock", "protected.lock")
	paths := []string{"luxo.lock", "luxo.schema.json", "service/shop/luxo/handler.gen.go"}
	assertContractFailure(t, paths, "protected.lock")
	writeCoverageFile(t, "protected.lock", `{"version":2}`)
	assertContractFailure(t, paths, "version")
	otherMode := bytes.Replace(old, []byte(`"mode": "unary"`), []byte(`"mode": "stream"`), 1)
	writeCoverageFile(t, "protected.lock", string(otherMode))
	assertContractFailure(t, paths, "stream")
	writeCoverageFile(t, "protected.lock", string(old))
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	conflicting := bytes.Replace(old, []byte(`"price"`), []byte(`"tax"`), 1)
	writeCoverageFile(t, "protected.lock", string(conflicting))
	setGenerationFlag(t, "allow-breaking", "true")
	assertContractFailure(t, paths, "apis.price")
	setGenerationFlag(t, "check", "true")
	assertContractFailure(t, paths, "apis.price")
	if !bytes.Equal(contractFile(t, "protected.lock"), conflicting) {
		t.Fatal("baseline overwritten")
	}
}
