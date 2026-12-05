package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"luxo-benchmark/internal/load"
	"luxo-benchmark/internal/profile"
	"luxo-benchmark/internal/transport"
)

var goHTTP2ClientProfile = "stock"

type report struct {
	GoHTTP2ClientProfile                    string
	Framework, Address, PayloadSHA256, Mode string
	Size, Concurrency                       int
	Warmup, Measurement                     load.Result
	Valid                                   bool
	Error                                   string
	WarmupStarted, MeasurementStarted       time.Time
}

func main() {
	kind := flag.String("framework", "", "framework")
	address := flag.String("address", "127.0.0.1:8080", "server")
	size := flag.Int("size", 4096, "payload bytes")
	workers := flag.Int("concurrency", 8, "closed-loop workers")
	warm := flag.Duration("warmup", 5*time.Second, "warm-up duration")
	duration := flag.Duration("duration", 10*time.Second, "measurement duration")
	startFile := flag.String("start-file", "", "wait for coordinator before warm-up")
	profilePrefix := flag.String("profile", "", "diagnostic CPU/allocation output prefix; not for throughput comparisons")
	flag.Parse()
	if err := load.WaitStart(context.Background(), *startFile); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var r report
	err := profile.Run(*profilePrefix, func() error {
		var runErr error
		r, runErr = run(*kind, *address, *size, *workers, *warm, *duration)
		return runErr
	})
	if err != nil {
		r.Error = err.Error()
	}
	r.Valid = err == nil
	if encodeErr := json.NewEncoder(os.Stdout).Encode(r); encodeErr != nil {
		fmt.Fprintln(os.Stderr, encodeErr)
		os.Exit(1)
	}
	if err != nil {
		os.Exit(1)
	}
}

func run(kind, address string, size, workers int, warm, duration time.Duration) (report, error) {
	r := report{GoHTTP2ClientProfile: goHTTP2ClientProfile, Framework: kind, Address: address, Size: size, Concurrency: workers, Mode: "h2c; no TLS/compression/auth/observability; closed-loop Go client"}
	if mode := os.Getenv("LUXO_BENCH_REQUEST_LOGS"); mode != "" {
		r.Mode = "h2c; count-and-discard request logs=" + mode + "; no TLS/compression/auth/metrics/trace; closed-loop Go client"
	}
	if kind == "luxo-rpc" {
		r.Mode = "Luxo TCP RPC; no TLS/auth/observability; closed-loop Go client; production connection pool"
	}
	if size < 0 || size > 65536 {
		return r, fmt.Errorf("size must be 0..65536")
	}
	client, err := configuredClient(kind, address)
	if err != nil {
		return r, err
	}
	defer client.Close()
	if os.Getenv("LUXO_BENCH_TLS") == "1" {
		r.Mode = "HTTP/2 TLS1.3; verified benchmark certificate; no compression/auth/observability; closed-loop Go client"
	}
	payload := make([]byte, size)
	for i := range payload {
		payload[i] = byte(i * 31)
	}
	r.PayloadSHA256 = fmt.Sprintf("%x", sha256.Sum256(payload))
	r.WarmupStarted = time.Now()
	r.Warmup, err = load.Run(context.Background(), client.Call, payload, workers, warm)
	if err != nil {
		return r, err
	}
	r.MeasurementStarted = time.Now()
	r.Measurement, err = load.Run(context.Background(), client.Call, payload, workers, duration)
	return r, err
}

func configuredClient(kind, address string) (*transport.Client, error) {
	if os.Getenv("LUXO_BENCH_TLS") != "1" {
		return transport.NewClient(kind, address)
	}
	cert, err := os.ReadFile("/server.crt")
	if err != nil {
		return nil, err
	}
	return transport.NewTLSClient(kind, address, cert)
}
