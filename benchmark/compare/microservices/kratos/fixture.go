package main

import (
	"context"
	"net"
	"time"

	kratosgrpc "github.com/go-kratos/kratos/v3/transport/grpc"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"luxo-benchmark/internal/load"
	"luxo-benchmark/microservices/benchdriver"
	"luxo-benchmark/microservices/kratos/benchmark"
)

const maxMessage = 2 << 20

type echoService struct {
	benchmark.UnimplementedEchoServer
	call load.Call
}

func (service echoService) Call(ctx context.Context, request *wrapperspb.BytesValue) (*wrapperspb.BytesValue, error) {
	value, err := service.call(ctx, request.Value)
	if err != nil {
		return nil, err
	}
	request.Value = value
	return request, nil
}

func newEchoServer(listener net.Listener, call load.Call) *kratosgrpc.Server {
	server := kratosgrpc.NewServer(kratosgrpc.Listener(listener), kratosgrpc.Timeout(3*time.Second),
		kratosgrpc.Options(grpc.MaxRecvMsgSize(maxMessage), grpc.MaxSendMsgSize(maxMessage)))
	benchmark.RegisterEchoServer(server, echoService{call: call})
	return server
}

type echoClient struct {
	client benchmark.EchoClient
	conn   *grpc.ClientConn
}

func dialEcho(ctx context.Context, address string) (echoClient, error) {
	conn, err := kratosgrpc.NewClient(ctx, kratosgrpc.WithEndpoint("passthrough:///"+address),
		kratosgrpc.WithTimeout(3*time.Second), kratosgrpc.WithOptions(
			grpc.WithDefaultServiceConfig(`{"loadBalancingConfig":[{"pick_first":{}}]}`),
			grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxMessage), grpc.MaxCallSendMsgSize(maxMessage)),
		))
	if err != nil {
		return echoClient{}, err
	}
	return echoClient{client: benchmark.NewEchoClient(conn), conn: conn}, nil
}

func (client echoClient) call(ctx context.Context, payload []byte) ([]byte, error) {
	reply, err := client.client.Call(ctx, &wrapperspb.BytesValue{Value: payload})
	if err != nil {
		return nil, err
	}
	return reply.Value, nil
}

func (client echoClient) close() error { return client.conn.Close() }

func main() {
	benchdriver.Main(benchdriver.Adapter{Name: "kratos-grpc", Mode: "Kratos gRPC client and server with a fixed endpoint",
		Dial: func(ctx context.Context, address string) (benchdriver.Session, error) {
			client, err := dialEcho(ctx, address)
			return benchdriver.Session{Call: client.call, Close: client.close}, err
		}, Bind: func(listener net.Listener, call load.Call) benchdriver.Server {
			server := newEchoServer(listener, call)
			return benchdriver.Server{Run: server.Start, Stop: server.Stop}
		},
	})
}
