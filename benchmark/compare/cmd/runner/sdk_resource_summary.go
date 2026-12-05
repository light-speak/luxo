package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

type sdkMeasurementWindow struct {
	Started  int64 `json:"measurement_started_unix_ms"`
	Finished int64 `json:"measurement_finished_unix_ms"`
	Elapsed  int64 `json:"elapsed_ns"`
}

func readSDKWindow(r io.Reader) (time.Time, time.Time, error) {
	var window sdkMeasurementWindow
	decoder := json.NewDecoder(r)
	if err := decoder.Decode(&window); err != nil {
		return time.Time{}, time.Time{}, err
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		return time.Time{}, time.Time{}, fmt.Errorf("trailing SDK report data")
	}
	if window.Started <= 0 || window.Finished <= window.Started || window.Finished > 253402300799999 || window.Finished-window.Started <= 2 || window.Finished-window.Started > 600000 || window.Elapsed <= 0 || window.Elapsed > int64(10*time.Minute) {
		return time.Time{}, time.Time{}, fmt.Errorf("invalid SDK measurement window")
	}
	// Two milliseconds cover endpoint quantization, not VM clock corrections.
	delta := (window.Finished-window.Started)*int64(time.Millisecond) - window.Elapsed
	if delta < -int64(2*time.Millisecond) || delta > int64(2*time.Millisecond) {
		return time.Time{}, time.Time{}, fmt.Errorf("SDK measurement clock divergence")
	}
	// Discard uncertain boundary milliseconds rather than including warmup.
	return time.UnixMilli(window.Started + 1), time.UnixMilli(window.Finished), nil
}

func summarizeSDKResources(report, observations io.Reader, expected []string, out io.Writer) error {
	start, end, err := readSDKWindow(report)
	if err != nil {
		return err
	}
	summaries, err := readResourceSummaries(observations, start, end)
	if err != nil {
		return err
	}
	validation := resourceSummaryErrors(summaries)
	seen := make(map[string]bool, len(expected))
	for _, name := range expected {
		if name == "" || seen[name] || summaries[name] == nil {
			validation = errors.Join(validation, fmt.Errorf("missing or duplicate expected container %q", name))
		}
		seen[name] = true
	}
	if len(expected) == 0 || len(seen) != len(summaries) {
		validation = errors.Join(validation, fmt.Errorf("resource container set mismatch"))
	}
	result := struct {
		Valid      bool
		Scope      string
		Containers map[string]*resourceSummary
	}{validation == nil, "Requires SDK and counters in the same verified clock domain; CPU over covered interval, sampled working set, not RSS or per-request CPU", summaries}
	return errors.Join(json.NewEncoder(out).Encode(result), validation)
}

func runSDKResourceSummary(reportPath, observationsPath, names string, out io.Writer) error {
	report, err := os.Open(reportPath)
	if err != nil {
		return err
	}
	defer report.Close()
	observations, err := os.Open(observationsPath)
	if err != nil {
		return err
	}
	defer observations.Close()
	return summarizeSDKResources(report, observations, strings.Split(names, ","), out)
}
