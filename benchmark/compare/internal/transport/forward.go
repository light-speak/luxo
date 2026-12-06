package transport

import (
	"context"
	"fmt"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/rpc"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

type echoOperation func(context.Context, []byte) ([]byte, error)

func (operation echoOperation) Echo(ctx context.Context, payload []byte) ([]byte, error) {
	return operation(ctx, payload)
}

func (operation echoOperation) Call(ctx context.Context, request *wrapperspb.BytesValue) (*wrapperspb.BytesValue, error) {
	value, err := operation(ctx, request.Value)
	if err != nil {
		return nil, err
	}
	request.Value = value
	return request, nil
}

// NewEchoServer keeps the stock transport and routes the generated echo handler
// through a supplied operation, which can call a separate downstream service.
func NewEchoServer(kind string, call func(context.Context, []byte) ([]byte, error)) (Server, error) {
	if call == nil {
		return nil, fmt.Errorf("missing echo operation")
	}
	operation := echoOperation(call)
	switch kind {
	case "luxo-rpc":
		router, err := newLuxoRouterWithEcho(api.RouterOptions{}, operation)
		if err != nil {
			return nil, err
		}
		return luxoRPCServer{rpc.NewServer(router)}, nil
	case "grpc":
		return newGRPCServerWithEcho(operation), nil
	default:
		return nil, fmt.Errorf("unsupported forwarding transport %q", kind)
	}
}
