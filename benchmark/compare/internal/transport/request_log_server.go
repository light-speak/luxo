package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/light-speak/luxo/pkg/lux/api"
	h2proto "github.com/light-speak/luxo/pkg/lux/h2transport"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
)

type RequestLogReport struct {
	Mode                                string
	Delivered, Bytes, Dropped, Failures uint64
}

func (r RequestLogReport) Validate(mode string, successfulCalls uint64) error {
	expected := successfulCalls
	switch mode {
	case "off":
		expected = 0
	case "sampled":
		expected /= 100
	case "sync", "async":
	default:
		return fmt.Errorf("unknown request log mode %q", mode)
	}
	if r.Mode != mode || r.Failures != 0 || r.Delivered > expected || r.Dropped != expected-r.Delivered {
		return fmt.Errorf("incomplete request log accounting: %+v, expected %d", r, expected)
	}
	if (r.Delivered == 0) != (r.Bytes == 0) {
		return fmt.Errorf("inconsistent delivered log bytes")
	}
	return nil
}

type countDiscardLogs struct{ records, bytes atomic.Uint64 }

func (w *countDiscardLogs) Write(p []byte) (int, error) {
	w.records.Add(1)
	w.bytes.Add(uint64(len(p)))
	return len(p), nil
}

type drainingLogServer interface {
	Server
	Shutdown(context.Context) error
}
type requestLogServer struct {
	drainingLogServer
	router *api.Router
	sink   *countDiscardLogs
	mode   string
	output io.Writer
	once   sync.Once
	err    error
}

// NewRequestLogServer measures count-and-discard output, not disk durability.
func NewRequestLogServer(kind, mode string, output io.Writer) (Server, error) {
	if output == nil || (kind != "luxo" && kind != "luxo-h2-prototype") {
		return nil, fmt.Errorf("unsupported request log diagnostic")
	}
	if err := (RequestLogReport{Mode: mode}).Validate(mode, 0); err != nil {
		return nil, err
	}
	sink := new(countDiscardLogs)
	options := api.RouterOptions{RequestLogSampleEvery: 1, RequestLogging: mode != "off", SynchronousRequestLogs: mode == "sync", LogWriter: sink}
	if mode == "sampled" {
		options.RequestLogSampleEvery = 100
	}
	router, err := newLuxoRouterWithOptions(options)
	if err != nil {
		return nil, err
	}
	var server drainingLogServer = &http.Server{Handler: h2c.NewHandler(router, &http2.Server{})}
	if kind == "luxo-h2-prototype" {
		server, err = h2proto.NewServer(router)
		if err != nil {
			_ = router.CloseRequestLogs(context.Background())
			return nil, err
		}
	}
	return &requestLogServer{drainingLogServer: server, router: router, sink: sink, mode: mode, output: output}, nil
}

func (s *requestLogServer) Close() error {
	s.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		shutdown := s.Shutdown(ctx)
		if shutdown != nil {
			shutdown = errors.Join(shutdown, s.drainingLogServer.Close())
		}
		drain := s.router.CloseRequestLogs(ctx)
		dropped, failures := s.router.RequestLogStats()
		r := RequestLogReport{Mode: s.mode, Delivered: s.sink.records.Load(), Bytes: s.sink.bytes.Load(), Dropped: dropped, Failures: failures}
		s.err = errors.Join(shutdown, drain, json.NewEncoder(s.output).Encode(r))
	})
	return s.err
}
