package main

import (
	"context"
	"net"

	"luxo-benchmark/internal/load"
	"luxo-benchmark/internal/transport"
	"luxo-benchmark/microservices/benchdriver"
)

var framework = "luxo-rpc"

func main() {
	benchdriver.Main(benchdriver.Adapter{
		Name: framework,
		Mode: "stock " + framework + " over cleartext TCP",
		Dial: dial,
		Bind: bind,
	})
}

func dial(_ context.Context, address string) (benchdriver.Session, error) {
	client, err := transport.NewClient(framework, address)
	if err != nil {
		return benchdriver.Session{}, err
	}
	return benchdriver.Session{Call: client.Call, Close: func() error {
		client.Close()
		return nil
	}}, nil
}

func bind(listener net.Listener, call load.Call) benchdriver.Server {
	server, err := transport.NewEchoServer(framework, call)
	if err != nil {
		return benchdriver.Server{Run: func(context.Context) error { return err }, Stop: func(context.Context) error { return nil }}
	}
	return benchdriver.Server{
		Run:  func(context.Context) error { return server.Serve(listener) },
		Stop: func(context.Context) error { return server.Close() },
	}
}
