package transport

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"

	"connectrpc.com/connect"
	"github.com/light-speak/luxo/pkg/lux/api"
	h2proto "github.com/light-speak/luxo/pkg/lux/h2transport"
	"github.com/light-speak/luxo/pkg/lux/rpc"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"luxo-benchmark/internal/generated"
)

const method = "/benchmark.Echo/Call"
const maxMessage = 2 << 20

type Server interface {
	Serve(net.Listener) error
	Close() error
}

type grpcServer struct{ *grpc.Server }

func (s grpcServer) Close() error { s.Stop(); return nil }

type luxoRPCServer struct{ *rpc.Server }

func (s luxoRPCServer) Close() error { s.Server.Close(); return nil }

type echoResolver struct{}

func (echoResolver) Echo(_ context.Context, data []byte) ([]byte, error) { return data, nil }

func NewServer(kind string) (Server, error) {
	if kind == "luxo-h2-prototype" {
		router, err := newLuxoRouter()
		if err != nil {
			return nil, err
		}
		return h2proto.NewServer(router)
	}
	if kind == "luxo-static-pooled-h2single-buffered-8k" {
		kind = "luxo-static-sized-h2single-buffered-8k"
	}
	if kind == "luxo-h2-engine" {
		return newIndependentH2Server()
	}
	size := 32 << 10
	if kind == "luxo-server-buffered-8k" || kind == "luxo-static-sized-h2single-buffered-8k" {
		size = 8 << 10
	}
	if kind == "luxo-server-buffered-16k" {
		size = 16 << 10
	}
	kind, _, buffered := readBufferVariant(kind)
	if kind == "luxo-rpc" {
		router, err := newLuxoRouter()
		if err != nil {
			return nil, err
		}
		return luxoRPCServer{rpc.NewServer(router)}, nil
	}
	if kind == "grpc" {
		return newGRPCServer(), nil
	}
	handler, err := httpHandler(kind)
	if err != nil {
		return nil, err
	}
	server := &http.Server{Handler: h2c.NewHandler(handler, &http2.Server{})}
	if buffered {
		return readBufferedServer{server, size}, nil
	}
	return server, nil
}

func newGRPCServer(options ...grpc.ServerOption) Server {
	return newGRPCServerWithEcho(grpcEcho{}, options...)
}

func newGRPCServerWithEcho(handler echoRPC, options ...grpc.ServerOption) Server {
	options = append(options, grpc.MaxRecvMsgSize(maxMessage), grpc.MaxSendMsgSize(maxMessage))
	server := grpc.NewServer(options...)
	server.RegisterService(&echoService, handler)
	return grpcServer{server}
}

func httpHandler(kind string) (http.Handler, error) {
	switch kind {
	case "luxo", "luxo-static", "luxo-h2single", "luxo-sized", "luxo-static-h2single", "luxo-static-sized-h2single":
		return newLuxoRouter()
	case "rest":
		return http.HandlerFunc(restEcho), nil
	case "connect", "connect-h2single":
		return connect.NewUnaryHandler(method, func(_ context.Context, r *connect.Request[wrapperspb.BytesValue]) (*connect.Response[wrapperspb.BytesValue], error) {
			return connect.NewResponse(r.Msg), nil
		}, connect.WithCompressMinBytes(1<<30), connect.WithReadMaxBytes(maxMessage)), nil
	default:
		return nil, fmt.Errorf("unknown framework %q", kind)
	}
}

func newLuxoRouter() (*api.Router, error) {
	return newLuxoRouterWithOptions(api.RouterOptions{})
}

func newLuxoRouterWithOptions(options api.RouterOptions) (*api.Router, error) {
	return newLuxoRouterWithEcho(options, echoResolver{})
}

func newLuxoRouterWithEcho(options api.RouterOptions, resolver generated.NativeResolver) (*api.Router, error) {
	router := api.NewRouterWithOptions(options)
	ready := false
	defer func() {
		if !ready {
			_ = router.CloseRequestLogs(context.Background())
		}
	}()
	router.SetDevMode(false)
	if err := generated.RegisterSchema(router.Schema); err != nil {
		return nil, err
	}
	if err := generated.RegisterHandlers(router, &generated.App{Resolver: resolver}); err != nil {
		return nil, err
	}
	if err := router.Prepare(); err != nil {
		return nil, err
	}
	ready = true
	return router, nil
}

type envelope struct {
	Data []byte `json:"data"`
}

func restEcho(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	var value envelope
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxMessage))
	if err := decoder.Decode(&value); err != nil {
		http.Error(w, "invalid request", 400)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		return
	}
}
