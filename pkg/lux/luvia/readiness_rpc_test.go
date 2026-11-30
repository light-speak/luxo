package luvia

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/rpc"
	"github.com/light-speak/luxo/pkg/lux/rpc/readiness"
)

func TestGatewayReadinessWithRPCUpstreamRecovery(t *testing.T) {
	primary := listenReadinessRPC(t, "127.0.0.1:0")
	secondary := listenReadinessRPC(t, "127.0.0.1:0")
	secondaryAddress := secondary.Addr().String()
	primaryServer := serveReadinessRPC(t, primary)

	primaryClient := rpc.NewClient(primary.Addr().String())
	secondaryClient := rpc.NewClient(secondaryAddress)
	t.Cleanup(primaryClient.Close)
	t.Cleanup(secondaryClient.Close)

	module := buildTestReadinessMux(t, primaryServer.CheckReady)
	gateway := buildTestReadinessMux(t, readiness.ClientProbe(primaryClient), readiness.ClientProbe(secondaryClient))

	// The second socket accepts TCP connections, but nobody speaks LRPC yet.
	awaitReadinessStatus(t, module, http.StatusOK)
	awaitReadinessStatus(t, gateway, http.StatusServiceUnavailable)

	secondaryServer := serveReadinessRPC(t, secondary)
	awaitReadinessStatus(t, gateway, http.StatusOK)
	secondaryServer.Close()

	// The local module can still be routed, while the gateway observes the
	// partial upstream failure through a fresh handshake.
	awaitReadinessStatus(t, gateway, http.StatusServiceUnavailable)
	awaitReadinessStatus(t, module, http.StatusOK)

	serveReadinessRPC(t, listenReadinessRPC(t, secondaryAddress))
	awaitReadinessStatus(t, gateway, http.StatusOK)
}

func listenReadinessRPC(t *testing.T, address string) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	return listener
}

func serveReadinessRPC(t *testing.T, listener net.Listener) *rpc.Server {
	t.Helper()
	server := rpc.NewServer(api.NewRouter())
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		server.Close()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(3 * time.Second):
			t.Error("RPC listener did not stop")
		}
	})
	return server
}

func awaitReadinessStatus(t *testing.T, handler http.Handler, want int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	poll := time.NewTicker(25 * time.Millisecond)
	defer poll.Stop()
	for {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodGet, "/ready", nil))
		if response.Code == want && ctx.Err() == nil {
			if want == http.StatusServiceUnavailable && response.Body.String() != "{\"status\":\"unavailable\"}" {
				t.Fatalf("readiness exposed a peer error: %q", response.Body.String())
			}
			if response.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("readiness response can be cached by intermediaries")
			}
			break
		}
		select {
		case <-poll.C:
		case <-ctx.Done():
			t.Fatalf("readiness status = %d, want %d: %v", response.Code, want, ctx.Err())
		}
	}
	liveness := httptest.NewRecorder()
	handler.ServeHTTP(liveness, httptest.NewRequest(http.MethodGet, "/health", nil))
	if liveness.Code != http.StatusOK {
		t.Fatalf("liveness status = %d, want 200", liveness.Code)
	}
}
