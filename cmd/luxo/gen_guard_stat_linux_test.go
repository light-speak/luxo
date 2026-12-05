package main

import (
	"errors"
	"io"
	"os"
	"syscall"
	"testing"
)

func TestGenerationGuardCurrentAvoidsHeldFileInfoAllocation(t *testing.T) {
	root, guard := openHeldGenerationGuard(t)
	stock := testing.AllocsPerRun(100, func() {
		held, err := guard.Stat()
		if err != nil {
			t.Fatal(err)
		}
		listed, err := generationPathInfo(root, generationGuardPath)
		if err != nil || listed == nil || !os.SameFile(held, listed) ||
			!isGenerationGuardCandidate(held) || !isGenerationGuardCandidate(listed) {
			t.Fatalf("stock metadata mismatch: %v", err)
		}
		var marker [len(generationGuardMarker) + 1]byte
		n, err := guard.ReadAt(marker[:], 0)
		if !errors.Is(err, io.EOF) || n != len(generationGuardMarker) || string(marker[:n]) != generationGuardMarker {
			t.Fatalf("stock marker mismatch: %d, %v", n, err)
		}
	})
	current := testing.AllocsPerRun(100, func() {
		if valid, err := generationGuardCurrent(root, guard); !valid || err != nil {
			t.Fatalf("current guard: %v, %v", valid, err)
		}
	})
	t.Logf("same-call held guard: stock=%.0f current=%.0f allocations", stock, current)
	if current >= stock {
		t.Fatalf("held guard observation did not remove a FileInfo allocation")
	}
}

func TestGenerationGuardCurrentPreservesHeldKernelStatError(t *testing.T) {
	const descriptor = 1 << 30
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		t.Fatal(err)
	}
	if limit.Cur > descriptor {
		t.Fatal("test descriptor is within the process allocation limit")
	}
	root, _ := openHeldGenerationGuard(t)
	guard := os.NewFile(descriptor, "unused generation guard descriptor")
	if guard == nil {
		t.Fatal("could not construct unused descriptor")
	}
	defer guard.Close()
	_, expected := guard.Stat()
	current, err := generationGuardCurrent(root, guard)
	if current || !errors.Is(expected, syscall.EBADF) || !errors.Is(err, syscall.EBADF) || err.Error() != expected.Error() {
		t.Fatalf("held guard observation: %v, %v, want %v", current, err, expected)
	}
}
