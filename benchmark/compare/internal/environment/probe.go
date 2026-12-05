package environment

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

var idlePattern = regexp.MustCompile(`([0-9.]+)% idle`)
var swapPattern = regexp.MustCompile(`\d+\((\d+)\) swapouts`)

func parseHost(text string) (float64, uint64, error) {
	idles, swaps := idlePattern.FindAllStringSubmatch(text, -1), swapPattern.FindAllStringSubmatch(text, -1)
	if len(idles) < 2 || len(swaps) < 2 {
		return 0, 0, fmt.Errorf("top did not return two complete samples")
	}
	idle, err := strconv.ParseFloat(idles[len(idles)-1][1], 64)
	if err != nil {
		return 0, 0, err
	}
	swap, err := strconv.ParseUint(swaps[len(swaps)-1][1], 10, 64)
	return idle, swap, err
}

func output(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return nil, fmt.Errorf("%s probe: %w", name, err)
	}
	return data, nil
}

func Probe(ctx context.Context) Sample {
	s := Sample{At: time.Now()}
	if err := probeHost(ctx, &s); err != nil {
		s.Error = err.Error()
		return s
	}
	if err := probeDocker(ctx, &s); err != nil {
		s.Error = err.Error()
	}
	return s
}

func probeHost(ctx context.Context, s *Sample) error {
	if runtime.GOOS != "darwin" {
		return fmt.Errorf("host probe currently requires macOS; do not infer Linux host health from a container")
	}
	raw, err := output(ctx, "top", "-l", "2", "-s", "1", "-n", "0")
	if err != nil {
		return err
	}
	s.HostIdle, s.SwapOut, err = parseHost(string(raw))
	if err != nil {
		return err
	}
	thermal, err := output(ctx, "pmset", "-g", "therm")
	if err != nil {
		return err
	}
	s.ThermalOK = strings.Contains(string(thermal), "No thermal warning level has been recorded") && strings.Contains(string(thermal), "No performance warning level has been recorded")
	return nil
}

func probeDocker(ctx context.Context, s *Sample) error {
	start := time.Now()
	raw, err := output(ctx, "docker", "info", "--format", "{{json .}}")
	s.DockerPing = time.Since(start)
	if err != nil {
		return err
	}
	var info struct {
		NCPU     int
		MemTotal int64
		ID       string
	}
	if err = json.Unmarshal(raw, &info); err != nil {
		return err
	}
	if info.NCPU < 1 || info.MemTotal < 1 || info.ID == "" {
		return fmt.Errorf("incomplete Docker resource information")
	}
	s.DockerCPUs = info.NCPU
	raw, err = output(ctx, "docker", "stats", "--no-stream", "--format", "{{json .}}")
	if err != nil {
		return err
	}
	return parseDockerStats(string(raw), info.MemTotal, info.ID, s)
}

func parseDockerStats(raw string, total int64, daemon string, s *Sample) error {
	ids := []string{daemon}
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		if line == "" {
			continue
		}
		var row struct{ ID, CPUPerc, MemPerc, MemUsage string }
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return err
		}
		cpu, err := strconv.ParseFloat(strings.TrimSuffix(row.CPUPerc, "%"), 64)
		if err != nil {
			return err
		}
		memory, err := strconv.ParseFloat(strings.TrimSuffix(row.MemPerc, "%"), 64)
		if err != nil {
			return err
		}
		used, err := memoryBytes(strings.TrimSpace(strings.SplitN(row.MemUsage, "/", 2)[0]))
		if err != nil {
			return err
		}
		if row.ID == "" || !validPercent(memory) || cpu < 0 {
			return fmt.Errorf("invalid Docker stats row")
		}
		s.DockerCPU += cpu
		s.DockerMemory += used / float64(total) * 100
		s.MaxContainerMemory = max(s.MaxContainerMemory, memory)
		ids = append(ids, row.ID)
	}
	sort.Strings(ids)
	s.Containers = strings.Join(ids, ",")
	return nil
}

func memoryBytes(value string) (float64, error) {
	for _, unit := range []struct {
		name  string
		scale float64
	}{{"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}, {"GB", 1e9}, {"MB", 1e6}, {"kB", 1e3}, {"B", 1}} {
		if prefix, ok := strings.CutSuffix(value, unit.name); ok {
			n, err := strconv.ParseFloat(strings.TrimSpace(prefix), 64)
			if err != nil {
				return 0, err
			}
			if n < 0 {
				return 0, fmt.Errorf("negative memory")
			}
			return n * unit.scale, nil
		}
	}
	return 0, fmt.Errorf("unrecognized memory unit: %q", value)
}
