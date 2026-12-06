package main

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/cloudwego/kitex/client"
	"github.com/cloudwego/kitex/pkg/connpool"
	remoteconnpool "github.com/cloudwego/kitex/pkg/remote/connpool"
	"github.com/cloudwego/kitex/server"
	"github.com/cloudwego/kitex/transport"

	"luxo-benchmark/internal/load"
	"luxo-benchmark/microservices/benchdriver"
	"luxo-benchmark/microservices/kitex/kitex_gen/benchmark"
	"luxo-benchmark/microservices/kitex/kitex_gen/benchmark/echo"
)

type echoService struct{ call load.Call }

func (service *echoService) Call(ctx context.Context, request *benchmark.Payload) (*benchmark.Payload, error) {
	value, err := service.call(ctx, request.Value)
	if err != nil {
		return nil, err
	}
	request.Value = value
	return request, nil
}

func newEchoServer(listener net.Listener, call load.Call) server.Server {
	return echo.NewServer(&echoService{call: call}, server.WithListener(listener))
}

type echoClient struct {
	client echo.Client
	pool   *remoteconnpool.LongPool
}

func dialEcho(address string) (echoClient, error) {
	const service = "benchmark.Echo"
	configuration := connpool.CheckPoolConfig(connpool.IdleConfig{MaxIdlePerAddress: 32, MaxIdleGlobal: 32})
	pool := remoteconnpool.NewLongPool(service, *configuration)
	rpc, err := echo.NewClient(service, client.WithHostPorts(address), client.WithTransportProtocol(transport.TTHeader),
		client.WithConnPool(pool), client.WithRPCTimeout(3*time.Second))
	if err != nil {
		return echoClient{}, errors.Join(err, pool.Close())
	}
	return echoClient{client: rpc, pool: pool}, nil
}

func (client echoClient) call(ctx context.Context, payload []byte) ([]byte, error) {
	reply, err := client.client.Call(ctx, &benchmark.Payload{Value: payload})
	if err != nil {
		return nil, err
	}
	if reply == nil {
		return nil, errors.New("Kitex returned an empty echo response")
	}
	return reply.Value, nil
}

func (client echoClient) close() error { return client.pool.Close() }

func main() {
	benchdriver.Main(benchdriver.Adapter{Name: "kitex-ttheader", Mode: "Kitex TTHeader with Kitex Protobuf and pooled TCP connections",
		Dial: func(_ context.Context, address string) (benchdriver.Session, error) {
			client, err := dialEcho(address)
			return benchdriver.Session{Call: client.call, Close: client.close}, err
		}, Bind: func(listener net.Listener, call load.Call) benchdriver.Server {
			server := newEchoServer(listener, call)
			return benchdriver.Server{
				Run:  func(context.Context) error { return server.Run() },
				Stop: func(context.Context) error { return server.Stop() },
			}
		},
	})
}
