package main

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/lux/api"
	luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
	"github.com/light-speak/luxo/pkg/lux/rpc"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

func TestStreamTerminationReportedDuringTeardown(t *testing.T) {
	for _, tc := range []struct {
		name     string
		terminal error
	}{
		{"server error", luxerrors.New("BenchmarkWatchFailed", 503, "benchmark stream failed")},
		{"premature completion", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			origin := time.Now()
			client := startTerminalWatch(t, origin, tc.terminal)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			sub, err := client.SubscribeContext(ctx, "", watchID, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer sub.Close()

			var terminal error
			select {
			case terminal = <-sub.Errors():
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if tc.terminal == nil && terminal != nil ||
				tc.terminal != nil && (terminal == nil || terminal.Error() != tc.terminal.Error()) {
				t.Fatalf("fixture terminal result = %v, want %v", terminal, tc.terminal)
			}
			initial := <-sub.Messages()
			if _, err := readFrame(initial, 0, streamPayload); err != nil {
				t.Fatalf("fixture initial frame: %v", err)
			}

			// Start teardown before the collector drains the final timed sample.
			entry := &lease{sub: sub, cancel: cancel, done: make(chan streamSamples, 1)}
			window := new(timingWindow)
			window.start.Store(1)
			window.end.Store(int64(time.Hour))
			group := streamGroup{origin: origin, window: window, leases: []*lease{entry}, expectMessages: true}
			entry.stop()
			entry.done <- group.collect(entry)
			timing, err := group.close()
			if timing.Count != 1 {
				t.Fatalf("timed sample count = %d, want 1", timing.Count)
			}
			if err == nil || !strings.Contains(err.Error(), "stream ended before it was released") {
				t.Fatalf("teardown error = %v, want unexpected termination", err)
			}
			if terminal != nil && !errors.Is(err, terminal) {
				t.Fatalf("teardown lost original result: %v", err)
			}
		})
	}
}

func startTerminalWatch(t *testing.T, origin time.Time, terminal error) *rpc.Client {
	t.Helper()
	const name = "terminalWatch"
	router := api.NewRouter()
	if err := router.Schema.RegisterAPI(&schema.API{ID: watchID, Name: name, ReturnType: "Bytes", Stream: true}); err != nil {
		t.Fatal(err)
	}
	if err := router.Registry.Register(name, watchID); err != nil {
		t.Fatal(err)
	}
	if err := router.Registry.RegisterParams(name, nil); err != nil {
		t.Fatal(err)
	}
	router.HandleStreamNative(name, func(_ context.Context, _ *api.StreamParams, _ any, stream *api.Stream) error {
		for i := range 2 {
			if err := stream.Send(encodeFrame(uint64(i), time.Since(origin), streamPayload)); err != nil {
				return err
			}
		}
		return terminal
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := rpc.NewServer(router)
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		server.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	client := rpc.NewClient(listener.Addr().String())
	t.Cleanup(client.Close)
	return client
}
