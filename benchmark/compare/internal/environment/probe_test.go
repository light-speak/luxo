package environment

import (
	"math"
	"testing"
)

func TestDockerParsing(t *testing.T) {
	var sample Sample
	raw := `{"ID":"b","CPUPerc":"4%","MemPerc":"20%","MemUsage":"512MiB / 2.5GiB"}
{"ID":"a","CPUPerc":"2%","MemPerc":"10%","MemUsage":"256MiB / 2.5GiB"}`
	if err := parseDockerStats(raw, 4<<30, "engine", &sample); err != nil {
		t.Fatal(err)
	}
	if sample.DockerCPU != 6 || sample.DockerMemory != 18.75 || sample.Containers != "a,b,engine" || sample.MaxContainerMemory != 20 {
		t.Fatal(sample)
	}
	for _, raw := range []string{`broken`, `{"ID":"a","CPUPerc":"bad"}`, `{"ID":"a","CPUPerc":"1%","MemPerc":"bad"}`, `{"ID":"a","CPUPerc":"1%","MemPerc":"1%","MemUsage":"broken"}`} {
		if err := parseDockerStats(raw, 4<<30, "engine", &Sample{}); err == nil {
			t.Fatal(raw)
		}
	}
}

func TestNumericTelemetryCannotBypassGate(t *testing.T) {
	for _, value := range []float64{math.NaN(), math.Inf(1), -1} {
		s := healthy()
		s.DockerCPU = value
		if s.Reject(DefaultPolicy()) == "" {
			t.Fatal(value)
		}
		s = healthy()
		s.DockerMemory = value
		if s.Reject(DefaultPolicy()) == "" {
			t.Fatal(value)
		}
	}
}
