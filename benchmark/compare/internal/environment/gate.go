package environment

import (
	"math"
	"time"
)

type Policy struct {
	Version                              string
	Quiet                                time.Duration
	MaxGap                               time.Duration
	Samples                              int
	MinHostIdle, MaxDockerCPU, MaxMemory float64
	MaxPing                              time.Duration
}

func DefaultPolicy() Policy {
	return Policy{Version: "local-resources-v2", Quiet: 30 * time.Second, MaxGap: 15 * time.Second, Samples: 4, MinHostIdle: 0, MaxDockerCPU: 5, MaxMemory: 85, MaxPing: 500 * time.Millisecond}
}

// Sample is control-plane telemetry, not timed request work.
type Sample struct {
	At                                                    time.Time
	HostIdle, DockerCPU, DockerMemory, MaxContainerMemory float64
	DockerCPUs                                            int
	DockerPing                                            time.Duration
	SwapOut                                               uint64
	Containers                                            string
	ThermalOK                                             bool
	Error                                                 string
}

func (s Sample) Reject(p Policy) string {
	if s.Error != "" {
		return s.Error
	}
	if !validPercent(s.HostIdle) || s.HostIdle < p.MinHostIdle {
		return "host CPU busy or unavailable"
	}
	if s.DockerCPUs < 1 || math.IsNaN(s.DockerCPU) || math.IsInf(s.DockerCPU, 0) || s.DockerCPU < 0 || s.DockerCPU/float64(s.DockerCPUs) > p.MaxDockerCPU {
		return "Docker CPU busy or unavailable"
	}
	if !validPercent(s.DockerMemory) || !validPercent(s.MaxContainerMemory) || s.DockerMemory > p.MaxMemory || s.MaxContainerMemory > p.MaxMemory {
		return "Docker memory pressure"
	}
	if s.DockerPing <= 0 || s.DockerPing > p.MaxPing {
		return "Docker daemon response slow"
	}
	if !s.ThermalOK {
		return "host thermal state unsafe or unavailable"
	}
	if s.SwapOut > 0 {
		return "host swapping"
	}
	return ""
}

func validPercent(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 100 }

type Gate struct {
	policy      Policy
	since, last time.Time
	count       int
	containers  string
	initialized bool
}

func NewGate(p Policy) *Gate { return &Gate{policy: p} }

func (g *Gate) Observe(now time.Time, s Sample) (bool, string) {
	reason := s.Reject(g.policy)
	if g.initialized && s.Containers != g.containers {
		reason = "container inventory changed"
	}
	if !g.last.IsZero() && now.Before(g.last) {
		reason = "clock moved backwards"
	}
	if !g.last.IsZero() && now.Sub(g.last) > g.policy.MaxGap {
		reason = "sampling gap; quiet state not established"
	}
	g.last, g.containers, g.initialized = now, s.Containers, true
	if reason != "" {
		g.count = 0
		g.since = time.Time{}
		return false, reason
	}
	if g.count == 0 {
		g.since = now
	}
	g.count++
	if g.count < g.policy.Samples || now.Sub(g.since) < g.policy.Quiet {
		return false, "waiting for continuous quiet window"
	}
	return true, ""
}
