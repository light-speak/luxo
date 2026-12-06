// lrpc-fairness uses one production TCP client pool for both calls and streams.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"luxo-benchmark/internal/load"
)

const rejectionProbes = 16

type configuration struct {
	MaxOpen, UnaryReserve, Streams int
	Workers, PayloadBytes          int
	Warmup, Duration, StreamPeriod time.Duration
}

type latency struct {
	Count               int
	P50Ns, P95Ns, P99Ns int64
}

type capacityCheck struct {
	Rejected                 latency
	CancellationNs, ReopenNs int64
	UnaryHeld, UnaryVerified int
}

type processResources struct {
	UserCPUNs, SystemCPUNs int64
	PeakRSSBytes           int64
}

type report struct {
	Configuration                   configuration
	Warmup, Unary                   load.Result
	Stream                          latency
	Capacity                        capacityCheck
	AcceptedConnectionsBeforeTiming int64
	AcceptedConnections             int64
	GoroutinesBeforeTiming          int
	FDsBeforeTiming                 *int `json:",omitempty"`
	Resources                       processResources
	Valid                           bool
	Error                           string
}

func main() {
	var cfg configuration
	flag.IntVar(&cfg.MaxOpen, "max-open", 32, "total LRPC connections")
	flag.IntVar(&cfg.UnaryReserve, "unary-reserve", 8, "connections reserved for unary calls")
	flag.IntVar(&cfg.Streams, "streams", 0, "long-lived streams in the shared pool")
	flag.IntVar(&cfg.Workers, "concurrency", 8, "closed-loop unary workers")
	flag.IntVar(&cfg.PayloadBytes, "size", 4096, "unary echo payload size")
	flag.DurationVar(&cfg.Warmup, "warmup", 5*time.Second, "unary warmup")
	flag.DurationVar(&cfg.Duration, "duration", 10*time.Second, "measurement duration")
	flag.DurationVar(&cfg.StreamPeriod, "stream-period", 0, "interval between messages; zero holds the stream idle")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	result, err := run(ctx, cfg)
	result.Valid = err == nil
	if err != nil {
		result.Error = err.Error()
	}
	err = errors.Join(err, json.NewEncoder(os.Stdout).Encode(result))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func (cfg configuration) validate() error {
	if cfg.MaxOpen < 2 || cfg.UnaryReserve < 1 || cfg.UnaryReserve >= cfg.MaxOpen ||
		cfg.Streams < 0 || cfg.Streams > cfg.MaxOpen-cfg.UnaryReserve {
		return errors.New("invalid stream capacity or unary reservation")
	}
	if cfg.Workers < 1 || cfg.Workers > 64 || cfg.PayloadBytes < 1 || cfg.PayloadBytes > 65536 ||
		cfg.Warmup <= 0 || cfg.Duration <= 0 || cfg.StreamPeriod < 0 {
		return errors.New("invalid timing or unary workload")
	}
	if cfg.StreamPeriod > 0 && (cfg.Streams == 0 || cfg.StreamPeriod >= cfg.Duration) {
		return errors.New("active stream cadence must allow messages during measurement")
	}
	return nil
}

func run(ctx context.Context, cfg configuration) (result report, err error) {
	result.Configuration = cfg
	if err = cfg.validate(); err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(ctx, cfg.Warmup+cfg.Duration+30*time.Second)
	defer cancel()
	origin := time.Now()
	fixture, err := newFixture(cfg, origin)
	if err != nil {
		return result, err
	}
	defer func() { err = errors.Join(err, fixture.close()) }()
	window := new(timingWindow)
	streams := streamGroup{origin: origin, client: fixture.client, window: window, expectMessages: cfg.StreamPeriod > 0}
	defer func() {
		var closeErr error
		result.Stream, closeErr = streams.close()
		err = errors.Join(err, closeErr)
	}()
	if err = streams.fill(ctx, cfg.Streams); err != nil {
		return result, err
	}
	if cfg.Streams == cfg.MaxOpen-cfg.UnaryReserve {
		result.Capacity, err = fixture.checkReservedCalls(ctx, &streams, min(cfg.Workers, cfg.UnaryReserve))
		if err != nil {
			return result, err
		}
	}
	payload := make([]byte, cfg.PayloadBytes)
	random := rand.New(rand.NewPCG(21, 34))
	for i := range payload {
		payload[i] = byte(random.Uint64())
	}
	result.Warmup, err = load.Run(ctx, fixture.call, payload, cfg.Workers, cfg.Warmup)
	if err != nil {
		return result, err
	}
	result.GoroutinesBeforeTiming = runtime.NumGoroutine()
	result.FDsBeforeTiming = openDescriptorCount()
	result.AcceptedConnectionsBeforeTiming = fixture.listener.accepted.Load()
	before, err := processUsage()
	if err != nil {
		return result, err
	}
	window.start.Store(int64(time.Since(origin)))
	result.Unary, err = load.Run(ctx, fixture.call, payload, cfg.Workers, cfg.Duration)
	window.end.Store(int64(time.Since(origin)))
	result.AcceptedConnections = fixture.listener.accepted.Load()
	after, usageErr := processUsage()
	if usageErr == nil {
		result.Resources = processResources{
			UserCPUNs: after.UserCPUNs - before.UserCPUNs, SystemCPUNs: after.SystemCPUNs - before.SystemCPUNs,
			PeakRSSBytes: after.PeakRSSBytes,
		}
	}
	return result, errors.Join(err, usageErr)
}

func processUsage() (processResources, error) {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return processResources{}, err
	}
	rss := usage.Maxrss
	if runtime.GOOS == "linux" {
		rss *= 1024
	}
	return processResources{UserCPUNs: usage.Utime.Nano(), SystemCPUNs: usage.Stime.Nano(), PeakRSSBytes: rss}, nil
}

func openDescriptorCount() *int {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return nil
	}
	// Reading the proc directory opens one descriptor during the observation.
	count := len(entries) - 1
	return &count
}

func summarize(histogram *load.Histogram, count int) latency {
	return latency{Count: count, P50Ns: int64(histogram.Quantile(0.50)),
		P95Ns: int64(histogram.Quantile(0.95)), P99Ns: int64(histogram.Quantile(0.99))}
}
