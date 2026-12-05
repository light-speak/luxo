package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type resourceMemory struct {
	Usage uint64            `json:"usage"`
	Limit uint64            `json:"limit"`
	Stats map[string]uint64 `json:"stats"`
}

type resourceThrottling struct {
	Periods          *uint64 `json:"periods"`
	ThrottledPeriods *uint64 `json:"throttled_periods"`
	ThrottledTime    *uint64 `json:"throttled_time"`
}

type resourceNetwork struct {
	RXBytes   *uint64 `json:"rx_bytes"`
	TXBytes   *uint64 `json:"tx_bytes"`
	RXPackets *uint64 `json:"rx_packets"`
	TXPackets *uint64 `json:"tx_packets"`
}

type resourceSnapshot struct {
	Read time.Time `json:"read"`
	CPU  struct {
		Usage struct {
			Total uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
		Throttling *resourceThrottling `json:"throttling_data,omitempty"`
	} `json:"cpu_stats"`
	Memory   resourceMemory             `json:"memory_stats"`
	Networks map[string]resourceNetwork `json:"networks,omitempty"`
}

func (s resourceSnapshot) validate() error {
	for name, network := range s.Networks {
		if name == "" || network.RXBytes == nil || network.TXBytes == nil || network.RXPackets == nil || network.TXPackets == nil {
			return fmt.Errorf("missing or invalid network counters")
		}
	}
	if t := s.CPU.Throttling; t != nil {
		if t.Periods == nil || t.ThrottledPeriods == nil || t.ThrottledTime == nil || *t.ThrottledPeriods > *t.Periods {
			return fmt.Errorf("missing or invalid throttling counters")
		}
	}
	if s.Read.IsZero() || s.CPU.Usage.Total == 0 || s.Memory.Limit == 0 || s.Memory.Usage > s.Memory.Limit {
		return fmt.Errorf("missing or invalid live container counters")
	}
	return nil
}

func (s resourceSnapshot) workingSet() uint64 {
	cache, ok := s.Memory.Stats["inactive_file"]
	if !ok {
		cache = s.Memory.Stats["total_inactive_file"]
	}
	if cache > s.Memory.Usage {
		return s.Memory.Usage
	}
	return s.Memory.Usage - cache
}

// The interval is between daemon readings, not the complete benchmark run.
func resourceCores(before, after resourceSnapshot) (float64, error) {
	if err := before.validate(); err != nil {
		return 0, err
	}
	if err := after.validate(); err != nil {
		return 0, err
	}
	if !after.Read.After(before.Read) || after.CPU.Usage.Total < before.CPU.Usage.Total {
		return 0, fmt.Errorf("unordered samples or reset CPU counter")
	}
	return float64(after.CPU.Usage.Total-before.CPU.Usage.Total) / float64(after.Read.Sub(before.Read)), nil
}

func resourceClient(ctx context.Context) (*http.Client, error) {
	host := os.Getenv("DOCKER_HOST")
	if host == "" || os.Getenv("DOCKER_CONTEXT") != "" {
		raw, err := docker(ctx, "context", "inspect", "--format", "{{.Endpoints.docker.Host}}")
		if err != nil {
			return nil, err
		}
		host = strings.TrimSpace(string(raw))
	}
	u, err := url.Parse(host)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "unix" || u.Path == "" || u.Host != "" {
		return nil, fmt.Errorf("raw resource capture requires a local Unix Docker endpoint")
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", u.Path)
	}}
	return &http.Client{Transport: transport, Timeout: 5 * time.Second}, nil
}

type resourceObservation struct {
	Container         string
	Started, Finished time.Time
	Counters          resourceSnapshot
	Error             string
	ObserverClock     *resourceObserverClock `json:",omitempty"`
	HostWindow        *hostRequestWindow     `json:",omitempty"`
}

func captureResource(ctx context.Context, client *http.Client, container string) resourceObservation {
	o := resourceObservation{Container: container, Started: time.Now()}
	o.Counters, o.Error = readResource(ctx, client, container)
	o.Finished = time.Now()
	return o
}

func readResource(ctx context.Context, client *http.Client, container string) (resourceSnapshot, string) {
	var s resourceSnapshot
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/v1.41/containers/"+url.PathEscape(container)+"/stats?stream=false&one-shot=true", nil)
	if err != nil {
		return s, err.Error()
	}
	resp, err := client.Do(req)
	if err != nil {
		return s, err.Error()
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return s, fmt.Sprintf("Docker stats HTTP %d", resp.StatusCode)
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&s); err != nil {
		return s, err.Error()
	}
	if err = s.validate(); err != nil {
		return s, err.Error()
	}
	return s, ""
}
