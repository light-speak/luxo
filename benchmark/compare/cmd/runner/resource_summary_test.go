package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestResourceWindow(t *testing.T) {
	start := time.Date(2026, 10, 14, 0, 0, 0, 0, time.UTC)
	makeSample := func(offset int, cpu uint64) resourceObservation {
		r := resourceObservation{Started: start.Add(time.Duration(offset) * time.Second)}
		r.Finished = r.Started.Add(time.Millisecond)
		r.Counters.Read = r.Started
		r.Counters.CPU.Usage.Total = cpu
		r.Counters.Memory = resourceMemory{Usage: 100, Limit: 200}
		return r
	}
	s := resourceSummary{}
	for _, sample := range []resourceObservation{makeSample(-1, 1), makeSample(2, 1000000000), makeSample(8, 10000000000), makeSample(10, 10000000001)} {
		s.observe(sample, start, start.Add(10*time.Second))
	}
	s.finish()
	if s.Samples != 2 || s.Excluded != 2 || s.Cores != 1.5 || s.CoveredSeconds != 6 || s.SampledPeakWorkingSet != 100 || s.Error != "" {
		t.Fatalf("%+v", s)
	}
	bad := makeSample(9, 0)
	s.observe(bad, start, start.Add(10*time.Second))
	if s.Invalid != 1 {
		t.Fatal(s)
	}
	empty := resourceSummary{}
	empty.finish()
	if empty.Error == "" {
		t.Fatal("missing evidence accepted")
	}
	reset := resourceSummary{}
	for _, sample := range []resourceObservation{makeSample(1, 10), makeSample(2, 5), makeSample(3, 20)} {
		reset.observe(sample, start, start.Add(10*time.Second))
	}
	reset.finish()
	if reset.Error == "" || reset.Cores != 0 {
		t.Fatal("counter reset hidden by later increase", reset)
	}
	if _, err := readResourceSummaries(strings.NewReader("invalid"), start, start.Add(time.Second)); err == nil {
		t.Fatal("accepted broken log")
	}
	if _, err := readResourceSummaries(strings.NewReader(""), start, start.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
}

func TestResourceWindowUsesDaemonClock(t *testing.T) {
	start := time.Date(2026, 10, 14, 0, 0, 0, 0, time.UTC)
	s := resourceSummary{}
	for _, offset := range []int{1, 7} {
		read := start.Add(time.Duration(offset) * time.Second)
		o := resourceObservation{Started: read.Add(-2 * time.Second), Finished: read.Add(-2*time.Second + time.Millisecond)}
		o.Counters.Read = read
		o.Counters.CPU.Usage.Total = uint64(offset) * 1000000000
		o.Counters.Memory = resourceMemory{Usage: 100, Limit: 200}
		s.observe(o, start, start.Add(10*time.Second))
	}
	s.finish()
	if s.Samples != 2 || s.Cores != 1 || s.CoveredSeconds != 6 || s.Error != "" {
		t.Fatalf("host clock incorrectly excluded VM samples: %+v", s)
	}
}

func clockSample(base time.Time, hostSeconds, daemonSeconds int) resourceObservation {
	o := resourceObservation{Started: base.Add(time.Duration(hostSeconds) * time.Second)}
	o.Finished = o.Started.Add(20 * time.Millisecond)
	o.Counters.Read = base.Add(time.Duration(daemonSeconds) * time.Second)
	o.Counters.CPU.Usage.Total = uint64(hostSeconds+1) * 1000000000
	o.Counters.Memory = resourceMemory{Usage: 100, Limit: 200}
	return o
}

func TestResourceClockJumpCannotHideOutsideWindow(t *testing.T) {
	start := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	for _, daemonSeconds := range []int{-18, 32} {
		s := resourceSummary{}
		for _, o := range []resourceObservation{clockSample(start, 1, 1), clockSample(start, 4, 4), clockSample(start, 7, daemonSeconds)} {
			s.observe(o, start, start.Add(10*time.Second))
		}
		s.finish()
		if s.Error == "" || s.Cores != 0 {
			t.Fatal("accepted clock jump after two valid samples", s)
		}
	}
}

func TestResourceClockUncertaintyAndMissingTimestamps(t *testing.T) {
	start := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	s := resourceSummary{}
	s.observe(clockSample(start, 1, 1), start, start.Add(10*time.Second))
	delayed := clockSample(start, 4, 5)
	delayed.Finished = delayed.Started.Add(2 * time.Second)
	s.observe(delayed, start, start.Add(10*time.Second))
	s.finish()
	if s.Error != "" {
		t.Fatal("observation latency mistaken for clock jump", s)
	}
	for _, missing := range []bool{false, true} {
		s := resourceSummary{}
		o := clockSample(start, 1, 1)
		if missing {
			o.Started = time.Time{}
		} else {
			o.Finished = o.Started.Add(-time.Second)
		}
		s.observe(o, start, start.Add(10*time.Second))
		if s.Error == "" {
			t.Fatal("accepted invalid host observation timestamps")
		}
	}
}

func TestResourceSummaryErrorsRejectsInvalidEvidence(t *testing.T) {
	for _, values := range []map[string]*resourceSummary{nil, {"server": {Error: "clock jump"}}} {
		if err := resourceSummaryErrors(values); err == nil {
			t.Fatal("accepted invalid summaries")
		}
	}
	if err := resourceSummaryErrors(map[string]*resourceSummary{"server": {}}); err != nil {
		t.Fatal(err)
	}
}

func TestSummarizeResourcesPreservesRejectedEvidence(t *testing.T) {
	path := t.TempDir()
	start := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	if err := writeJSON(filepath.Join(path, "result.json"), struct {
		MeasurementStarted time.Time
		Measurement        struct{ ElapsedSeconds float64 }
	}{start, struct{ ElapsedSeconds float64 }{10}}); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(path, "resources.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, sample := range []resourceObservation{clockSample(start, 1, 1), clockSample(start, 4, 4), clockSample(start, 7, 32)} {
		sample.Container = "server"
		if err := json.NewEncoder(f).Encode(sample); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := summarizeResources(path); err == nil || !strings.Contains(err.Error(), "clock alignment changed") {
		t.Fatalf("invalid run was not rejected: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(path, "resource-summary.json"))
	if err != nil || !strings.Contains(string(raw), "clock alignment changed") {
		t.Fatalf("rejected evidence not preserved: %s, %v", raw, err)
	}
}

func TestResourceClockRejectsSubsecondSteps(t *testing.T) {
	start := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	for _, drift := range []time.Duration{-200 * time.Millisecond, 200 * time.Millisecond} {
		s := resourceSummary{}
		s.observe(clockSample(start, 1, 1), start, start.Add(10*time.Second))
		moved := clockSample(start, 4, 4)
		moved.Counters.Read = moved.Counters.Read.Add(drift)
		s.observe(moved, start, start.Add(10*time.Second))
		s.finish()
		if s.Error == "" || s.Cores != 0 {
			t.Fatalf("accepted clock step: %+v", s)
		}
	}
}
