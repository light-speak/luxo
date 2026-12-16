package api

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
	"nhooyr.io/websocket"
)

func openLimitedPeer(t *testing.T, rt *Router) (context.Context, *websocket.Conn) {
	t.Helper()
	srv := httptest.NewServer(rt)
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{
		HTTPHeader: http.Header{"X-Forwarded-For": {"192.0.2.11"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	return ctx, conn
}

func requireQuotaRejection(t *testing.T, ctx context.Context, conn *websocket.Conn, request []byte, frame byte, id byte) {
	t.Helper()
	writeWSFrame(t, ctx, conn, websocket.MessageBinary, request)
	kind, data, err := conn.Read(ctx)
	if err != nil || kind != websocket.MessageBinary || len(data) < 3 || data[0] != frame || data[1] != id {
		t.Fatalf("binary quota reply = %v %v %v", kind, data, err)
	}
	appErr, err := DecodeBinaryError(data[2:], 0)
	if err != nil || appErr.Code != 429 || appErr.Name != "RateLimited" {
		t.Fatalf("expected rate limit, got %+v %v", appErr, err)
	}
}

func TestRateLimitSharedAcrossPublicTransports(t *testing.T) {
	rt := NewRouter()
	rt.Registry.Register("read", 9)
	rt.Handle("read", WithRateLimit(1, time.Hour, func(_ context.Context, r *Request) error {
		r.Buf.AppendString("null")
		return nil
	}))
	for _, address := range []string{"127.0.0.1:1111", "192.0.2.12:2222"} {
		req := httptest.NewRequest(http.MethodPost, "/luvia", strings.NewReader(`{"$api":"read"}`))
		req.RemoteAddr = address
		w := httptest.NewRecorder()
		rt.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("HTTP admission for %s: %d %s", address, w.Code, w.Body.String())
		}
	}
	ctx, peer := openLimitedPeer(t, rt)
	writeWSFrame(t, ctx, peer, websocket.MessageText, []byte(`{"$api":"read","$id":1}`))
	kind, data, err := peer.Read(ctx)
	if err != nil || kind != websocket.MessageText || !bytes.Contains(data, []byte(`"error":"RateLimited"`)) {
		t.Fatalf("WebSocket did not share HTTP quota: %s %v", data, err)
	}
	requireQuotaRejection(t, ctx, peer, []byte{BinaryFrameCallRequest, 2, 9, 0, 0}, BinaryFrameCallError, 2)
}

type testRateLimitBackend func(string, int, time.Duration) (func(context.Context, string) (bool, error), error)

func (backend testRateLimitBackend) Limiter(name string, max int, window time.Duration) (func(context.Context, string) (bool, error), error) {
	return backend(name, max, window)
}

func TestRequireRateLimit(t *testing.T) {
	rt := NewRouter()
	if rt.RequireRateLimit("", 1, time.Hour) == nil || rt.RequireRateLimit("read", 0, time.Hour) == nil || rt.RequireRateLimit("read", 1, 0) == nil {
		t.Fatal("accepted invalid rate limit")
	}
	if err := rt.RequireRateLimit("read", 1, time.Hour); err != nil {
		t.Fatal(err)
	}
	if rt.RequireRateLimit("read", 1, time.Hour) == nil {
		t.Fatal("accepted duplicate rate limit")
	}
	rt.HandleLocal("read", func(context.Context, *Request) error { return nil })
	rt.Handle("late", func(context.Context, *Request) error { return nil })
	if rt.RequireRateLimit("late", 1, time.Hour) == nil {
		t.Fatal("late registration silently ignored")
	}
	h := rt.handlers["read"].call
	for _, req := range []*Request{{Internal: true}, {}, {ClientKey: "client"}, {Internal: true}} {
		if err := h(t.Context(), req); err != nil {
			t.Fatal(err)
		}
	}
	if err := h(t.Context(), &Request{}); err != luxerrors.RateLimited {
		t.Fatalf("empty key: %v", err)
	}
	fail := errors.New("backend failed")
	for _, cause := range []error{nil, fail} {
		backend := testRateLimitBackend(func(string, int, time.Duration) (func(context.Context, string) (bool, error), error) {
			return nil, cause
		})
		router := NewRouterWithOptions(RouterOptions{RateLimitBackend: backend})
		if err := router.RequireRateLimit("read", 1, time.Minute); err == nil || cause != nil && !errors.Is(err, cause) {
			t.Fatalf("invalid backend result: %v", err)
		}
	}
}

func TestRateLimitBackendErrorsStopDispatch(t *testing.T) {
	checks, handlers := 0, 0
	backend := testRateLimitBackend(func(name string, max int, window time.Duration) (func(context.Context, string) (bool, error), error) {
		if name != "read" || max != 1 || window != time.Minute {
			t.Fatal("policy changed at registration")
		}
		return func(ctx context.Context, key string) (bool, error) {
			checks++
			if key != "192.0.2.1" || ctx.Err() != nil {
				t.Fatalf("bad request scope %q %v", key, ctx.Err())
			}
			switch checks {
			case 1:
				return true, nil
			case 2:
				return false, nil
			default:
				return true, errors.New("private diagnostic")
			}
		}, nil
	})
	rt := NewRouterWithOptions(RouterOptions{RateLimitBackend: backend})
	rt.SetDevMode(true)
	if err := rt.RequireRateLimit("read", 1, time.Minute); err != nil {
		t.Fatal(err)
	}
	rt.Handle("read", func(_ context.Context, r *Request) error {
		handlers++
		if r.Buf != nil {
			r.Buf.AppendString("null")
		}
		return nil
	})
	if err := rt.handlers["read"].call(t.Context(), &Request{Internal: true}); err != nil {
		t.Fatal(err)
	}
	for i, code := range []int{200, 429, 503} {
		r := httptest.NewRequest(http.MethodPost, "/luvia", strings.NewReader(`{"$api":"read"}`))
		w := httptest.NewRecorder()
		rt.ServeHTTP(w, r)
		if w.Code != code || checks != i+1 || handlers != 2 || strings.Contains(w.Body.String(), "private") {
			t.Fatalf("admission #%d: %d %s, checks=%d handlers=%d", i, w.Code, w.Body.String(), checks, handlers)
		}
	}
}

func TestRateLimitSubscriptionAtPublicEdge(t *testing.T) {
	var checks, prepares atomic.Int32
	backend := testRateLimitBackend(func(name string, max int, window time.Duration) (func(context.Context, string) (bool, error), error) {
		if name != "watch" {
			t.Fatal(name)
		}
		return func(ctx context.Context, key string) (bool, error) {
			if key != "127.0.0.1" {
				return false, errors.New("wrong address")
			}
			n := checks.Add(1)
			if n > 2 {
				return false, errors.New("offline")
			}
			return n == 1, nil
		}, nil
	})
	rt := NewRouterWithOptions(RouterOptions{RateLimitBackend: backend})
	rt.Registry.Register("watch", 7)
	if err := rt.RequireRateLimit("watch", 1, time.Hour); err != nil {
		t.Fatal(err)
	}
	registerTestStream(rt, "watch")
	rt.HandleStreamPrepared("watch", func(context.Context, *Request, any) (PreparedStreamHandler, error) {
		prepares.Add(1)
		return func(ctx context.Context, _ *Stream) error { <-ctx.Done(); return nil }, nil
	})
	internal, err := rt.PrepareInternalStream(t.Context(), &Request{API: "watch", Internal: true})
	if err != nil {
		t.Fatal(err)
	}
	internal.Close()
	ctx, peer := openLimitedPeer(t, rt)
	writeWSFrame(t, ctx, peer, websocket.MessageText, []byte(`{"$id":1,"$sub":"watch"}`))
	requireWSFrame(t, ctx, peer, websocket.MessageText, []byte(`{"$sub":1,"ok":true}`))
	requireQuotaRejection(t, ctx, peer, []byte{BinaryFrameSubscribe, 2, 7, 0, 0}, BinaryFrameSubscribeError, 2)
	writeWSFrame(t, ctx, peer, websocket.MessageText, []byte(`{"$id":3,"$sub":"watch"}`))
	_, data, err := peer.Read(ctx)
	if err != nil || !bytes.Contains(data, []byte(`"code":503`)) || checks.Load() != 3 || prepares.Load() != 2 {
		t.Fatalf("expected unavailable before starting producer: %s, %v, checks=%d preparations=%d", data, err, checks.Load(), prepares.Load())
	}
}

func TestRateLimitEventStreamWithoutHandler(t *testing.T) {
	rt := NewRouter()
	rt.Registry.Register("feed", 15)
	registerTestStream(rt, "feed")
	if err := rt.RequireRateLimit("feed", 1, time.Hour); err != nil {
		t.Fatal(err)
	}
	ctx, peer := openLimitedPeer(t, rt)
	writeWSFrame(t, ctx, peer, websocket.MessageBinary, []byte{BinaryFrameSubscribe, 1, 15, 0, 0})
	requireWSFrame(t, ctx, peer, websocket.MessageBinary, []byte{BinaryFrameSubscribeSuccess, 1})
	requireQuotaRejection(t, ctx, peer, []byte{BinaryFrameSubscribe, 2, 15, 0, 0}, BinaryFrameSubscribeError, 2)
}

func TestRateLimitRequiresPublicRoute(t *testing.T) {
	for _, internal := range []bool{false, true} {
		rt := NewRouter()
		if err := rt.RequireRateLimit("read", 1, time.Second); err != nil {
			t.Fatal(err)
		}
		if internal {
			rt.HandleInternal("read", func(context.Context, *Request) error { return nil })
		}
		if err := rt.Prepare(); err == nil || !strings.Contains(err.Error(), "read") {
			t.Fatalf("unbound public policy, internal=%t: %v", internal, err)
		}
		if !internal {
			rt.Handle("read", func(context.Context, *Request) error { return nil })
			if err := rt.Prepare(); err != nil {
				t.Fatal(err)
			}
			if err := rt.RequireRateLimit("other", 1, time.Second); err == nil {
				t.Fatal("accepted a new policy after preparation")
			}
		}
	}
}
