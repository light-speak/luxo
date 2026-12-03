//go:build darwin || linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestNewGenerationStageIdentityAvoidsFileInfoAllocation(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "stage"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	expected, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	allocs := testing.AllocsPerRun(100, func() {
		identity, err := captureGenerationFileIdentity(file)
		if err != nil || !sameGenerationFileIdentity(identity, expected) {
			t.Fatalf("invalid stage identity, error %v", err)
		}
	})
	if allocs != 0 {
		t.Fatalf("descriptor identity allocated %g times", allocs)
	}
	identity, err := captureGenerationFileIdentity(file)
	if err != nil || sameGenerationFileIdentity(identity, stageIdentityWithoutNativeInfo{expected}) {
		t.Fatalf("descriptor identity accepted unavailable native metadata: %v", err)
	}
}

func TestNewGenerationStageIdentityPreservesStatError(t *testing.T) {
	// A high unused descriptor lets the kernel reject fstat while the Go
	// file handle itself is still open.
	const descriptor = 1 << 30
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		t.Fatal(err)
	}
	if limit.Cur > descriptor {
		t.Fatal("test descriptor is within the process allocation limit")
	}
	file := os.NewFile(descriptor, "unused stage descriptor")
	if file == nil {
		t.Fatal("failed to construct the test file handle")
	}
	defer file.Close()
	_, want := file.Stat()
	_, got := captureGenerationFileIdentity(file)
	if !errors.Is(want, syscall.EBADF) || !errors.Is(got, syscall.EBADF) || got.Error() != want.Error() {
		t.Fatalf("descriptor observation error %v differs from File.Stat %v", got, want)
	}
}

type stageIdentityWithoutNativeInfo struct{ os.FileInfo }

func (stageIdentityWithoutNativeInfo) Sys() any { return nil }
