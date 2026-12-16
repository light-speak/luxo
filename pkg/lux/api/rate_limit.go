package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
	"github.com/light-speak/luxo/pkg/lux/ratelimit"
)

// RateLimitBackend binds one check per API during startup. The returned
// function must be safe for concurrent use, honor cancellation and distinguish
// exhaustion (false, nil) from unavailability (error). The caller owns the backend.
type RateLimitBackend interface {
	Limiter(apiName string, max int, window time.Duration) (func(context.Context, string) (bool, error), error)
}

type routeLimit struct {
	local  *ratelimit.Limiter
	shared func(context.Context, string) (bool, error)
}

var errRateLimitUnavailable = luxerrors.New("RateLimitUnavailable", http.StatusServiceUnavailable, "rate limit service unavailable")

// RequireRateLimit sets a public policy before unary handler registration
// and router preparation. Internal calls have passed through the public gateway.
func (rt *Router) RequireRateLimit(name string, max int, window time.Duration) error {
	if name == "" || max <= 0 || window <= 0 {
		return fmt.Errorf("api: invalid rate limit for %q", name)
	}
	if _, bound := rt.handlers[name]; bound || rt.prepared {
		return fmt.Errorf("api: register rate limit for %q before the handler and router preparation", name)
	}
	requirements := rt.ensureRequirements()
	if requirements.rules[name] != nil {
		return fmt.Errorf("api: duplicate rate limit for %q", name)
	}
	var rule routeLimit
	if requirements.backend == nil {
		rule.local = ratelimit.New(max, window)
	} else {
		check, err := requirements.backend.Limiter(name, max, window)
		if err != nil {
			return fmt.Errorf("api: register rate limit for %q: %w", name, err)
		}
		if check == nil {
			return fmt.Errorf("api: missing rate limit check for %q", name)
		}
		rule.shared = check
	}
	if requirements.rules == nil {
		requirements.rules = make(map[string]*routeLimit)
	}
	requirements.rules[name] = &rule
	return nil
}

func (rt *Router) rateLimit(name string) *routeLimit {
	if rt.requirements == nil {
		return nil
	}
	return rt.requirements.rules[name]
}

// WithRateLimit wraps a handler with a process-local per-client bucket.
// Use Router.RequireRateLimit to select the router's configured backend.
func WithRateLimit(max int, window time.Duration, handler HandlerFunc) HandlerFunc {
	return wrapLocalLimit(ratelimit.New(max, window), handler)
}

// Bind the backend at startup. In-memory calls need no interface dispatch
// or context-dependent check.
func wrapLocalLimit(local *ratelimit.Limiter, next HandlerFunc) HandlerFunc {
	return func(ctx context.Context, req *Request) error {
		if !req.Internal && !local.Allow(rateLimitKey(req.ClientKey)) {
			return luxerrors.RateLimited
		}
		return next(ctx, req)
	}
}

func (limit *routeLimit) wrap(next HandlerFunc) HandlerFunc {
	if limit.local != nil {
		return wrapLocalLimit(limit.local, next)
	}
	return func(ctx context.Context, req *Request) error {
		if !req.Internal {
			if err := limit.admit(ctx, req.ClientKey); err != nil {
				return err
			}
		}
		return next(ctx, req)
	}
}

func rateLimitKey(key string) string {
	if key == "" {
		return "internal"
	}
	return key
}

func (limit *routeLimit) admit(ctx context.Context, key string) error {
	key = rateLimitKey(key)
	if limit.local != nil {
		if !limit.local.Allow(key) {
			return luxerrors.RateLimited
		}
		return nil
	}
	allowed, err := limit.shared(ctx, key)
	if err != nil {
		return errRateLimitUnavailable
	}
	if !allowed {
		return luxerrors.RateLimited
	}
	return nil
}
