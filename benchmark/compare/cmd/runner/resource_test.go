package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestReadResource(t *testing.T) {
	valid := `{"read":"2026-10-14T00:00:00Z","cpu_stats":{"cpu_usage":{"total_usage":1}},"memory_stats":{"usage":1,"limit":2}}`
	for _, body := range []string{`{}`, `invalid`, valid} {
		t.Run(body, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.Contains(r.URL.RawQuery, "one-shot=true") {
					t.Error(r.URL)
				}
				_, _ = w.Write([]byte(body))
			}))
			defer server.Close()
			client := server.Client()
			client.Transport = rewriteTransport{base: client.Transport, target: server.URL}
			_, err := readResource(context.Background(), client, "test")
			if (body == valid) != (err == "") {
				t.Fatal("incorrect validation", err)
			}
		})
	}
}

func TestResourceDocker(t *testing.T) {
	if os.Getenv("LUXO_RESOURCE_DOCKER_TEST") != "1" {
		t.Skip("opt-in dedicated Docker fixture")
	}
	ctx := context.Background()
	name := "luxo-bench-server-resource-test-" + time.Now().Format("150405.000000000")
	if _, err := docker(ctx, "run", "-d", "--pull=never", "--name", name, "--label", "luxo.benchmark=true", "--memory", "128m", "--read-only", "luxo-client-tls-before:20261014", "-framework", "luxo-h2-prototype"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := removeContainer(name); err != nil {
			t.Error(err)
		}
	})
	client, err := resourceClient(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	first := captureResource(ctx, client, name)
	if first.Error != "" {
		t.Fatal(first.Error)
	}
	time.Sleep(1100 * time.Millisecond)
	last := captureResource(ctx, client, name)
	if last.Error != "" {
		t.Fatal(last.Error)
	}
	if _, err := resourceCores(first.Counters, last.Counters); err != nil {
		t.Fatal(err)
	}
}

type rewriteTransport struct {
	base   http.RoundTripper
	target string
}

func (r rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req.URL.Scheme = "http"
	req.URL.Host = strings.TrimPrefix(r.target, "http://")
	return r.base.RoundTrip(req)
}

func TestResourceCounters(t *testing.T) {
	var s resourceSnapshot
	if err := json.Unmarshal([]byte(`{"read":"2026-10-14T00:00:00Z","cpu_stats":{"cpu_usage":{"total_usage":2000000000}},"memory_stats":{"usage":1000,"limit":2000,"stats":{"inactive_file":100}}}`), &s); err != nil {
		t.Fatal(err)
	}
	if err := s.validate(); err != nil {
		t.Fatal(err)
	}
	if s.workingSet() != 900 {
		t.Fatal(s.workingSet())
	}
	previous := s
	s.Read = s.Read.Add(2 * time.Second)
	s.CPU.Usage.Total += 3000000000
	cores, err := resourceCores(previous, s)
	if err != nil || cores != 1.5 {
		t.Fatal(cores, err)
	}
	for _, bad := range []resourceSnapshot{{}, {Read: s.Read}, {Read: s.Read, Memory: resourceMemory{Usage: 3, Limit: 2}}} {
		if bad.validate() == nil {
			t.Fatal("accepted missing or invalid memory", bad)
		}
	}
	if _, err := resourceCores(s, previous); err == nil {
		t.Fatal("accepted reversed samples")
	}
	previous.Read = s.Read.Add(-time.Second)
	previous.CPU.Usage.Total = s.CPU.Usage.Total + 1
	if _, err := resourceCores(previous, s); err == nil {
		t.Fatal("accepted counter reset")
	}
	s.Memory.Stats = map[string]uint64{"total_inactive_file": 50}
	if s.workingSet() != 950 {
		t.Fatal("cgroup v1", s.workingSet())
	}
	s.Memory.Stats["total_inactive_file"] = 2000
	if s.workingSet() != 1000 {
		t.Fatal("cache underflow")
	}
}

func TestResourcePreservesThrottleCounters(t *testing.T) {
	raw := `{"read":"2026-10-14T00:00:00Z","cpu_stats":{"cpu_usage":{"total_usage":1},"throttling_data":{"periods":12,"throttled_periods":3,"throttled_time":400}},"memory_stats":{"usage":1,"limit":2}}`
	var snapshot resourceSnapshot
	if err := json.Unmarshal([]byte(raw), &snapshot); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"throttling_data":{"periods":12,"throttled_periods":3,"throttled_time":400}`) {
		t.Fatalf("lost counters: %s", encoded)
	}
	for _, value := range []string{`{}`, `{"periods":1,"throttled_periods":2,"throttled_time":0}`} {
		var invalid resourceSnapshot
		body := strings.Replace(raw, `{"periods":12,"throttled_periods":3,"throttled_time":400}`, value, 1)
		if err := json.Unmarshal([]byte(body), &invalid); err != nil {
			t.Fatal(err)
		}
		if invalid.validate() == nil {
			t.Fatalf("accepted invalid counters: %s", value)
		}
	}
}

func TestResourcePreservesNetworkCounters(t *testing.T) {
	raw := `{"read":"2026-10-14T00:00:00Z","cpu_stats":{"cpu_usage":{"total_usage":1}},"memory_stats":{"usage":1,"limit":2},"networks":{"eth0":{"rx_bytes":100,"tx_bytes":200,"rx_packets":3,"tx_packets":4}}}`
	var snapshot resourceSnapshot
	if err := json.Unmarshal([]byte(raw), &snapshot); err != nil {
		t.Fatal(err)
	}
	if err := snapshot.validate(); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"networks":{"eth0":{"rx_bytes":100,"tx_bytes":200,"rx_packets":3,"tx_packets":4}}`) {
		t.Fatalf("lost network counters: %s", encoded)
	}
	for _, old := range []string{`"rx_bytes":100,`, `"tx_bytes":200,`, `"rx_packets":3,`, `,"tx_packets":4`} {
		var invalid resourceSnapshot
		if err := json.Unmarshal([]byte(strings.Replace(raw, old, "", 1)), &invalid); err != nil {
			t.Fatal(err)
		}
		if invalid.validate() == nil {
			t.Fatalf("accepted incomplete network counters without %s", old)
		}
	}
}
