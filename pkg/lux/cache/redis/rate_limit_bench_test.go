package redis

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// Isolate policy binding, key construction and driver command overhead from
// the network and Redis itself. Exercise both decisions and the error path.
func BenchmarkRedisRateLimit(b *testing.B) {
	cache := mustRedis(b, "unused:6379")
	b.Cleanup(func() { _ = cache.Close() })
	store := &RateLimitStore{client: cache.client, namespace: "sample"}
	b.Run("register", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if allow, err := store.Limiter("getUser", 100, time.Minute); err != nil || allow == nil {
				b.Fatal(err)
			}
		}
	})
	var reply int64
	var failure error
	store.client.AddHook(commandHook(func(_ context.Context, c redis.Cmder) error {
		c.(*redis.Cmd).SetVal(reply)
		c.SetErr(failure)
		return failure
	}))
	for _, sample := range []struct {
		name  string
		reply int64
		err   error
	}{
		{"allowed", 1, nil}, {"denied", 0, nil}, {"unavailable", 0, errors.New("unavailable")},
	} {
		b.Run(sample.name, func(b *testing.B) {
			reply, failure = sample.reply, sample.err
			allow := mustRateRule(b, store, "getUser", 100, time.Minute)
			ctx := b.Context()
			b.ReportAllocs()
			for b.Loop() {
				ok, err := allow(ctx, "127.0.0.1")
				if ok != (reply == 1) || (err == nil) != (failure == nil) {
					b.Fatal(ok, err)
				}
			}
		})
	}
}

// Opt in with a dedicated Redis endpoint. Only the generated namespace is
// touched. Script preparation and the first write precede timed iterations.
func BenchmarkRedisRateLimitServer(b *testing.B) {
	address := os.Getenv("LUXO_BENCH_REDIS_URL")
	if address == "" {
		b.Skip("set LUXO_BENCH_REDIS_URL to a dedicated Redis instance")
	}
	b.Setenv("REDIS_URL", address)
	b.Setenv("LUXO_RATE_LIMIT_NAMESPACE", rand.Text())
	store := mustRateStore(b)
	for _, sample := range []struct {
		name   string
		max    int
		window time.Duration
		want   bool
	}{
		{"allowed", 1_000_000, time.Second, true},
		{"denied", 1, time.Hour, false},
	} {
		b.Run(sample.name, func(b *testing.B) {
			rule := store.rule(sample.name, sample.max, sample.window)
			const client = "127.0.0.1"
			b.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				if err := store.client.Del(ctx, rule.key(client)).Err(); err != nil {
					b.Error(err)
				}
			})
			ctx := b.Context()
			if ok, err := rule.allow(ctx, client); err != nil || !ok {
				b.Fatal(ok, err)
			}
			b.ReportAllocs()
			for b.Loop() {
				if ok, err := rule.allow(ctx, client); err != nil || ok != sample.want {
					b.Fatal(ok, err)
				}
			}
		})
	}
}
