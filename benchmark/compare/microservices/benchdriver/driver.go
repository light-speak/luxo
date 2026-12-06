package benchdriver

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"luxo-benchmark/internal/load"
)

type Session struct {
	Call  load.Call
	Close func() error
}

type Server struct {
	Run  func(context.Context) error
	Stop func(context.Context) error
}

type Adapter struct {
	Name, Mode string
	Dial       func(context.Context, string) (Session, error)
	Bind       func(net.Listener, load.Call) Server
}

type result struct {
	GoHTTP2ClientProfile                    string
	Framework, Address, PayloadSHA256, Mode string
	Size, Concurrency                       int
	Warmup, Measurement                     load.Result
	Valid                                   bool
	Error                                   string
	WarmupStarted, MeasurementStarted       time.Time
}

func Echo(_ context.Context, payload []byte) ([]byte, error) { return payload, nil }

func Main(adapter Adapter) {
	if err := execute(adapter); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func execute(adapter Adapter) error {
	role := flag.String("role", filepath.Base(os.Args[0]), "server or client")
	framework := flag.String("framework", adapter.Name, "benchmark implementation")
	listen := flag.String("listen", ":8080", "incoming RPC endpoint")
	address := flag.String("address", "127.0.0.1:8080", "RPC endpoint to measure")
	downstream := flag.String("downstream", "", "next RPC endpoint for a forwarding server")
	transform := flag.Bool("transform", false, "transform the downstream reply or check for that transformation")
	count := flag.Bool("count-calls", false, "emit the server's call count when a correctness run stops")
	size := flag.Int("size", 4096, "payload bytes")
	workers := flag.Int("concurrency", 8, "closed-loop workers")
	warm := flag.Duration("warmup", 5*time.Second, "warm-up duration")
	duration := flag.Duration("duration", 10*time.Second, "measurement duration")
	start := flag.String("start-file", "", "wait for the coordinator before warm-up")
	flag.Parse()
	if *framework != adapter.Name || os.Getenv("LUXO_BENCH_TLS") == "1" {
		return fmt.Errorf("expected the %s cleartext benchmark", adapter.Name)
	}
	switch *role {
	case "server":
		return serve(adapter, *listen, *downstream, *transform, *count)
	case "client":
		if *size < 0 || *size > 65536 || (*transform && *size == 0) {
			return errors.New("invalid echo payload size")
		}
		return measure(adapter, *address, *size, *workers, *warm, *duration, *start, *transform)
	default:
		return fmt.Errorf("unknown benchmark role %q", *role)
	}
}

func serve(adapter Adapter, address, downstream string, transform, count bool) (err error) {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	defer listener.Close()
	call := load.Call(Echo)
	if downstream != "" {
		session, dialErr := adapter.Dial(ctx, downstream)
		if dialErr != nil {
			return dialErr
		}
		defer func() { err = errors.Join(err, session.Close()) }()
		call = session.Call
	}
	call = withTransformation(call, transform)
	if count {
		var requests atomic.Uint64
		handle := call
		call = func(ctx context.Context, payload []byte) ([]byte, error) {
			requests.Add(1)
			return handle(ctx, payload)
		}
		defer func() {
			record := struct{ ServerCalls uint64 }{requests.Load()}
			err = errors.Join(err, json.NewEncoder(os.Stdout).Encode(record))
		}()
	}
	server := adapter.Bind(listener, call)
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		return server.Stop(shutdown)
	}
}

func withTransformation(call load.Call, transform bool) load.Call {
	if !transform {
		return call
	}
	return func(ctx context.Context, input []byte) ([]byte, error) {
		output, err := call(ctx, input)
		if err != nil {
			return nil, err
		}
		if len(output) == 0 {
			return nil, errors.New("the transformed echo response must contain a byte")
		}
		output[0] ^= 0xff
		return output, nil
	}
}

func measure(adapter Adapter, address string, size, workers int, warm, duration time.Duration, start string, transform bool) (err error) {
	ctx := context.Background()
	if err := load.WaitStart(ctx, start); err != nil {
		return err
	}
	session, err := adapter.Dial(ctx, address)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, session.Close()) }()
	payload := make([]byte, size)
	for i := range payload {
		payload[i] = byte(i * 31)
	}
	call := withTransformation(session.Call, transform)
	report := result{GoHTTP2ClientProfile: "stock", Framework: adapter.Name, Address: address, Mode: adapter.Mode,
		Size: size, Concurrency: workers, PayloadSHA256: fmt.Sprintf("%x", sha256.Sum256(payload))}
	report.WarmupStarted = time.Now()
	report.Warmup, err = load.Run(ctx, call, payload, workers, warm)
	if err == nil {
		report.MeasurementStarted = time.Now()
		report.Measurement, err = load.Run(ctx, call, payload, workers, duration)
	}
	report.Valid = err == nil
	if err != nil {
		report.Error = err.Error()
	}
	return errors.Join(err, json.NewEncoder(os.Stdout).Encode(report))
}
