package redis

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// RateLimitStore owns a dedicated Redis pool for shared token buckets.
// Call Close after the last handler using the store has drained.
type RateLimitStore struct {
	client    *redis.Client
	namespace string
	digest    string
}

// A script miss can safely reload the program. Losing the reply after a
// successful debit is ambiguous, so the client must not replay commands.
func rateLimitPool(c *redisConfig) {
	c.options.MaxRetries = -1
	c.options.DialerRetries = 1
}

// OpenRateLimit opens and probes the shared limiter selected at build time.
// The namespace should identify one deployment across services and revisions.
func OpenRateLimit(ctx context.Context) (*RateLimitStore, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	namespace := os.Getenv("LUXO_RATE_LIMIT_NAMESPACE")
	if namespace == "" || strings.TrimSpace(namespace) != namespace {
		return nil, errors.New("rate limit: LUXO_RATE_LIMIT_NAMESPACE must be nonempty without surrounding whitespace")
	}
	backend, err := newRedisFromEnv(rateLimitPool)
	if err != nil {
		return nil, err
	}
	if backend == nil {
		return nil, errors.New("rate limit: Redis requires REDIS_URL")
	}
	// Delimit the namespace from the API name independently of cache prefixes.
	store := &RateLimitStore{client: backend.client, namespace: strconv.Itoa(len(namespace)) + ":" + namespace}
	if err := store.prepare(ctx); err != nil {
		_ = store.Close()
		return nil, err
	}
	return store, nil
}

var errRateLimitUnavailable = errors.New("rate limit: Redis admission unavailable")

// Let Redis compute its script identifier. Computing SHA-1 in the Go
// process would panic in FIPS-only mode, even for unrelated cache users.
func (s *RateLimitStore) prepare(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	digest, err := s.client.ScriptLoad(ctx, rateLimitSource).Result()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err != nil || digest == "" {
		return errRateLimitUnavailable
	}
	s.digest = digest
	return s.CheckReady(ctx)
}

// CheckReady exercises the same script and write permissions as a request.
// The reserved empty API and unique short-lived key cannot consume a real quota.
func (s *RateLimitStore) CheckReady(ctx context.Context) error {
	if s == nil || s.client == nil {
		return errRateLimitUnavailable
	}
	ok, err := s.rule("", 1, time.Nanosecond).allow(ctx, rand.Text())
	if err == nil && !ok {
		return errRateLimitUnavailable
	}
	return err
}

// Close releases the dedicated Redis connection pool.
func (s *RateLimitStore) Close() error {
	if s == nil || s.client == nil {
		return nil
	}
	return s.client.Close()
}

// Limiter binds a policy once, before the route starts serving requests.
// A denied request returns (false, nil); an unavailable decision returns an error.
func (s *RateLimitStore) Limiter(apiName string, max int, window time.Duration) (func(context.Context, string) (bool, error), error) {
	if s == nil || s.client == nil || apiName == "" || max <= 0 || window <= 0 {
		return nil, errors.New("rate limit: invalid Redis token bucket")
	}
	return s.rule(apiName, max, window).allow, nil
}

type rateRule struct {
	store *RateLimitStore
	seed  [sha256.Size]byte
	args  [5]any
}

func (s *RateLimitStore) rule(name string, capacity int, window time.Duration) *rateRule {
	const radix = 1_000_000_000
	interval := max(time.Nanosecond, window/time.Duration(capacity))
	// Round ten windows up to milliseconds without overflowing time.Duration.
	// A sub-nanosecond nominal step takes at least capacity nanoseconds to fill.
	retention := int64((max(window, time.Duration(capacity))-1)/(time.Millisecond/10)) + 1
	return &rateRule{
		store: s,
		seed:  sha256.Sum256([]byte(s.namespace + name)),
		args:  [5]any{capacity / radix, capacity % radix, int64(interval) / radix, int64(interval) % radix, retention},
	}
}

// Cache keys with REDIS_PREFIX always contain a colon. A separate, colon-free
// family survives even a full invalidation of that prefix. Hash client IDs
// rather than storing addresses or unbounded application keys verbatim.
func (r *rateRule) key(client string) string {
	const family = "rl/luxo/v1/"
	h := sha256.New()
	h.Write(r.seed[:])
	h.Write([]byte(client))
	var digest [sha256.Size]byte
	var key [len(family) + (sha256.Size*8+5)/6]byte
	copy(key[:], family)
	base64.RawURLEncoding.Encode(key[len(family):], h.Sum(digest[:0]))
	return string(key[:])
}

//go:embed rate_limit.lua
var rateLimitSource string

// Only NOSCRIPT proves the server did not execute the debit. Reload at
// most once; concurrent loads of the same immutable script are harmless.
func (r *rateRule) evaluate(ctx context.Context, keys []string) (any, error) {
	c := r.store.client
	cmd := c.EvalSha(ctx, r.store.digest, keys, r.args[:]...)
	if errors.Is(cmd.Err(), redis.ErrNoScript) {
		if err := c.ScriptLoad(ctx, rateLimitSource).Err(); err != nil {
			return nil, err
		}
		cmd = c.EvalSha(ctx, r.store.digest, keys, r.args[:]...)
	}
	return cmd.Result()
}

func (r *rateRule) allow(ctx context.Context, client string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	// Bound the entire operation, including pool wait, dial and script miss.
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > time.Second {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Second)
		defer cancel()
	}
	reply, err := r.evaluate(ctx, []string{r.key(client)})
	if err := ctx.Err(); err != nil {
		return false, err
	}
	status, ok := reply.(int64)
	if err != nil || !ok || (status != 0 && status != 1) {
		return false, errRateLimitUnavailable
	}
	return status == 1, nil
}
