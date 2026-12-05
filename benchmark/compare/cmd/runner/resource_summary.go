package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

type resourceSummary struct {
	Samples, Excluded, Invalid int
	Cores, CoveredSeconds      float64
	SampledPeakWorkingSet      uint64
	Error                      string
	first, last                resourceSnapshot
	clockSeen                  bool
	clockLow, clockHigh        time.Duration
}

func (s *resourceSummary) observe(o resourceObservation, start, end time.Time) {
	if o.Error != "" || o.Counters.validate() != nil {
		s.Invalid++
		return
	}
	if err := s.checkClock(o); err != nil {
		if s.Error == "" {
			s.Error = err.Error()
		}
		return
	}
	// Both the client report and daemon counters use the VM clock. Host-side
	// observation times may have a different offset and must not select samples.
	if o.Counters.Read.Before(start) || !o.Counters.Read.Before(end) {
		s.Excluded++
		return
	}
	if s.Samples == 0 {
		s.first = o.Counters
	} else if _, err := resourceCores(s.last, o.Counters); err != nil {
		s.Error = err.Error()
	}
	s.last = o.Counters
	s.Samples++
	s.SampledPeakWorkingSet = max(s.SampledPeakWorkingSet, o.Counters.workingSet())
}

func (s *resourceSummary) checkClock(o resourceObservation) error {
	if o.Started.IsZero() || o.Finished.IsZero() || o.Finished.Before(o.Started) {
		return errors.New("invalid host observation timestamps")
	}
	// Bound offset by the actual observation round trip. Additional slack
	// would silently admit clock steps and bias the CPU time denominator.
	low := o.Counters.Read.Sub(o.Finished)
	high := o.Counters.Read.Sub(o.Started)
	if s.clockSeen {
		low, high = max(low, s.clockLow), min(high, s.clockHigh)
		if low > high {
			return errors.New("host/daemon clock alignment changed")
		}
	}
	s.clockSeen, s.clockLow, s.clockHigh = true, low, high
	return nil
}

func (s *resourceSummary) finish() {
	if s.Error != "" {
		return
	}
	if s.Samples < 2 {
		s.Error = "fewer than two live readings inside measurement"
		return
	}
	cores, err := resourceCores(s.first, s.last)
	if err != nil {
		s.Error = err.Error()
		return
	}
	s.Cores = cores
	s.CoveredSeconds = s.last.Read.Sub(s.first.Read).Seconds()
}

func readMeasurementWindow(path string) (time.Time, time.Time, error) {
	raw, err := os.ReadFile(filepath.Join(path, "result.json"))
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	var result struct {
		MeasurementStarted time.Time
		Measurement        struct{ ElapsedSeconds float64 }
	}
	if err = json.Unmarshal(raw, &result); err != nil {
		return time.Time{}, time.Time{}, err
	}
	end := result.MeasurementStarted.Add(time.Duration(result.Measurement.ElapsedSeconds * float64(time.Second)))
	return result.MeasurementStarted, end, nil
}

func summarizeResources(path string) error {
	start, end, err := readMeasurementWindow(path)
	if err != nil {
		return err
	}
	f, err := os.Open(filepath.Join(path, "resources.jsonl"))
	if err != nil {
		return err
	}
	defer f.Close()
	summaries, err := readResourceSummaries(f, start, end)
	if err != nil {
		return err
	}
	writeErr := writeJSON(filepath.Join(path, "resource-summary.json"), struct {
		Scope      string
		Containers map[string]*resourceSummary
	}{"CPU cores over covered daemon interval only; sampled working set, not RSS/peak or CPU per request", summaries})
	return errors.Join(writeErr, resourceSummaryErrors(summaries))
}

func resourceSummaryErrors(summaries map[string]*resourceSummary) error {
	if len(summaries) == 0 {
		return errors.New("missing resource observations")
	}
	var result error
	for name, s := range summaries {
		if s.Invalid != 0 {
			result = errors.Join(result, fmt.Errorf("%s: %d invalid resource readings", name, s.Invalid))
		}
		if s.Error != "" {
			result = errors.Join(result, fmt.Errorf("%s: %s", name, s.Error))
		}
	}
	return result
}

func readResourceSummaries(r io.Reader, start, end time.Time) (map[string]*resourceSummary, error) {
	summaries := make(map[string]*resourceSummary)
	decoder := json.NewDecoder(r)
	for {
		var observation resourceObservation
		if err := decoder.Decode(&observation); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
		s := summaries[observation.Container]
		if s == nil {
			s = new(resourceSummary)
			summaries[observation.Container] = s
		}
		s.observe(observation, start, end)
	}
	for _, s := range summaries {
		s.finish()
	}
	return summaries, nil
}
