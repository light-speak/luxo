package transport

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/lux/api"
	h2proto "github.com/light-speak/luxo/pkg/lux/h2transport"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
)

type stalledRequestLogWriter struct {
	entered, release chan struct{}
	enter, unblock   sync.Once
	written          atomic.Uint64
}

func (w *stalledRequestLogWriter) Write(p []byte) (int, error) {
	w.enter.Do(func() { close(w.entered) })
	<-w.release
	w.written.Add(1)
	return len(p), nil
}

func (w *stalledRequestLogWriter) resume() { w.unblock.Do(func() { close(w.release) }) }

func TestRequestLogsBlockedWriterOverHTTP2(t *testing.T) {
	for _, dedicated := range []bool{false, true} {
		name := "standard"
		if dedicated {
			name = "dedicated"
		}
		t.Run(name, func(t *testing.T) {
			w := &stalledRequestLogWriter{entered: make(chan struct{}), release: make(chan struct{})}
			defer w.resume()
			r, err := newLuxoRouterWithOptions(api.RouterOptions{RequestLogging: true, RequestLogSampleEvery: 1, LogWriter: w})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				w.resume()
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				if err := r.CloseRequestLogs(ctx); err != nil {
					t.Error(err)
				}
			})
			client := requestLogNetworkClient(t, r, dedicated)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			callLoggedEcho(t, ctx, client)
			select {
			case <-w.entered:
			case <-ctx.Done():
				t.Fatal("writer never received the first record")
			}
			for range 300 {
				callLoggedEcho(t, ctx, client)
			}
			checkBlockedLogDrain(t, ctx, r, w)
		})
	}
}

func requestLogNetworkClient(t *testing.T, router *api.Router, dedicated bool) *Client {
	t.Helper()
	var server Server = &http.Server{Handler: h2c.NewHandler(router, &http2.Server{})}
	if dedicated {
		var err error
		server, err = h2proto.NewServer(router)
		if err != nil {
			t.Fatal(err)
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(l) }()
	t.Cleanup(func() { _ = server.Close(); <-done })
	client, err := NewClient("luxo-static-h2single", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

func callLoggedEcho(t *testing.T, ctx context.Context, client *Client) {
	t.Helper()
	want := []byte("request logging must not block the response")
	got, err := client.Call(ctx, want)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("echo while log writer blocked: %v", err)
	}
}

func checkBlockedLogDrain(t *testing.T, ctx context.Context, r *api.Router, w *stalledRequestLogWriter) {
	t.Helper()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		dropped, failures := r.RequestLogStats()
		if dropped == 44 && failures == 0 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("expected 44 rejected records, got %d drops / %d failures", dropped, failures)
		case <-ticker.C:
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := r.CloseRequestLogs(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("blocked drain did not honor cancellation: %v", err)
	}
	w.resume()
	if err := r.CloseRequestLogs(ctx); err != nil {
		t.Fatal(err)
	}
	if got := w.written.Load(); got != 257 {
		t.Fatalf("accepted records not drained exactly once: %d", got)
	}
}

type countingRequestLogWriter struct {
	writes atomic.Uint64
	err    error
}

func (w *countingRequestLogWriter) Write(p []byte) (int, error) {
	w.writes.Add(1)
	if w.err != nil {
		return 0, w.err
	}
	return len(p), nil
}

func TestRequestLogSamplingOverHTTP2(t *testing.T) {
	outputError := errors.New("test log output unavailable")
	for _, dedicated := range []bool{false, true} {
		prefix := "standard/"
		if dedicated {
			prefix = "dedicated/"
		}
		for _, tc := range []struct {
			name    string
			enabled bool
			err     error
			writes  uint64
		}{
			{"disabled", false, nil, 0},
			{"sampled", true, nil, 3},
			{"output-failure", true, outputError, 3},
		} {
			t.Run(prefix+tc.name, func(t *testing.T) {
				w := &countingRequestLogWriter{err: tc.err}
				r, err := newLuxoRouterWithOptions(api.RouterOptions{
					RequestLogging: tc.enabled, RequestLogSampleEvery: 100, LogWriter: w,
				})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = r.CloseRequestLogs(context.Background()) })
				client := requestLogNetworkClient(t, r, dedicated)
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				for range 300 {
					callLoggedEcho(t, ctx, client)
				}
				verifySampledLogOutput(t, ctx, r, w, tc.writes)
			})
		}
	}
}

func verifySampledLogOutput(t *testing.T, ctx context.Context, r *api.Router, w *countingRequestLogWriter, want uint64) {
	t.Helper()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for w.writes.Load() < want {
		select {
		case <-ctx.Done():
			t.Fatal("sampled output was not attempted")
		case <-ticker.C:
		}
	}
	if err := r.CloseRequestLogs(ctx); !errors.Is(err, w.err) {
		t.Fatalf("drain error %v, want %v", err, w.err)
	}
	wantFailures := uint64(0)
	if w.err != nil {
		wantFailures = want
	}
	dropped, failures := r.RequestLogStats()
	if w.writes.Load() != want || dropped != 0 || failures != wantFailures {
		t.Fatalf("writes=%d drops=%d failures=%d, want %d/0/%d", w.writes.Load(), dropped, failures, want, wantFailures)
	}
}
