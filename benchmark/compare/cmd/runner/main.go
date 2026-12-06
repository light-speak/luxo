// runner never stops unrelated containers and never builds during measurement.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"luxo-benchmark/internal/environment"
)

type config struct {
	Image, Output                             string
	QueryAssets, QueryDatabase, QueryProtocol string
	QueryCase                                 string
	QueryGraphQL                              bool
	QueryConnect                              bool
	QueryConnectCodecs                        bool
	RequestLogs                               string
	DatabaseContainer                         string
	CandidateFramework                        string
	BaselineFramework                         string
	ResourceObserver                          string  `json:",omitempty"`
	MinHostIdle                               float64 `json:",omitempty"`
	ObserveHostCPU                            bool    `json:",omitempty"`
	ClockAlignmentRetries                     int     `json:",omitempty"`
	ServiceChain                              bool    `json:",omitempty"`
	TLS                                       bool
	Rounds, Size, Concurrency                 int
	Timeout                                   time.Duration
}
type runRecord struct {
	Round             int
	Framework         string
	Valid             bool
	Error             string
	Started, Finished time.Time
}

func main() {
	var c config
	sdkSnapshot := flag.Bool("sdk-resource-once", false, "read one raw resource snapshot per container, for measurement phase control")
	sdkReport := flag.String("sdk-resource-report", "", "SDK result JSON for same-clock resource summary")
	sdkObservations := flag.String("sdk-resource-observations", "", "raw container resource JSONL")
	sdkResources := flag.String("sdk-resources", "", "read-only comma-separated SDK/server containers; emit raw resource JSONL")
	sdkResourceDuration := flag.Duration("sdk-resource-duration", time.Minute, "maximum resource capture duration")
	resourceStream := flag.Bool("resource-stream", false, "serve resource sampling requests over stdin/stdout on the Linux Docker host")
	flag.StringVar(&c.ResourceObserver, "resource-observer", "", "executable connected to the Docker host runner's resource stream")
	codecMode := flag.Bool("codec", false, "paired generated Go codecs; requires a list-codec container image")
	flag.StringVar(&c.RequestLogs, "request-logs", "", "paired count-and-discard log diagnostic: sync, async or sampled")
	flag.BoolVar(&c.QueryGraphQL, "query-graphql", false, "include verified gqlgen fixture; requires four balanced rounds")
	flag.BoolVar(&c.QueryConnect, "query-connect", false, "include the verified Connect-Go query fixture")
	flag.BoolVar(&c.QueryConnectCodecs, "query-connect-codecs", false, "compare Connect Protobuf and JSON with identical SQL")
	flag.StringVar(&c.QueryCase, "query-case", "stable page", "verified case: stable page, projected list, wide list")
	flag.StringVar(&c.QueryAssets, "query-assets", "", "verified query bundle directory; enables database comparison")
	flag.StringVar(&c.QueryDatabase, "query-db-image", "timescale/timescaledb:latest-pg16", "existing PostgreSQL image")
	flag.StringVar(&c.QueryProtocol, "query-protocol", "h2", "h1 or h2c query transport")
	flag.BoolVar(&c.TLS, "tls", false, "paired Luxo/gRPC TLS1.3 diagnostic with verified disposable certificate")
	probeOnly := flag.Bool("probe", false, "read-only environment snapshot")
	baseline := flag.String("baseline-image", "", "compare only Luxo against this immutable baseline image, alternating order")
	flag.Float64Var(&c.MinHostIdle, "min-host-idle", 0, "optional minimum macOS CPU idle percentage for paired transport diagnostics")
	flag.BoolVar(&c.ObserveHostCPU, "observe-host-cpu", false, "sample macOS CPU ticks during paired measurement")
	flag.IntVar(&c.ClockAlignmentRetries, "retry-clock-alignment", 0, "maximum repeats of a paired run rejected for clock alignment")
	flag.BoolVar(&c.ServiceChain, "service-chain", false, "paired cleartext client → service → downstream fixture")
	flag.StringVar(&c.CandidateFramework, "candidate-framework", "luxo", "paired candidate: luxo, luxo-buffered, luxo-server-buffered[-8k|-16k] or luxo-client-buffered")
	flag.StringVar(&c.BaselineFramework, "baseline-framework", "luxo", "explicit paired baseline transport")
	flag.StringVar(&c.Image, "image", "luxo-benchmark:local", "prebuilt image")
	flag.StringVar(&c.Output, "output", "", "new directory inside project .tmp")
	flag.IntVar(&c.Rounds, "rounds", 4, "four rounds balance all framework positions")
	flag.IntVar(&c.Size, "size", 4096, "payload bytes")
	flag.IntVar(&c.Concurrency, "concurrency", 8, "workers")
	flag.DurationVar(&c.Timeout, "settle-timeout", 3*time.Minute, "maximum wait for quiet per case")
	flag.Parse()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if *resourceStream {
		if err := runResourceObserver(ctx, os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if *sdkReport != "" {
		if err := runSDKResourceSummary(*sdkReport, *sdkObservations, *sdkResources, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if *sdkSnapshot {
		if err := runSDKResourceSnapshot(ctx, *sdkResources, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if *sdkResources != "" {
		if err := runSDKResourceCapture(ctx, *sdkResources, *sdkResourceDuration, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if *probeOnly {
		sample := environment.Probe(ctx)
		if err := json.NewEncoder(os.Stdout).Encode(sample); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if sample.Error != "" {
			os.Exit(1)
		}
		return
	}
	if err := validateRunMode(c, *baseline, *codecMode); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var err error
	switch {
	case *codecMode:
		err = runCodecs(ctx, c)
	case c.QueryAssets != "":
		err = runQueries(ctx, c)
	case *baseline != "":
		err = runPaired(ctx, c, *baseline)
	default:
		err = run(ctx, c)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func validateRunMode(c config, baseline string, codecMode bool) error {
	if c.RequestLogs != "" && (baseline == "" || c.QueryAssets != "") {
		return fmt.Errorf("request logs require paired transport mode")
	}
	if err := validatePairEnvironmentMode(c, baseline, codecMode); err != nil {
		return err
	}
	if (c.QueryConnect || c.QueryConnectCodecs) && c.QueryAssets == "" {
		return fmt.Errorf("Connect query measurements require a verified query asset bundle")
	}
	if codecMode && c.ResourceObserver != "" {
		return fmt.Errorf("codec mode does not support an external resource observer")
	}
	if codecMode && baseline != "" {
		return fmt.Errorf("codec mode uses one immutable image, not a baseline image")
	}
	return nil
}

func run(ctx context.Context, c config) error {
	if c.TLS {
		return fmt.Errorf("TLS diagnostics require paired mode")
	}
	if c.Rounds < 1 || c.Rounds > 20 || c.Size < 0 || c.Size > 65536 || c.Concurrency < 1 || c.Concurrency > 64 || c.Timeout < time.Minute {
		return fmt.Errorf("invalid run configuration")
	}
	base, err := filepath.Abs("../../.tmp")
	if err != nil {
		return err
	}
	root, err := createOutput(base, c.Output)
	if err != nil {
		return err
	}
	meta := struct {
		Config            config
		Go, OS, Arch      string
		Started           time.Time
		EnvironmentPolicy environment.Policy
	}{c, runtime.Version(), runtime.GOOS, runtime.GOARCH, time.Now(), environment.DefaultPolicy()}
	if err = writeJSON(filepath.Join(root, "manifest.json"), meta); err != nil {
		return err
	}
	if c.Image, err = captureImage(ctx, c.Image, root); err != nil {
		return err
	}
	for round := 0; round < c.Rounds; round++ {
		for _, kind := range order(round) {
			if err = runCase(ctx, c, root, round, kind); err != nil {
				return err
			}
		}
	}
	return nil
}

func createOutput(base, requested string) (string, error) {
	if requested == "" {
		return "", fmt.Errorf("explicit output directory required")
	}
	base, err := filepath.EvalSymlinks(base)
	if err != nil {
		return "", err
	}
	path, err := filepath.Abs(requested)
	if err != nil {
		return "", err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	if parent != base {
		return "", fmt.Errorf("output must be a new direct child of %s", base)
	}
	path = filepath.Join(parent, filepath.Base(path))
	if err = os.Mkdir(path, 0755); err != nil {
		return "", err
	}
	return path, nil
}

func order(round int) []string {
	kinds := []string{"luxo", "grpc", "rest", "connect"}
	out := make([]string, len(kinds))
	for i := range out {
		out[i] = kinds[(i+round)%len(kinds)]
	}
	return out
}

func writeJSON(path string, value any) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	encodeErr := json.NewEncoder(f).Encode(value)
	closeErr := f.Close()
	if encodeErr != nil {
		return encodeErr
	}
	return closeErr
}
