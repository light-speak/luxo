package main

import (
	"testing"
	"time"
)

func TestFairnessThroughTCP(t *testing.T) {
	for _, scenario := range []struct {
		name    string
		streams int
		period  time.Duration
	}{
		{"unary", 0, 0},
		{"idle-streams", 2, 0},
		{"sending-streams", 2, 2 * time.Millisecond},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			cfg := configuration{
				MaxOpen: 3, UnaryReserve: 1, Streams: scenario.streams, StreamPeriod: scenario.period,
				Workers: 1, PayloadBytes: 128, Warmup: 30 * time.Millisecond, Duration: 70 * time.Millisecond,
			}
			result, err := run(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if result.Unary.Success == 0 || result.Unary.Failures != 0 {
				t.Fatalf("unary load failed: %+v", result.Unary)
			}
			if result.Resources.PeakRSSBytes <= 0 || result.Resources.UserCPUNs+result.Resources.SystemCPUNs <= 0 {
				t.Fatalf("missing process resource measurements: %+v", result.Resources)
			}
			if scenario.streams > 0 {
				verifyCapacity(t, result.Capacity, 1)
			}
			if (result.Stream.Count > 0) != (scenario.period > 0) {
				t.Fatalf("unexpected measured stream messages: %+v", result.Stream)
			}
		})
	}
}

func TestStreamFrameChecksOrderAndContent(t *testing.T) {
	data := []byte("stream message")
	frame := encodeFrame(3, time.Second, data)
	if at, err := readFrame(frame, 3, data); err != nil || at != time.Second {
		t.Fatal(at, err)
	}
	if _, err := readFrame(frame, 4, data); err == nil {
		t.Fatal("accepted a sequence gap")
	}
	if _, err := readFrame(frame, 3, []byte("wrong payload!")); err == nil {
		t.Fatal("accepted a changed payload")
	}
	if _, err := readFrame(frame[:4], 3, data); err == nil {
		t.Fatal("accepted a truncated frame")
	}
}

func TestDefaultPoolKeepsEightUnaryWorkersRunning(t *testing.T) {
	for _, period := range []time.Duration{0, 5 * time.Millisecond} {
		t.Run(period.String(), func(t *testing.T) {
			result, err := run(t.Context(), configuration{
				MaxOpen: 32, UnaryReserve: 8, Streams: 24, Workers: 8, StreamPeriod: period,
				PayloadBytes: 4096, Warmup: 50 * time.Millisecond, Duration: 90 * time.Millisecond,
			})
			if err != nil || result.Unary.Success == 0 || result.Unary.Failures != 0 ||
				(result.Stream.Count > 0) != (period > 0) {
				t.Fatalf("default pool under stream load: %+v, %v", result, err)
			}
			verifyCapacity(t, result.Capacity, 8)
			if result.AcceptedConnectionsBeforeTiming < 32 || result.AcceptedConnections < result.AcceptedConnectionsBeforeTiming {
				t.Fatalf("connection receipt omitted the warm pool: %+v", result)
			}
		})
	}
}

func verifyCapacity(t *testing.T, check capacityCheck, reserved int) {
	t.Helper()
	if check.Rejected.Count != rejectionProbes || check.CancellationNs <= 0 || check.ReopenNs < check.CancellationNs ||
		check.UnaryHeld != reserved || check.UnaryVerified != reserved {
		t.Fatalf("quota, context cancellation and held unary calls were not verified: %+v", check)
	}
}
