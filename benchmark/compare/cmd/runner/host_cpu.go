package main

import (
	"errors"
	"time"

	"luxo-benchmark/internal/environment"
)

// Both endpoints are monotonic offsets from the host sampler's case origin.
type hostRequestWindow struct {
	Started, Finished time.Duration
}

type hostCPUSample struct {
	Started, Finished time.Duration
	Ticks             environment.HostCPUTicks
}

type hostCPUInterval struct {
	HostStarted, HostFinished time.Duration
	IdlePercent               float64
}

type hostCPUSummary struct {
	Scope                 string
	HostIdle, MinimumIdle float64
	CoveredSeconds        float64
	ClockUncertaintyNs    int64
	Intervals             []hostCPUInterval
}

func validateHostCPUObservationMode(c config, baseline string, codecMode bool) error {
	if !c.ObserveHostCPU {
		return nil
	}
	if baseline == "" || codecMode || c.QueryAssets != "" || c.ResourceObserver == "" {
		return errors.New("host CPU observation requires paired transport mode and an external Linux resource observer")
	}
	if !environment.NativeHostCPU {
		return errors.New("host CPU observation requires a macOS runner built with cgo")
	}
	return nil
}

func hostMeasurementWindow(observations []resourceObservation, start, end time.Time) (hostRequestWindow, int64, error) {
	var low, high int64
	for i, o := range observations {
		if err := verifyObserverClock(o); err != nil {
			return hostRequestWindow{}, 0, err
		}
		host := o.HostWindow
		if host == nil || host.Started < 0 || host.Finished <= host.Started {
			return hostRequestWindow{}, 0, errors.New("missing host monotonic request bracket")
		}
		// The guest observations were entirely inside each host request.
		// Bound guest Unix time minus host monotonic elapsed time.
		lower := o.Finished.UnixNano() - int64(host.Finished)
		upper := o.Started.UnixNano() - int64(host.Started)
		if i == 0 {
			low, high = lower, upper
		} else {
			low, high = max(low, lower), min(high, upper)
		}
		if low > high {
			return hostRequestWindow{}, 0, errors.New("host/guest clock brackets do not intersect")
		}
	}
	if len(observations) < 2 || start.IsZero() || !end.After(start) {
		return hostRequestWindow{}, 0, errors.New("missing measurement or host/guest clock observations")
	}
	inside := hostRequestWindow{
		Started:  time.Duration(start.UnixNano() - low),
		Finished: time.Duration(end.UnixNano() - high),
	}
	return inside, high - low, nil
}

func summarizeHostCPU(samples []hostCPUSample, observations []resourceObservation, start, end time.Time) (hostCPUSummary, error) {
	inside, uncertainty, err := hostMeasurementWindow(observations, start, end)
	if err != nil {
		return hostCPUSummary{}, err
	}
	s := hostCPUSummary{
		Scope:              "macOS aggregate CPU ticks in intervals wholly inside the guest measurement, including benchmark and background work",
		MinimumIdle:        100,
		ClockUncertaintyNs: uncertainty,
	}
	var total, idle uint64
	for i, sample := range samples {
		if sample.Started < 0 || sample.Finished < sample.Started || i > 0 && sample.Started <= samples[i-1].Finished {
			return hostCPUSummary{}, errors.New("host CPU observation times did not advance")
		}
		if i == 0 || samples[i-1].Started < inside.Started || sample.Finished > inside.Finished {
			continue
		}
		previous := samples[i-1]
		busyTicks, idleTicks, err := hostCPUTickDelta(previous.Ticks, sample.Ticks)
		if err != nil {
			return hostCPUSummary{}, err
		}
		percent := 100 * float64(idleTicks) / float64(busyTicks+idleTicks)
		s.Intervals = append(s.Intervals, hostCPUInterval{previous.Started, sample.Finished, percent})
		s.CoveredSeconds += (sample.Started - previous.Started).Seconds()
		s.MinimumIdle = min(s.MinimumIdle, percent)
		total += busyTicks + idleTicks
		idle += idleTicks
	}
	if total == 0 {
		return hostCPUSummary{}, errors.New("no complete host CPU intervals inside measurement")
	}
	s.HostIdle = 100 * float64(idle) / float64(total)
	return s, nil
}

func hostCPUTickDelta(before, after environment.HostCPUTicks) (busy, idle uint64, err error) {
	if after.User < before.User || after.System < before.System || after.Idle < before.Idle || after.Nice < before.Nice {
		return 0, 0, errors.New("host CPU counters went backwards")
	}
	busy = uint64(after.User-before.User) + uint64(after.System-before.System) + uint64(after.Nice-before.Nice)
	idle = uint64(after.Idle - before.Idle)
	if busy+idle == 0 {
		return 0, 0, errors.New("host CPU counters did not advance")
	}
	return busy, idle, nil
}
