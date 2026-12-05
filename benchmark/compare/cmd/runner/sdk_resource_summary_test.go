package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestSDKResourceSummaryWindow(t *testing.T) {
	start := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	report := sdkMeasurementWindow{Started: start.UnixMilli(), Finished: start.Add(10 * time.Second).UnixMilli(), Elapsed: 10_000_000_000}
	var observations bytes.Buffer
	for _, offset := range []int{0, 2, 8, 10} {
		sample := clockSample(start, offset, offset)
		sample.Container = "client"
		if err := json.NewEncoder(&observations).Encode(sample); err != nil {
			t.Fatal(err)
		}
	}
	raw, _ := json.Marshal(report)
	var out bytes.Buffer
	if err := summarizeSDKResources(bytes.NewReader(raw), &observations, []string{"client"}, &out); err != nil {
		t.Fatal(err)
	}
	var result struct{ Containers map[string]*resourceSummary }
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	s := result.Containers["client"]
	if s == nil || s.Samples != 2 || s.Excluded != 2 || s.CoveredSeconds != 6 {
		t.Fatal(result)
	}
}

func TestSDKResourceSummaryRejectsIncompleteEvidence(t *testing.T) {
	valid := `{"measurement_started_unix_ms":1792886400000,"measurement_finished_unix_ms":1792886410000,"elapsed_ns":10000000000}`
	for _, report := range []string{"{}", "broken", strings.Replace(valid, "10000000000", "1", 1), valid} {
		if err := summarizeSDKResources(strings.NewReader(report), strings.NewReader(""), []string{"client", "server"}, &bytes.Buffer{}); err == nil {
			t.Fatal("accepted", report)
		}
	}
}

func TestResourceErrorsRejectInvalidReadings(t *testing.T) {
	if err := resourceSummaryErrors(map[string]*resourceSummary{"client": {Samples: 2, Invalid: 1}}); err == nil {
		t.Fatal("invalid reading accepted")
	}
}

func TestSDKWindowBounds(t *testing.T) {
	cases := []string{
		`{"measurement_started_unix_ms":9223372036854775807,"measurement_finished_unix_ms":-9223372036854775800,"elapsed_ns":1000000}`,
		`{"measurement_started_unix_ms":1000,"measurement_finished_unix_ms":1001,"elapsed_ns":1000000}`,
		`{"measurement_started_unix_ms":1000,"measurement_finished_unix_ms":601001,"elapsed_ns":600001000000}`,
		`{"measurement_started_unix_ms":1000,"measurement_finished_unix_ms":2000,"elapsed_ns":1000000000} {}`,
	}
	for _, raw := range cases {
		if _, _, err := readSDKWindow(strings.NewReader(raw)); err == nil {
			t.Fatal("accepted", raw)
		}
	}
	start, end, err := readSDKWindow(strings.NewReader(`{"measurement_started_unix_ms":1000,"measurement_finished_unix_ms":2000,"elapsed_ns":1000000000}`))
	if err != nil || start.UnixMilli() != 1001 || end.UnixMilli() != 2000 {
		t.Fatal(start, end, err)
	}
}

func TestSDKWindowRejectsSubsecondClockSteps(t *testing.T) {
	for _, drift := range []int64{-200, 200} {
		raw, _ := json.Marshal(sdkMeasurementWindow{Started: 1000, Finished: 11000 + drift, Elapsed: int64(10 * time.Second)})
		if _, _, err := readSDKWindow(bytes.NewReader(raw)); err == nil {
			t.Fatalf("accepted %dms clock step", drift)
		}
	}
}
