package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestResourceObserverKeepsSamplingOnOneClock(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/stats") || r.URL.Query().Get("one-shot") != "true" {
			http.Error(w, "unexpected stats request", http.StatusBadRequest)
			return
		}
		var snapshot resourceSnapshot
		snapshot.Read = time.Now()
		snapshot.CPU.Usage.Total = 3
		snapshot.Memory.Limit = 1024
		if err := json.NewEncoder(w).Encode(snapshot); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	client := server.Client()
	transport := client.Transport
	client.Transport = observerTestTransport{server.URL, transport}
	var output bytes.Buffer
	requests := strings.NewReader("[\"server\",\"client\"]\n[\"client\"]\n")
	if err := serveResourceObservations(t.Context(), client, requests, &output); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(&output)
	var origin time.Time
	for _, names := range [][]string{{"server", "client"}, {"client"}} {
		var observations []resourceObservation
		if err := decoder.Decode(&observations); err != nil {
			t.Fatal(err)
		}
		if err := verifyResourceObservations(observations, names); err != nil {
			t.Fatal(err)
		}
		for _, item := range observations {
			if origin.IsZero() {
				origin = item.ObserverClock.Origin
			}
			if !item.ObserverClock.Origin.Equal(origin) {
				t.Fatal("observer changed its monotonic origin between samples")
			}
		}
	}
	if err := decoder.Decode(new(resourceObservation)); err != io.EOF {
		t.Fatalf("unexpected trailing reply: %v", err)
	}
	if err := serveResourceObservations(t.Context(), client, strings.NewReader("[\"dupe\",\"dupe\"]"), io.Discard); err == nil {
		t.Fatal("observer accepted an invalid container list")
	}
}

type observerTestTransport struct {
	url       string
	transport http.RoundTripper
}

func (t observerTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	next := req.Clone(req.Context())
	next.URL.Host = strings.TrimPrefix(t.url, "http://")
	return t.transport.RoundTrip(next)
}

func TestResourceObservationRejectsBadClockAndIdentity(t *testing.T) {
	start := time.Date(2026, time.November, 19, 0, 0, 0, 0, time.UTC)
	var clean resourceObservation
	clean.Container = "server"
	clean.Started = start.Add(time.Second)
	clean.Finished = clean.Started.Add(time.Millisecond)
	clean.Counters.Read = clean.Started.Add(time.Microsecond)
	clean.Counters.CPU.Usage.Total = 3
	clean.Counters.Memory.Limit = 1024
	for _, test := range []struct {
		name   string
		mutate func(*resourceObservation)
		valid  bool
	}{
		{"valid", func(*resourceObservation) {}, true},
		{"wrong container", func(r *resourceObservation) { r.Container = "unrelated" }, false},
		{"no observer clock", func(r *resourceObservation) { r.ObserverClock = nil }, false},
		{"read before request", func(r *resourceObservation) { r.Counters.Read = start }, false},
		{"read after request", func(r *resourceObservation) { r.Counters.Read = r.Finished.Add(1) }, false},
		{"wall gain", func(r *resourceObservation) { r.ObserverClock.Elapsed -= 2*time.Millisecond + 1 }, false},
		{"wall loss", func(r *resourceObservation) { r.ObserverClock.Elapsed += 2*time.Millisecond + 1 }, false},
		{"invalid resource", func(r *resourceObservation) { r.Counters.Memory.Limit = 0 }, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			observation := clean
			observation.ObserverClock = &resourceObserverClock{Origin: start, Elapsed: clean.Finished.Sub(start)}
			test.mutate(&observation)
			if err := verifyResourceObservations([]resourceObservation{observation}, []string{"server"}); (err == nil) != test.valid {
				t.Fatalf("observations valid = %v, want %v: %v", err == nil, test.valid, err)
			}
		})
	}
	if err := verifyResourceObservations(nil, []string{"server"}); err == nil {
		t.Fatal("accepted a missing resource observation")
	}
}

func TestResourceObserverRejectsChangedOrigin(t *testing.T) {
	start := time.Date(2026, time.November, 19, 0, 0, 0, 0, time.UTC)
	observation := resourceObservation{Container: "client", Started: start, Finished: start.Add(time.Millisecond)}
	observation.Counters.Read = start
	observation.Counters.CPU.Usage.Total = 1
	observation.Counters.Memory.Limit = 1024
	observation.ObserverClock = &resourceObserverClock{Origin: start, Elapsed: time.Millisecond}
	var replies bytes.Buffer
	encoder := json.NewEncoder(&replies)
	if err := encoder.Encode([]resourceObservation{observation}); err != nil {
		t.Fatal(err)
	}
	observation.ObserverClock.Origin = start.Add(-time.Millisecond)
	observation.ObserverClock.Elapsed += time.Millisecond
	if err := encoder.Encode([]resourceObservation{observation}); err != nil {
		t.Fatal(err)
	}
	requests, readings := json.NewEncoder(io.Discard), json.NewDecoder(&replies)
	var origin time.Time
	for i, wantError := range []bool{false, true} {
		err := readResourceObservationBatch(requests, readings, []string{"client"}, requests, &origin, time.Time{})
		if (err != nil) != wantError {
			t.Fatalf("reply %d: want error %t, got %v", i+1, wantError, err)
		}
	}
}

func TestResourceObserverProcessStopsAtEndOfStream(t *testing.T) {
	start := time.Date(2026, time.November, 19, 0, 0, 0, 0, time.UTC)
	observation := resourceObservation{
		Container: "client", Started: start, Finished: start.Add(time.Millisecond),
		ObserverClock: &resourceObserverClock{Origin: start, Elapsed: time.Millisecond},
	}
	observation.Counters.Read = start
	observation.Counters.CPU.Usage.Total = 1
	observation.Counters.Memory.Limit = 1024
	reply, err := json.Marshal([]resourceObservation{observation})
	if err != nil {
		t.Fatal(err)
	}
	// Wait for EOF after the reply so success requires closing the requests pipe.
	script := "#!/bin/sh\nIFS= read -r request || exit 1\n[ \"$request\" = '[\"client\"]' ] || exit 1\nprintf '%s\\n' '" + string(reply) + "'\n! IFS= read -r extra\n"
	program := writeTestResourceObserver(t, script)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	capture, stop, err := openResourceCapture(ctx, program, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := capture([]string{"client"}, json.NewEncoder(&output)); err != nil {
		_ = stop()
		t.Fatal(err)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	var logged resourceObservation
	if err := json.Unmarshal(output.Bytes(), &logged); err != nil || logged.Container != "client" {
		t.Fatalf("bad recorded observation: %s (%v)", &output, err)
	}
	if _, _, err := openResourceCapture(ctx, program+"-missing", time.Time{}); err == nil {
		t.Fatal("missing helper did not fail")
	}
}

func TestResourceObserverCancellationUnblocksRead(t *testing.T) {
	program := writeTestResourceObserver(t, "#!/bin/sh\nwhile IFS= read -r line; do :; done\n")
	ctx, cancel := context.WithCancel(t.Context())
	capture, stop, err := openResourceCapture(ctx, program, time.Time{})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- capture([]string{"client"}, json.NewEncoder(io.Discard)) }()
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Error("resource capture succeeded without a reply")
		}
	case <-time.After(4 * time.Second):
		t.Error("resource capture remained blocked after cancellation")
	}
	_ = stop()
}

func writeTestResourceObserver(t *testing.T, script string) string {
	t.Helper()
	base, err := filepath.Abs("../../../../.tmp")
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.CreateTemp(base, "runner-resource-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(file.Name()); err != nil {
			t.Error(err)
		}
	})
	defer file.Close()
	if _, err := file.WriteString(script); err != nil {
		t.Fatal(err)
	}
	if err := file.Chmod(0700); err != nil {
		t.Fatal(err)
	}
	return file.Name()
}
