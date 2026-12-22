package main

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"time"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/rpc"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"luxo-benchmark/internal/generated"
)

const watchID = 2

type echoResolver struct{}

func (echoResolver) Echo(_ context.Context, data []byte) ([]byte, error) { return data, nil }

type countedListener struct {
	net.Listener
	accepted atomic.Int64
}

func (l *countedListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err == nil {
		l.accepted.Add(1)
	}
	return conn, err
}

type fixture struct {
	listener          *countedListener
	server            *rpc.Server
	client            *rpc.Client
	reserve           *reserveProbe
	done              chan error
	echoID, echoField int
}

func newFixture(cfg configuration, origin time.Time) (*fixture, error) {
	router := api.NewRouter()
	router.SetDevMode(false)
	if err := generated.RegisterSchema(router.Schema); err != nil {
		return nil, err
	}
	if err := generated.RegisterHandlers(router, &generated.App{Resolver: echoResolver{}}); err != nil {
		return nil, err
	}
	if err := registerWatch(router, origin, cfg.StreamPeriod); err != nil {
		return nil, err
	}
	reserve, err := registerReserveProbe(router)
	if err != nil {
		return nil, err
	}
	if err := router.Prepare(); err != nil {
		return nil, err
	}
	echo := router.Schema.APIs["echo"]
	if echo == nil || len(echo.Params) != 1 {
		return nil, errors.New("missing generated echo schema")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	options := rpc.DefaultPoolOptions()
	options.MaxOpen, options.MaxIdle, options.UnaryReserve = cfg.MaxOpen, cfg.MaxOpen, cfg.UnaryReserve
	client, err := generated.NewFairnessClient(listener.Addr().String(), options, router.Schema)
	if err != nil {
		listener.Close()
		return nil, err
	}
	f := &fixture{
		listener: &countedListener{Listener: listener}, server: rpc.NewServer(router), client: client,
		reserve: reserve, done: make(chan error, 1), echoID: echo.ID, echoField: echo.Params[0].ID,
	}
	go func() { f.done <- f.server.Serve(f.listener) }()
	return f, nil
}

func (f *fixture) close() error {
	f.client.Close()
	f.server.Close()
	return <-f.done
}

func (f *fixture) call(ctx context.Context, payload []byte) ([]byte, error) {
	encoder := codec.NewEncoder(make([]byte, 0, len(payload)+16))
	encoder.WriteFieldBytes(f.echoField, payload)
	encoder.WriteEnd()
	raw, err := f.client.CallWithMaskContext(ctx, "", f.echoID, nil, encoder.Bytes())
	if err != nil {
		return nil, err
	}
	decoder := codec.NewDecoder(raw)
	data := decoder.ReadBytes()
	return data, decoder.Finish()
}

func registerWatch(router *api.Router, origin time.Time, period time.Duration) error {
	const name = "benchmarkWatch"
	if err := generated.RegisterProbe(router.Schema, &schema.API{ID: watchID, Name: name, ReturnType: "Bytes", Stream: true}); err != nil {
		return err
	}
	if err := router.Registry.Register(name, watchID); err != nil {
		return err
	}
	if err := router.Registry.RegisterParams(name, nil); err != nil {
		return err
	}
	router.HandleStreamNative(name, func(ctx context.Context, _ *api.StreamParams, _ any, stream *api.Stream) error {
		return sendFrames(ctx, stream, origin, period)
	})
	return nil
}

func sendFrames(ctx context.Context, stream *api.Stream, origin time.Time, period time.Duration) error {
	if err := stream.Send(encodeFrame(0, time.Since(origin), streamPayload)); err != nil {
		return err
	}
	if period == 0 {
		<-ctx.Done()
		return ctx.Err()
	}
	ticker := time.NewTicker(period)
	defer ticker.Stop()
	for sequence := uint64(1); ; sequence++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if err := stream.Send(encodeFrame(sequence, time.Since(origin), streamPayload)); err != nil {
				return err
			}
		}
	}
}
