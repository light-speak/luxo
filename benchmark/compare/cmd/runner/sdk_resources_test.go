package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSDKResourceCapture(t *testing.T) {
	for _, broken := range []bool{false, true} {
		t.Run(map[bool]string{false: "valid", true: "invalid"}[broken], func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if broken {
					_, _ = w.Write([]byte(`{}`))
				} else {
					_, _ = w.Write([]byte(`{"read":"2026-10-25T00:00:00Z","cpu_stats":{"cpu_usage":{"total_usage":1}},"memory_stats":{"usage":1,"limit":2}}`))
				}
			}))
			defer server.Close()
			client := server.Client()
			client.Transport = rewriteTransport{base: client.Transport, target: server.URL}
			out := &cancelResourceWriter{cancel: cancel}
			err := captureSDKResources(ctx, client, []string{"sdk"}, out, time.Second)
			if broken != (err != nil) {
				t.Fatalf("broken=%v err=%v", broken, err)
			}
			var observation resourceObservation
			if err := json.Unmarshal(out.Bytes(), &observation); err != nil {
				t.Fatal(err)
			}
			if observation.Container != "sdk" || (observation.Error != "") != broken {
				t.Fatal(observation)
			}
		})
	}
}

type cancelResourceWriter struct {
	bytes.Buffer
	cancel context.CancelFunc
}

func (w *cancelResourceWriter) Write(p []byte) (int, error) {
	n, err := w.Buffer.Write(p)
	w.cancel()
	return n, err
}

type failedResourceWriter struct{}

func (failedResourceWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestSDKResourceValidation(t *testing.T) {
	for _, names := range [][]string{nil, {""}, {"sdk", "sdk"}} {
		if err := captureSDKResources(context.Background(), nil, names, &bytes.Buffer{}, time.Second); err == nil {
			t.Fatal("accepted", names)
		}
	}
	if err := captureSDKResources(context.Background(), nil, []string{"sdk"}, &bytes.Buffer{}, 0); err == nil {
		t.Fatal("zero interval")
	}
}

func TestSDKResourceWriteFailureAndCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := captureSDKResources(ctx, nil, []string{"sdk"}, &bytes.Buffer{}, time.Second); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{}`)) }))
	defer server.Close()
	client := server.Client()
	client.Transport = rewriteTransport{base: client.Transport, target: server.URL}
	err := captureSDKResources(context.Background(), client, []string{"sdk"}, failedResourceWriter{}, time.Second)
	if err == nil || err.Error() != "write failed" {
		t.Fatal(err)
	}
	for _, duration := range []time.Duration{0, 11 * time.Minute} {
		if err := runSDKResourceCapture(context.Background(), "sdk", duration, &bytes.Buffer{}); err == nil {
			t.Fatal(duration)
		}
	}
}

func TestSDKResourceCancellationDuringObservation(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel(errors.New("normal sampler shutdown"))
		<-r.Context().Done()
	}))
	defer server.Close()
	client := server.Client()
	client.Transport = rewriteTransport{base: client.Transport, target: server.URL}
	var out bytes.Buffer
	if err := captureSDKResources(ctx, client, []string{"sdk"}, &out, time.Second); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("cancelled observation emitted as invalid data: %s", out.String())
	}
}

func TestSDKSingleSnapshot(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"read":"2026-10-25T00:00:00Z","cpu_stats":{"cpu_usage":{"total_usage":1}},"memory_stats":{"usage":1,"limit":2}}`))
	}))
	defer server.Close()
	client := server.Client()
	client.Transport = rewriteTransport{base: client.Transport, target: server.URL}
	var out bytes.Buffer
	if err := captureSDKResourceSnapshot(context.Background(), client, []string{"client", "server"}, &out); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(&out)
	for _, name := range []string{"client", "server"} {
		var value resourceObservation
		if err := decoder.Decode(&value); err != nil {
			t.Fatal(err)
		}
		if value.Container != name || value.Error != "" {
			t.Fatal(value)
		}
	}
	if decoder.More() {
		t.Fatal("extra snapshots")
	}
	for _, names := range [][]string{nil, {""}, {"client", "client"}} {
		if err := captureSDKResourceSnapshot(context.Background(), client, names, &bytes.Buffer{}); err == nil {
			t.Fatal("accepted invalid names")
		}
	}
	if err := captureSDKResourceSnapshot(context.Background(), client, []string{"client"}, failedResourceWriter{}); err == nil {
		t.Fatal("ignored write error")
	}
}
