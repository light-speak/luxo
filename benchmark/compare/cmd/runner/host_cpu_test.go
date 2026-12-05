package main

import (
	"bytes"
	"encoding/json"
	"io"
	"testing"
	"time"

	"luxo-benchmark/internal/environment"
)

var hostCPUGuestEpoch = time.Date(2026, 11, 19, 5, 0, 0, 0, time.UTC)

func hostCPUClockProbe(host, guestSkew time.Duration) resourceObservation {
	start := hostCPUGuestEpoch.Add(host + guestSkew + 3*time.Millisecond)
	finish := start.Add(2 * time.Millisecond)
	return resourceObservation{
		Container: "bench",
		Started:   start,
		Finished:  finish,
		Counters:  resourceSnapshot{Read: start.Add(time.Millisecond)},
		ObserverClock: &resourceObserverClock{
			Origin:  hostCPUGuestEpoch,
			Elapsed: finish.Sub(hostCPUGuestEpoch),
		},
		HostWindow: &hostRequestWindow{Started: host, Finished: host + 10*time.Millisecond},
	}
}

func hostCPUTick(elapsed time.Duration, user, idle uint32) hostCPUSample {
	return hostCPUSample{
		Started: elapsed, Finished: elapsed + time.Millisecond,
		Ticks: environment.HostCPUTicks{User: user, Idle: idle},
	}
}

func TestSummarizeHostCPUUsesOnlyGuaranteedMeasurementIntervals(t *testing.T) {
	bounds := []resourceObservation{hostCPUClockProbe(time.Second, 0), hostCPUClockProbe(11*time.Second, time.Millisecond)}
	samples := []hostCPUSample{
		hostCPUTick(5*time.Second, 0, 0), // Earliest measurement start is uncertain.
		hostCPUTick(6*time.Second, 10, 90),
		hostCPUTick(8*time.Second, 30, 110),
		hostCPUTick(10*time.Second, 60, 270),
		hostCPUTick(15*time.Second, 90, 300), // Latest measurement end is uncertain.
	}
	got, err := summarizeHostCPU(samples, bounds, hostCPUGuestEpoch.Add(5*time.Second), hostCPUGuestEpoch.Add(15*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if got.CoveredSeconds != 4 || len(got.Intervals) != 2 || got.MinimumIdle != 50 || got.ClockUncertaintyNs != int64(7*time.Millisecond) {
		t.Fatalf("unexpected coverage: %+v", got)
	}
	if got.HostIdle != 100*180.0/230 {
		t.Fatal("expected idle weighted by ticks over complete intervals", got.HostIdle)
	}
	if got.Intervals[0].HostStarted != 6*time.Second || got.Intervals[1].HostFinished != 10*time.Second+time.Millisecond {
		t.Fatal(got.Intervals)
	}
}

func TestSummarizeHostCPURejectsUnreliableEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		probes []resourceObservation
		ticks  []hostCPUSample
	}{
		{"missing bridge", nil, []hostCPUSample{hostCPUTick(6*time.Second, 20, 20), hostCPUTick(7*time.Second, 30, 30)}},
		{"changed offset", []resourceObservation{hostCPUClockProbe(time.Second, 0), hostCPUClockProbe(11*time.Second, 20*time.Millisecond)}, []hostCPUSample{hostCPUTick(6*time.Second, 20, 20), hostCPUTick(7*time.Second, 30, 30)}},
		{"partial interval", []resourceObservation{hostCPUClockProbe(time.Second, 0), hostCPUClockProbe(11*time.Second, 0)}, []hostCPUSample{hostCPUTick(4*time.Second, 20, 20), hostCPUTick(7*time.Second, 30, 30)}},
		{"no CPU ticks", []resourceObservation{hostCPUClockProbe(time.Second, 0), hostCPUClockProbe(11*time.Second, 0)}, []hostCPUSample{hostCPUTick(6*time.Second, 20, 20), hostCPUTick(7*time.Second, 20, 20)}},
		{"CPU counters reversed", []resourceObservation{hostCPUClockProbe(time.Second, 0), hostCPUClockProbe(11*time.Second, 0)}, []hostCPUSample{hostCPUTick(6*time.Second, 20, 20), hostCPUTick(7*time.Second, 10, 30)}},
		{"timestamps reversed", []resourceObservation{hostCPUClockProbe(time.Second, 0), hostCPUClockProbe(11*time.Second, 0)}, []hostCPUSample{hostCPUTick(7*time.Second, 20, 20), hostCPUTick(6*time.Second, 30, 30)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := summarizeHostCPU(tc.ticks, tc.probes, hostCPUGuestEpoch.Add(5*time.Second), hostCPUGuestEpoch.Add(15*time.Second)); err == nil {
				t.Fatal("invalid diagnostic accepted")
			}
		})
	}
}

func TestHostCPUObservationMode(t *testing.T) {
	if err := validateHostCPUObservationMode(config{}, "", true); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		cfg      config
		baseline string
		codec    bool
	}{
		{config{ObserveHostCPU: true}, "image", false},
		{config{ObserveHostCPU: true, ResourceObserver: "observer"}, "", false},
		{config{ObserveHostCPU: true, ResourceObserver: "observer"}, "image", true},
		{config{ObserveHostCPU: true, ResourceObserver: "observer", QueryAssets: "assets"}, "image", false},
	} {
		if err := validateHostCPUObservationMode(tc.cfg, tc.baseline, tc.codec); err == nil {
			t.Fatal("unsupported diagnostic accepted", tc)
		}
	}
	if environment.NativeHostCPU {
		if err := validateHostCPUObservationMode(config{ObserveHostCPU: true, ResourceObserver: "observer"}, "image", false); err != nil {
			t.Fatal(err)
		}
	}
}

func TestResourceReplyRecordsHostBracketOnlyWithAnchor(t *testing.T) {
	fromGuest := hostCPUClockProbe(time.Second, 0)
	fromGuest.Counters.CPU.Usage.Total = 1
	fromGuest.Counters.Memory.Limit = 1
	anchor := time.Now().Add(-time.Second)
	for _, start := range []time.Time{{}, anchor} {
		var reply, output bytes.Buffer
		if err := json.NewEncoder(&reply).Encode([]resourceObservation{fromGuest}); err != nil {
			t.Fatal(err)
		}
		var origin time.Time
		if err := readResourceObservationBatch(json.NewEncoder(io.Discard), json.NewDecoder(&reply), []string{fromGuest.Container}, json.NewEncoder(&output), &origin, start); err != nil {
			t.Fatal(err)
		}
		var got resourceObservation
		if err := json.Unmarshal(output.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if start.IsZero() {
			if got.HostWindow != nil {
				t.Fatal("host bracket without local sampler")
			}
			continue
		}
		if got.HostWindow == nil || got.HostWindow.Started < time.Second ||
			got.HostWindow.Finished < got.HostWindow.Started || got.HostWindow.Finished > time.Since(anchor) {
			t.Fatal("invalid local request bracket", got.HostWindow)
		}
	}
}
