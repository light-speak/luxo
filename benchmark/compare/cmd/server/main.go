package main

import (
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"

	"luxo-benchmark/internal/profile"
	"luxo-benchmark/internal/transport"
)

func main() {
	kind := flag.String("framework", "", "luxo, grpc, rest or connect")
	address := flag.String("listen", ":8080", "listen address")
	profilePrefix := flag.String("profile", "", "diagnostic CPU/allocation output prefix; not for throughput comparisons")
	flag.Parse()
	if err := profile.Run(*profilePrefix, func() error { return serve(*kind, *address) }); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func serve(kind, address string) error {
	server, err := configuredServer(kind)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	defer listener.Close()
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(quit)
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case <-quit:
		return server.Close()
	case err := <-done:
		return err
	}
}

func configuredServer(kind string) (transport.Server, error) {
	if mode := os.Getenv("LUXO_BENCH_REQUEST_LOGS"); mode != "" {
		if os.Getenv("LUXO_BENCH_TLS") == "1" {
			return nil, fmt.Errorf("request log diagnostics require H2C")
		}
		return transport.NewRequestLogServer(kind, mode, os.Stdout)
	}
	if os.Getenv("LUXO_BENCH_TLS") != "1" {
		return transport.NewServer(kind)
	}
	cert, err := os.ReadFile("/server.crt")
	if err != nil {
		return nil, err
	}
	key, err := os.ReadFile("/server.key")
	if err != nil {
		return nil, err
	}
	return transport.NewTLSServer(kind, cert, key)
}
