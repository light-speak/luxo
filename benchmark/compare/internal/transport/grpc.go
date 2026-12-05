package transport

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// The payload is an official generated Protobuf message. The service adapter
// matches generated unary dispatch; no dynamic message or custom codec is used.
type echoRPC interface {
	Call(context.Context, *wrapperspb.BytesValue) (*wrapperspb.BytesValue, error)
}
type grpcEcho struct{}

func (grpcEcho) Call(_ context.Context, r *wrapperspb.BytesValue) (*wrapperspb.BytesValue, error) {
	return r, nil
}

var echoService = grpc.ServiceDesc{
	ServiceName: "benchmark.Echo",
	HandlerType: (*echoRPC)(nil),
	Methods:     []grpc.MethodDesc{{MethodName: "Call", Handler: dispatchEcho}},
}

func dispatchEcho(server any, ctx context.Context, decode func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
	request := new(wrapperspb.BytesValue)
	if err := decode(request); err != nil {
		return nil, err
	}
	if interceptor == nil {
		return server.(echoRPC).Call(ctx, request)
	}
	info := &grpc.UnaryServerInfo{Server: server, FullMethod: method}
	return interceptor(ctx, request, info, func(ctx context.Context, r any) (any, error) {
		return server.(echoRPC).Call(ctx, r.(*wrapperspb.BytesValue))
	})
}
