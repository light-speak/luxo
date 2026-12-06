package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPreserveClockRejectedArm(t *testing.T) {
	root := t.TempDir()
	arm := filepath.Join(root, "baseline", "01-grpc")
	if err := os.MkdirAll(arm, 0755); err != nil {
		t.Fatal(err)
	}
	raw := []byte("original measurement")
	if err := os.WriteFile(filepath.Join(arm, "result.json"), raw, 0644); err != nil {
		t.Fatal(err)
	}
	if err := preserveClockRejectedArm(root, "baseline", 0, "grpc", 1); err != nil {
		t.Fatal(err)
	}
	kept := filepath.Join(root, "rejected-clock-alignment", "baseline-01-grpc-attempt-1", "result.json")
	if got, err := os.ReadFile(kept); err != nil || string(got) != string(raw) {
		t.Fatalf("rejected evidence = %q, %v", got, err)
	}
	if err := os.Mkdir(arm, 0755); err != nil {
		t.Fatal("the replacement arm cannot start:", err)
	}
}

func TestClockAlignmentRetryRejectsCombinedFailures(t *testing.T) {
	clock := errors.New("host/guest clock brackets do not intersect")
	if !clockAlignmentError(clock) {
		t.Fatal("a clock alignment rejection should be retried")
	}
	if clockAlignmentError(errors.Join(clock, errors.New("container cleanup failed"))) {
		t.Fatal("a cleanup failure must remain visible")
	}
	if err := validatePairEnvironmentMode(config{ClockAlignmentRetries: 1, ObserveHostCPU: true}, "", false); err == nil {
		t.Fatal("clock retries require paired host observation")
	}
}
