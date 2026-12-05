package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBalancedOrder(t *testing.T) {
	for position := 0; position < 4; position++ {
		seen := map[string]bool{}
		for round := 0; round < 4; round++ {
			seen[order(round)[position]] = true
		}
		if len(seen) != 4 {
			t.Fatal(position, seen)
		}
	}
}

func TestOutputCannotOverwriteOrEscape(t *testing.T) {
	base, err := os.MkdirTemp("../../../../.tmp", "runner-path-")
	if err != nil {
		t.Fatal(err)
	}
	base, err = filepath.Abs(base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(base); err != nil {
			t.Error(err)
		}
	})
	path := filepath.Join(base, "evidence")
	if _, err := createOutput(base, path); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", base, path, filepath.Join(base, "..", "escape")} {
		if _, err := createOutput(base, bad); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	if err := removeContainer("dev-pg"); err == nil {
		t.Fatal("unrelated container accepted")
	}
}
