package api

import (
	"context"
	"testing"
	"time"

	luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
)

// Isolate route dispatch. The Redis adapter measures a live round trip separately.
func BenchmarkRateLimitDispatch(b *testing.B) {
	for _, backend := range []string{"memory", "external"} {
		for _, path := range []string{"allowed", "exhausted", "internal"} {
			b.Run(backend+"/"+path, func(b *testing.B) {
				benchmarkRateLimitDispatch(b, backend == "external", path)
			})
		}
	}
}

func benchmarkRateLimitDispatch(b *testing.B, external bool, path string) {
	var options RouterOptions
	if external {
		options.RateLimitBackend = testRateLimitBackend(func(string, int, time.Duration) (func(context.Context, string) (bool, error), error) {
			return func(context.Context, string) (bool, error) { return path != "exhausted", nil }, nil
		})
	}
	rt := NewRouterWithOptions(options)
	capacity, window := 1_000_000_000, time.Second
	var want error
	if path == "exhausted" {
		capacity, window, want = 1, time.Hour, luxerrors.RateLimited
	}
	if err := rt.RequireRateLimit("read", capacity, window); err != nil {
		b.Fatal(err)
	}
	rt.Handle("read", func(context.Context, *Request) error { return nil })
	fn := rt.handlers["read"].call
	ctx := b.Context()
	req := &Request{API: "read", ClientKey: "127.0.0.1", Internal: path == "internal"}
	if !external {
		if err := fn(ctx, req); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := fn(ctx, req); err != want {
			b.Fatal(err)
		}
	}
}
