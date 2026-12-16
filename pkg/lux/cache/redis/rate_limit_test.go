package redis

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func TestOpenRateLimitRequiresWorkingRedisAndNamespace(t *testing.T) {
	t.Setenv("REDIS_PASSWORD", "")
	for _, sample := range []struct{ namespace, addr string }{
		{"", "localhost:1"}, {" ", "localhost:1"}, {" padded", "localhost:1"},
		{"project", ""}, {"project", "redis://user:do-not-log%zz@localhost:1"},
		{"project", "127.0.0.1:1"},
	} {
		t.Setenv("LUXO_RATE_LIMIT_NAMESPACE", sample.namespace)
		t.Setenv("REDIS_URL", sample.addr)
		if store, err := OpenRateLimit(t.Context()); store != nil || err == nil || strings.Contains(err.Error(), "do-not-log") {
			t.Fatalf("bad configuration or unavailable server: store=%v err=%v", store != nil, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if store, err := OpenRateLimit(ctx); store != nil || !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation ignored")
	}
}

func TestRateLimitRuleValidation(t *testing.T) {
	c := mustRedis(t, "unused:6379")
	t.Cleanup(func() { _ = c.Close() })
	s := &RateLimitStore{client: c.client}
	for _, tc := range []struct {
		store  *RateLimitStore
		api    string
		max    int
		window time.Duration
	}{
		{nil, "op", 1, time.Hour}, {&RateLimitStore{}, "op", 1, time.Hour},
		{s, "", 1, time.Hour}, {s, "op", 0, time.Hour}, {s, "op", -1, time.Hour},
		{s, "op", 1, 0}, {s, "op", 1, -1},
	} {
		if f, err := tc.store.Limiter(tc.api, tc.max, tc.window); err == nil || f != nil {
			t.Fatalf("invalid limiter accepted for %q, %d, %s", tc.api, tc.max, tc.window)
		}
	}
	var empty RateLimitStore
	if err := empty.CheckReady(t.Context()); err == nil {
		t.Fatal("empty store reported ready")
	}
	if err := empty.Close(); err != nil {
		t.Fatal(err)
	}
}

func mustRateStore(t testing.TB) *RateLimitStore {
	t.Helper()
	s, err := OpenRateLimit(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func mustRateRule(t testing.TB, s *RateLimitStore, api string, max int, window time.Duration) func(context.Context, string) (bool, error) {
	t.Helper()
	f, err := s.Limiter(api, max, window)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestRedisRateLimit(t *testing.T) {
	addr := redisTestAddress(t)
	t.Setenv("REDIS_URL", "redis://"+addr+"/0?max_retries=7")
	t.Setenv("REDIS_PREFIX", "tenant")
	t.Setenv("REDIS_PASSWORD", "")
	t.Setenv("LUXO_RATE_LIMIT_NAMESPACE", "alpha/prod")
	a, b := mustRateStore(t), mustRateStore(t)
	o := a.client.Options()
	if o.MaxRetries != 0 || o.DialerRetries != 1 || !o.ContextTimeoutEnabled {
		t.Fatal("ambiguous commands must not retry; request deadlines must apply")
	}
	t.Run("replicas", func(t *testing.T) { assertRateLimitReplicas(t, a, b) })
	t.Run("isolation", func(t *testing.T) { assertRateLimitIsolation(t, a, b) })
	t.Run("server-clock", func(t *testing.T) { assertRateLimitClock(t, a) })
	t.Run("retention", func(t *testing.T) { assertRateLimitRetention(t, a) })
	t.Run("changed-window", func(t *testing.T) { assertRateLimitChangedWindow(t, a) })
	t.Run("script-eviction", func(t *testing.T) { assertRateLimitScriptEviction(t, a, b) })
	t.Run("bad-state", func(t *testing.T) { assertRateLimitBadState(t, a) })
}

func assertRateLimitReplicas(t *testing.T, a, b *RateLimitStore) {
	const quota = 17
	rules := []func(context.Context, string) (bool, error){
		mustRateRule(t, a, "operation", quota, time.Hour),
		mustRateRule(t, b, "operation", quota, time.Hour),
	}
	var accepted atomic.Int64
	start := make(chan struct{})
	var workers sync.WaitGroup
	for i := range 128 {
		workers.Go(func() {
			<-start
			ok, err := rules[i%2](t.Context(), "first")
			if err != nil {
				t.Error(err)
				return
			}
			if ok {
				accepted.Add(1)
			}
		})
	}
	close(start)
	workers.Wait()
	if accepted.Load() != quota {
		t.Fatalf("shared admissions=%d, want %d", accepted.Load(), quota)
	}
	if err := b.CheckReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, max := range []int{quota, quota * 2, 1, quota} {
		if ok, err := mustRateRule(t, b, "operation", max, time.Hour)(t.Context(), "first"); ok || err != nil {
			t.Fatalf("configuration change reset bucket at max=%d: %v %v", max, ok, err)
		}
	}
	if ok, err := rules[1](t.Context(), "second"); !ok || err != nil {
		t.Fatal("clients shared a bucket", err)
	}
}

func assertRateLimitIsolation(t *testing.T, a, b *RateLimitStore) {
	ctx := t.Context()
	request := func(s *RateLimitStore, api, key string, want bool) {
		t.Helper()
		if ok, err := mustRateRule(t, s, api, 1, time.Hour)(ctx, key); err != nil || ok != want {
			t.Fatalf("bucket %q: got %t %v, want %t", api, ok, err, want)
		}
	}
	request(a, "get", "a:b", true)
	request(a, "get:a", "b", true)
	cache := mustRedisFromEnv(t)
	t.Cleanup(func() { _ = cache.Close() })
	if err := cache.Set(ctx, "key", []byte("stored"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := cache.Invalidate(ctx, ""); err != nil {
		t.Fatal(err)
	}
	request(b, "get", "a:b", false)
	// The cache prefix may be per process or per module, never per quota.
	t.Setenv("REDIS_PREFIX", "other-module")
	request(mustRateStore(t), "get", "a:b", false)
	t.Setenv("LUXO_RATE_LIMIT_NAMESPACE", "alpha/prodge")
	request(mustRateStore(t), "t", "a:b", true)
	t.Setenv("LUXO_RATE_LIMIT_NAMESPACE", "alpha/prod:get")
	request(mustRateStore(t), "a", "b", true)
	t.Setenv("REDIS_PREFIX", "tenant:alpha/prod")
	t.Setenv("LUXO_RATE_LIMIT_NAMESPACE", "get")
	request(mustRateStore(t), "a", "b", true)
	request(a, "get:a", "b", false)

	t.Setenv("REDIS_PREFIX", "")
	store := mustRateStore(t)
	request(store, "get", "a:b", true)
	unprefixed := mustRedisFromEnv(t)
	t.Cleanup(func() { _ = unprefixed.Close() })
	for _, prefix := range []string{"luxo:response:", "luxo:", "luxo"} {
		if err := unprefixed.Invalidate(ctx, prefix); err != nil {
			t.Fatal(err)
		}
		request(store, "get", "a:b", false)
	}
}

func assertRateLimitBadState(t *testing.T, s *RateLimitStore) {
	ctx := t.Context()
	allow := mustRateRule(t, s, "broken", 1, time.Hour)
	key := s.rule("broken", 1, time.Hour).key("private-client")
	if strings.Contains(key, "private-client") || strings.Contains(key, "alpha/prod") || strings.Contains(key, "broken") {
		t.Fatal("Redis key leaked an input component")
	}
	for _, bad := range []string{"bad-private-value", "0:1:0:1000000000:1", "12345678910111213:1:2:3:1"} {
		if err := s.client.Set(ctx, key, bad, time.Minute).Err(); err != nil {
			t.Fatal(err)
		}
		if ok, err := allow(ctx, "private-client"); ok || err == nil || strings.Contains(err.Error(), bad) {
			t.Fatalf("bad state leaked or accepted: %v %v", ok, err)
		}
		if got, err := s.client.Get(ctx, key).Result(); err != nil || got != bad {
			t.Fatal("bad state overwritten", got, err)
		}
	}
}

func assertRateLimitRetention(t *testing.T, s *RateLimitStore) {
	ctx := t.Context()
	for _, window := range []time.Duration{time.Hour, time.Duration(math.MaxInt64)} {
		rule := s.rule(window.String(), 1, window)
		if ok, err := rule.allow(ctx, "client"); !ok || err != nil {
			t.Fatal(ok, err)
		}
		key := rule.key("client")
		ms, err := s.client.Do(ctx, "PTTL", key).Int64()
		expected := int64((window-1)/(time.Millisecond/10)) + 1
		if err != nil || ms < expected-5000 || ms > expected+1 {
			t.Fatalf("unexpected retention %dms (want ~%dms): %v", ms, expected, err)
		}
	}
	rule := s.rule("ephemeral", 1, time.Nanosecond)
	if ok, err := rule.allow(ctx, "client"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		n, err := s.client.Exists(ctx, rule.key("client")).Result()
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("idle bucket did not expire")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestRateLimitCommandFailures(t *testing.T) {
	for _, tc := range []struct {
		reply   any
		failure error
	}{
		{nil, errors.New("do-not-log")}, {nil, nil}, {int64(-1), nil}, {int64(2), nil},
	} {
		c := mustRedis(t, "unused:6379")
		t.Cleanup(func() { _ = c.Close() })
		s := &RateLimitStore{client: c.client}
		commands := 0
		s.client.AddHook(commandHook(func(ctx context.Context, command redis.Cmder) error {
			if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > time.Second {
				t.Fatal("missing admission deadline")
			}
			commands++
			cmd := command.(*redis.Cmd)
			cmd.SetVal(tc.reply)
			cmd.SetErr(tc.failure)
			return tc.failure
		}))
		allow := mustRateRule(t, s, "op", 1, time.Hour)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if ok, err := allow(ctx, "client"); ok || !errors.Is(err, context.Canceled) || commands != 0 {
			t.Fatal("canceled operation reached Redis")
		}
		if ok, err := allow(t.Context(), "client"); ok || err == nil || strings.Contains(err.Error(), "do-not-log") || commands != 1 {
			t.Fatalf("ambiguous result retried, leaked or accepted: %d %v %v", commands, ok, err)
		}
	}
}

func TestRateLimitCancellationWhileWaiting(t *testing.T) {
	c := mustRedis(t, "unused:6379")
	t.Cleanup(func() { _ = c.Close() })
	s := &RateLimitStore{client: c.client}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	s.client.AddHook(commandHook(func(commandCtx context.Context, cmd redis.Cmder) error {
		got, _ := commandCtx.Deadline()
		want, _ := ctx.Deadline()
		if !got.Equal(want) {
			t.Fatal("lost earlier deadline")
		}
		cancel()
		cmd.(*redis.Cmd).SetVal(int64(1))
		return nil
	}))
	if ok, err := mustRateRule(t, s, "op", 1, time.Hour)(ctx, "client"); ok || !errors.Is(err, context.Canceled) {
		t.Fatal("admitted canceled request", ok, err)
	}
}

// Replace just the server clock in a test-only copy of the real Lua program.
// Future timestamps keep PXAT independent of the test runner's speed.
func assertRateLimitClock(t *testing.T, s *RateLimitStore) {
	source := strings.Replace(rateLimitSource, "redis.call('TIME')", "{ARGV[6], ARGV[7]}", 1)
	if source == rateLimitSource {
		t.Fatal("test clock was not installed")
	}
	script := redis.NewScriptServerSHA(source)
	start := time.Unix(time.Now().Add(time.Hour).Unix(), 999999000)
	const day = time.Hour * 24
	type check struct {
		delta time.Duration
		allow bool
	}
	tests := []struct {
		name   string
		max    int
		window time.Duration
		checks []check
	}{
		{"whole-ticks", 2, time.Second, []check{
			{0, true}, {0, true}, {0, false}, {499999 * time.Microsecond, false}, {500 * time.Millisecond, true},
			{850 * time.Millisecond, false}, {time.Second, true}, {time.Second, false},
			{4100 * time.Millisecond, true}, {4100 * time.Millisecond, true}, {4100 * time.Millisecond, false},
			{4499999 * time.Microsecond, false}, {4500 * time.Millisecond, true},
		}},
		{"clock-rewind", 1, time.Second, []check{
			{0, true}, {-2 * time.Second, false}, {-time.Second, false}, {0, false}, {time.Second, true},
		}},
		{"fractional-step", 3, time.Millisecond, []check{
			{0, true}, {0, true}, {0, true}, {333 * time.Microsecond, false}, {334 * time.Microsecond, true},
			{666 * time.Microsecond, false}, {667 * time.Microsecond, true}, {time.Millisecond, true},
		}},
		{"one-nanosecond-step", 2, time.Nanosecond, []check{
			{0, true}, {0, true}, {0, false}, {time.Microsecond, true}, {time.Microsecond, true}, {time.Microsecond, false},
		}},
		{"long-window", 2, 300 * day, []check{
			{0, true}, {0, true}, {150*day - time.Microsecond, false}, {150 * day, true},
			{150 * day, false}, {299 * day, false}, {300 * day, true}, {300 * day, false},
		}},
		{"long-elapsed", 2, 2*day + 2*time.Microsecond, []check{
			{0, true}, {0, true}, {110 * day, true}, {110 * day, true}, {110*day + 109*time.Microsecond, false},
			{110*day + 110*time.Microsecond, true}, {110*day + 110*time.Microsecond, false},
		}},
		{"extremes", math.MaxInt, time.Nanosecond, []check{
			{0, true}, {0, true}, {110 * day, true}, {110 * day, true},
		}},
	}
	for _, tc := range tests {
		r := s.rule(tc.name, tc.max, tc.window)
		key := r.key("client")
		for i, step := range tc.checks {
			now := start.Add(step.delta)
			args := append(r.args[:], now.Unix(), now.Nanosecond()/1000)
			result, err := script.Run(t.Context(), s.client, []string{key}, args...).Int64()
			if err != nil || result < 0 || result > 1 || (result == 1) != step.allow {
				t.Fatalf("%s[%d] at +%s: %d %v, want allow=%v", tc.name, i, step.delta, result, err, step.allow)
			}
		}
	}
	assertRateLimitWideIntegers(t, s, script, start)
}

// A large count can lose precision for years without changing the first
// boolean decision. Compare the stored balance and tick to integer Go math.
func assertRateLimitWideIntegers(t *testing.T, s *RateLimitStore, script *redis.Script, start time.Time) {
	const maxDuration = time.Duration(math.MaxInt64)
	for _, sample := range []struct {
		capacity        int
		window, elapsed time.Duration
	}{
		{math.MaxInt, maxDuration, maxDuration.Truncate(time.Microsecond)},
		{1_000_000_001, 2_345_678_912_345_678_910, 1_234_567_890_987_654_000},
		{500_000_007, maxDuration, 8_999_999_999_999_000},
		{500_000_007, maxDuration, 9_000_000_000_000_000},
	} {
		r := s.rule("wide", sample.capacity, sample.window)
		key := r.key("client")
		empty := fmt.Sprintf("0:0:%d:%d:%d", start.Unix(), start.Nanosecond(), start.Add(time.Hour).UnixMilli())
		if err := s.client.Set(t.Context(), key, empty, time.Hour).Err(); err != nil {
			t.Fatal(err)
		}
		now := start.Add(sample.elapsed)
		args := append(r.args[:], now.Unix(), now.Nanosecond()/1000)
		if ok, err := script.Run(t.Context(), s.client, []string{key}, args...).Int64(); err != nil || ok != 1 {
			t.Fatal(ok, err)
		}
		step := sample.window / time.Duration(sample.capacity)
		balance := min(int64(sample.capacity), int64(sample.elapsed/step)) - 1
		fill := start.Add(sample.elapsed - sample.elapsed%step)
		want := fmt.Sprintf("%d:%d:%d:%d:", balance/1_000_000_000, balance%1_000_000_000, fill.Unix(), fill.Nanosecond())
		if got, err := s.client.Get(t.Context(), key).Result(); err != nil || !strings.HasPrefix(got, want) {
			t.Fatalf("elapsed=%s in %s ticks: got %q %v want %q", sample.elapsed, step, got, err, want)
		}
	}
}

// A TCP peer consumes the entire command, then either drops the reply or
// stalls. Neither case is evidence that the debit did not happen.
func TestRateLimitMissingReply(t *testing.T) {
	for _, sample := range []struct {
		name  string
		stall bool
	}{{"lost", false}, {"stalled", true}} {
		t.Run(sample.name, func(t *testing.T) {
			var attempts atomic.Int32
			addr := redisCommandPeer(t, "evalsha", func(stop <-chan struct{}) {
				attempts.Add(1)
				if sample.stall {
					<-stop
				}
			})
			t.Setenv("REDIS_URL", "redis://"+addr+"/?read_timeout=20s&max_retries=4")
			t.Setenv("REDIS_PASSWORD", "")
			t.Setenv("LUXO_RATE_LIMIT_NAMESPACE", "test")
			ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
			defer cancel()
			start := time.Now()
			store, err := OpenRateLimit(ctx)
			if err == nil || store != nil || attempts.Load() != 1 || time.Since(start) > 2*time.Second {
				t.Fatalf("ambiguous readiness debit: attempts=%d store=%v err=%v elapsed=%s", attempts.Load(), store != nil, err, time.Since(start))
			}
		})
	}
}

func TestRateLimitReadinessRequiresSuccessfulDebit(t *testing.T) {
	cache := mustRedis(t, "unused:6379")
	t.Cleanup(func() { _ = cache.Close() })
	store := &RateLimitStore{client: cache.client}
	store.client.AddHook(commandHook(func(_ context.Context, c redis.Cmder) error {
		c.(*redis.Cmd).SetVal(int64(0))
		return nil
	}))
	if err := store.CheckReady(t.Context()); err == nil {
		t.Fatal("unexpected rejection on a fresh probe key reported ready")
	}
}

func assertRateLimitChangedWindow(t *testing.T, s *RateLimitStore) {
	ctx := t.Context()
	short, long := s.rule("changing", 1, time.Second), s.rule("changing", 1, time.Hour)
	if ok, err := short.allow(ctx, "peer"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := long.allow(ctx, "peer"); ok || err != nil {
		t.Fatal("policy change admitted a request", ok, err)
	}
	if ttl, err := s.client.PTTL(ctx, long.key("peer")).Result(); err != nil || ttl < 9*time.Hour {
		t.Fatalf("longer window inherited the old short expiry: %s %v", ttl, err)
	}
}

func assertRateLimitScriptEviction(t *testing.T, a, b *RateLimitStore) {
	ctx := t.Context()
	if ok, err := mustRateRule(t, a, "eviction", 1, time.Hour)(ctx, "peer"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	// This Redis container belongs exclusively to TestRedisRateLimit. The
	// driver's script cache must recover without resetting the stored quota.
	if err := a.client.ScriptFlush(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	if ok, err := mustRateRule(t, b, "eviction", 1, time.Hour)(ctx, "peer"); ok || err != nil {
		t.Fatal("script eviction changed result", ok, err)
	}
	if err := a.client.ScriptFlush(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	if err := a.CheckReady(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestRateLimitReloadFailsClosed(t *testing.T) {
	for _, lostReload := range []bool{false, true} {
		cache := mustRedis(t, "unused:6379")
		t.Cleanup(func() { _ = cache.Close() })
		store := &RateLimitStore{client: cache.client}
		var commands []string
		store.client.AddHook(commandHook(func(_ context.Context, c redis.Cmder) error {
			commands = append(commands, c.Name())
			if len(commands) == 1 {
				c.SetErr(redis.ErrNoScript)
				return redis.ErrNoScript
			}
			if c.Name() == "script" && !lostReload {
				c.(*redis.StringCmd).SetVal(strings.Repeat("a", 40))
				return nil
			}
			err := errors.New("do-not-log")
			c.SetErr(err)
			return err
		}))
		want := "evalsha script evalsha"
		if lostReload {
			want = "evalsha script"
		}
		if err := store.CheckReady(t.Context()); err == nil || strings.Contains(err.Error(), "do-not-log") || strings.Join(commands, " ") != want {
			t.Fatalf("script cache recovery failure: commands=%v err=%v", commands, err)
		}
	}
}

func TestRateLimitCanceledDuringLoad(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	addr := redisCommandPeer(t, "script", func(_ <-chan struct{}) { cancel() })
	t.Setenv("REDIS_PASSWORD", "")
	t.Setenv("REDIS_URL", addr)
	t.Setenv("LUXO_RATE_LIMIT_NAMESPACE", "test")
	if store, err := OpenRateLimit(ctx); store != nil || !errors.Is(err, context.Canceled) {
		t.Fatal("canceled preparation", store != nil, err)
	}
}
