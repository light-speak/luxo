package environment

import (
	"math"
	"testing"
	"time"
)

func healthy() Sample {
	return Sample{HostIdle: 90, DockerCPUs: 4, DockerCPU: 2, DockerMemory: 30, DockerPing: 20 * time.Millisecond, Containers: "a,b", ThermalOK: true}
}

func TestQuietWindowResets(t *testing.T) {
	policy := DefaultPolicy()
	policy.MinHostIdle = 80
	gate := NewGate(policy)
	start := time.Unix(100, 0)
	for _, seconds := range []int{0, 10, 20} {
		if ready, _ := gate.Observe(start.Add(time.Duration(seconds)*time.Second), healthy()); ready {
			t.Fatal("short quiet window accepted")
		}
	}
	busy := healthy()
	busy.HostIdle = 40
	if ready, why := gate.Observe(start.Add(30*time.Second), busy); ready || why == "" {
		t.Fatal("busy sample accepted")
	}
	for _, seconds := range []int{40, 50, 60} {
		if ready, _ := gate.Observe(start.Add(time.Duration(seconds)*time.Second), healthy()); ready {
			t.Fatal("window did not reset")
		}
	}
	if ready, why := gate.Observe(start.Add(70*time.Second), healthy()); !ready {
		t.Fatal(why)
	}
}

func TestHostActivityDoesNotInvalidateResourceLimitedRun(t *testing.T) {
	gate := NewGate(DefaultPolicy())
	start := time.Unix(100, 0)
	for index, idle := range []float64{75, 40, 78, 55} {
		sample := healthy()
		sample.HostIdle = idle
		ready, reason := gate.Observe(start.Add(time.Duration(index)*10*time.Second), sample)
		if index == 3 && !ready {
			t.Fatalf("host activity alone rejected run: %s", reason)
		}
	}
}

func TestHostTelemetryMustStillBeValid(t *testing.T) {
	for _, idle := range []float64{-1, 101, math.NaN(), math.Inf(1)} {
		sample := healthy()
		sample.HostIdle = idle
		if sample.Reject(DefaultPolicy()) == "" {
			t.Fatal("invalid host telemetry accepted", idle)
		}
	}
}

func TestUnhealthySamples(t *testing.T) {
	for name, change := range map[string]func(*Sample){
		"docker_cpu":     func(s *Sample) { s.DockerCPU = 90 },
		"memory":         func(s *Sample) { s.DockerMemory = 91 },
		"ping":           func(s *Sample) { s.DockerPing = time.Second },
		"thermal":        func(s *Sample) { s.ThermalOK = false },
		"missing_cpu":    func(s *Sample) { s.DockerCPUs = 0 },
		"missing_sample": func(s *Sample) { s.Error = "top unavailable" },
		"swap":           func(s *Sample) { s.SwapOut = 1 },
	} {
		t.Run(name, func(t *testing.T) {
			s := healthy()
			change(&s)
			if reason := s.Reject(DefaultPolicy()); reason == "" {
				t.Fatal("accepted")
			}
		})
	}
}

func TestContainerAndClockChanges(t *testing.T) {
	gate := NewGate(DefaultPolicy())
	start := time.Now()
	gate.Observe(start, healthy())
	s := healthy()
	s.Containers = "a,b,c"
	if ready, reason := gate.Observe(start.Add(time.Minute), s); ready || reason == "" {
		t.Fatal("container change accepted")
	}
	if ready, reason := gate.Observe(start.Add(-time.Minute), s); ready || reason == "" {
		t.Fatal("clock reversal accepted")
	}
}

func TestParseHost(t *testing.T) {
	input := "CPU usage: 5.0% user, 5.0% sys, 90.0% idle\nVM: 1T vsize, 0(0) swapins, 0(0) swapouts.\nCPU usage: 9% user, 11% sys, 80% idle\nVM: 1T vsize, 0(0) swapins, 7(2) swapouts.\n"
	idle, swap, err := parseHost(input)
	if err != nil || idle != 80 || swap != 2 {
		t.Fatal(idle, swap, err)
	}
	if _, _, err := parseHost("CPU usage: missing"); err == nil {
		t.Fatal("missing data accepted")
	}
}

func TestSamplingGapCannotCountAsQuietTime(t *testing.T) {
	gate := NewGate(DefaultPolicy())
	start := time.Now()
	for _, seconds := range []int{0, 10, 20} {
		gate.Observe(start.Add(time.Duration(seconds)*time.Second), healthy())
	}
	if ready, reason := gate.Observe(start.Add(time.Minute), healthy()); ready || reason == "" {
		t.Fatal("unsampled pause accepted")
	}
}
