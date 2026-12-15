package luvia

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/rpc"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"nhooyr.io/websocket"
)

func TestShutdownJoinsTransportsUnderOneDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gw, serveErr, release, response := blockedRequestGateway(t)
		quit := make(chan os.Signal, 1)
		first := errors.New("first transport")
		second := errors.New("second transport")
		start := time.Now()
		entered := make(chan context.Context, 2)
		for _, failure := range []error{first, second} {
			gw.RegisterShutdown(func(ctx context.Context) error {
				entered <- ctx
				<-ctx.Done()
				return errors.Join(failure, ctx.Err())
			})
		}
		done := make(chan error, 1)
		go func() { done <- gw.waitForShutdown(quit, serveErr, 7*time.Second, nil) }()
		quit <- syscall.SIGTERM
		synctest.Wait()
		if len(entered) != 2 {
			t.Fatal("shutdown did not begin in parallel")
		}
		for range 2 {
			if deadline, ok := (<-entered).Deadline(); !ok || deadline.Sub(start) != 7*time.Second {
				t.Fatalf("shutdown deadline = %v", deadline)
			}
		}
		release()
		if err := <-response; err != nil {
			t.Fatal(err)
		}
		assertShutdownPending(t, done)
		err := <-done
		if !errors.Is(err, first) || !errors.Is(err, second) || !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 7*time.Second {
			t.Fatalf("shutdown returned %v after %v", err, time.Since(start))
		}
	})
}

func TestShutdownOnListenerFailure(t *testing.T) {
	gw := New()
	gw.server = &http.Server{}
	called := false
	gw.RegisterShutdown(nil)
	gw.RegisterShutdown(func(context.Context) error { called = true; return nil })
	ready := testReadinessHandler(t)
	listenerFailure := errors.New("listener failed")
	serveErr := make(chan error, 1)
	serveErr <- listenerFailure
	if err := gw.waitForShutdown(nil, serveErr, time.Second, ready); !errors.Is(err, listenerFailure) || !called {
		t.Fatalf("listener failure = %v, drained = %v", err, called)
	}
	requireReadinessHTTP(t, beginReadinessHTTP(t.Context(), ready), http.StatusServiceUnavailable)
}

// Two independent module listeners share a single client WebSocket. A module
// restart terminates its stream only. Restarting Luvia closes the entire peer.
func TestRollingRestartKeepsUnrelatedForwardedStreams(t *testing.T) {
	for _, kind := range []websocket.MessageType{websocket.MessageText, websocket.MessageBinary} {
		t.Run(kind.String(), func(t *testing.T) { testRollingRestart(t, kind) })
	}
}

func testRollingRestart(t *testing.T, kind websocket.MessageType) {
	t.Helper()
	t.Setenv("APP_ENV", "development")
	t.Setenv("LUXO_API_TRANSPORT", "both")
	t.Setenv("CORS_ORIGIN", "*")
	t.Setenv("JWT_SECRET", "")
	gateway := New()
	retiring, _ := forwardRestartTestModule(t, gateway, "first", 1)
	_, other := forwardRestartTestModule(t, gateway, "second", 2)
	if err := gateway.Router.Registry.RegisterSchemaAPIs(gateway.Router.Schema); err != nil {
		t.Fatal(err)
	}
	mux, _, err := gateway.buildMux("restart", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := gateway.Router.Prepare(); err != nil {
		t.Fatal(err)
	}
	server, serveErr, err := startGatewayServer("127.0.0.1:0", mux, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	gateway.server = server
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws://"+server.Addr+"/luvia", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	openRestartTestStream(t, ctx, conn, kind, "first", 1)
	openRestartTestStream(t, ctx, conn, kind, "second", 2)
	if err := retiring.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	requireRestartedStream(t, ctx, conn, kind)
	other.Streams.DispatchEncoded("second", []byte{84}, nil)
	want := []byte{api.BinaryFrameStream, 2, 84}
	if kind == websocket.MessageText {
		want = []byte(`{"$stream":2,"data":42}`)
	}
	if _, frame, err := conn.Read(ctx); err != nil || !bytes.Equal(frame, want) {
		t.Fatalf("unrelated stream = %q, %v", frame, err)
	}
	signalRestartTestGateway(t, ctx, gateway, conn, serveErr)
}

func forwardRestartTestModule(t *testing.T, gw *Gateway, name string, id int) (*rpc.Server, *api.Router) {
	t.Helper()
	service := api.NewRouter()
	for _, rt := range []*api.Router{service, gw.Router} {
		if err := rt.Schema.RegisterAPI(&schema.API{ID: id, Name: name, Stream: true, ReturnType: "Int"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := service.Registry.RegisterSchemaAPIs(service.Schema); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := rpc.NewServer(service)
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	client := rpc.NewClient(listener.Addr().String())
	t.Cleanup(func() {
		client.Close()
		server.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	gw.Router.HandleRPCStreamForwarded(name, func(ctx context.Context, req *api.Request, _ any) (api.PreparedRPCStreamSource, error) {
		remote, source, err := client.SubscribeForwardedStream(ctx, BearerToken(ctx), id, req.FieldMask, req.BinaryParams())
		if err != nil {
			return api.PreparedRPCStreamSource{}, err
		}
		source.Run = func(ctx context.Context, stream *api.Stream) error {
			return relayExpiryStream(ctx, stream, remote.Messages(), remote.Errors())
		}
		return source, nil
	})
	return server, service
}

func openRestartTestStream(t *testing.T, ctx context.Context, conn *websocket.Conn, kind websocket.MessageType, name string, id byte) {
	t.Helper()
	frame := []byte{api.BinaryFrameSubscribe, id, id, 0, 0}
	ack := []byte{api.BinaryFrameSubscribeSuccess, id}
	if kind == websocket.MessageText {
		frame = fmt.Appendf(nil, `{"$id":%d,"$sub":%q}`, id, name)
		ack = fmt.Appendf(nil, `{"$sub":%d,"ok":true}`, id)
	}
	if err := conn.Write(ctx, kind, frame); err != nil {
		t.Fatal(err)
	}
	if _, result, err := conn.Read(ctx); err != nil || !bytes.Equal(result, ack) {
		t.Fatalf("subscribe %s = %q, %v", name, result, err)
	}
}

func requireRestartedStream(t *testing.T, ctx context.Context, conn *websocket.Conn, kind websocket.MessageType) {
	t.Helper()
	mode, frame, err := conn.Read(ctx)
	if err != nil || mode != kind {
		t.Fatalf("missing stream terminal: %v", err)
	}
	if kind == websocket.MessageBinary {
		if !bytes.HasPrefix(frame, []byte{api.BinaryFrameStreamError, 1}) {
			t.Fatalf("stream terminal frame = %x", frame)
		}
		result, err := api.DecodeBinaryError(frame[2:], 0)
		if err != nil || result.Code != 503 || result.Name != "ServiceRestart" {
			t.Fatalf("binary stream terminal = %v, %v", result, err)
		}
		return
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(frame, &result); err != nil || string(result["$end"]) != "1" || string(result["code"]) != "503" || string(result["error"]) != "\"ServiceRestart\"" {
		t.Fatalf("JSON stream terminal = %s, %v", frame, err)
	}
}

func signalRestartTestGateway(t *testing.T, ctx context.Context, gw *Gateway, conn *websocket.Conn, serveErr <-chan error) {
	t.Helper()
	quit := make(chan os.Signal, 1)
	quit <- syscall.SIGTERM
	done := make(chan error, 1)
	go func() { done <- gw.waitForShutdown(quit, serveErr, 3*time.Second, nil) }()
	if _, _, err := conn.Read(ctx); websocket.CloseStatus(err) != websocket.StatusServiceRestart {
		t.Fatal("gateway restart:", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if gw.Router.Streams.SubCount("first") != 0 || gw.Router.Streams.SubCount("second") != 0 {
		t.Fatal("retained gateway subscriptions")
	}
}

func TestStartupFailureStopsRegisteredTransport(t *testing.T) {
	t.Setenv("GRACEFUL_TIMEOUT", "invalid")
	gw := New()
	other := errors.New("backend shutdown")
	var stopped bool
	gw.RegisterShutdown(func(ctx context.Context) error {
		stopped = ctx.Err() == context.Canceled
		return other
	})
	err := gw.serve("test", nil, nil)
	if !stopped || !errors.Is(err, other) || !strings.Contains(err.Error(), "GRACEFUL_TIMEOUT") {
		t.Fatalf("startup error = %v, transport stopped = %v", err, stopped)
	}
}

func TestHTTPShutdownForcesCloseAfterBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gw, _, release, response := blockedRequestGateway(t)
		var ingress gatewayIngress
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := ingress.shutdown(ctx, gw.server.(*http.Server)); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		synctest.Wait()
		select {
		case err := <-response:
			if err == nil {
				t.Fatal("client completed an unfinished request")
			}
		default:
			release()
			t.Fatal("active HTTP connection still open after the deadline")
		}
		release()
	})
}

func TestShutdownAcceptsCrossingKeepAlivePostOnce(t *testing.T) {
	for _, mode := range []string{"standard", "luxo"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("APP_HTTP_TRANSPORT", mode)
			var writes atomic.Int64
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				if r.Method == http.MethodPost {
					writes.Add(1)
				}
				_, _ = w.Write(body)
			})
			server, served, err := startGatewayServer("127.0.0.1:0", handler, "", "")
			if err != nil {
				t.Fatal(err)
			}
			defer server.Close()
			checkCrossingKeepAlivePost(t, server, served)
			if writes.Load() != 1 {
				t.Fatalf("saw %d writes", writes.Load())
			}
		})
	}
}

func checkCrossingKeepAlivePost(t *testing.T, server *gatewayHTTPServer, served <-chan error) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", server.Addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	readKeepAliveReply(t, reader, false, "")
	// Split a POST across the shutdown boundary on the established connection.
	if _, err := io.WriteString(conn, "POST / HTTP/1.1\r\nHost: localhost\r\nContent-Length: 4\r\n"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- server.Shutdown(ctx) }()
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("listener: %v", err)
	}
	if _, err := io.WriteString(conn, "\r\nbody"); err != nil {
		t.Fatal(err)
	}
	readKeepAliveReply(t, reader, true, "body")
	if _, err := reader.ReadByte(); !errors.Is(err, io.EOF) {
		t.Fatalf("retired connection: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func readKeepAliveReply(t *testing.T, reader *bufio.Reader, closing bool, want string) {
	t.Helper()
	res, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || res.Close != closing || string(body) != want || res.StatusCode != http.StatusOK {
		t.Fatalf("close=%t body=%q status=%d error=%v", res.Close, body, res.StatusCode, err)
	}
}

func TestGatewayIngressPreservesConnectionHook(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var opened atomic.Int64
	original := &gatewayHTTPServer{Server: http.Server{
		ConnState: func(_ net.Conn, state http.ConnState) {
			if state == http.StateNew {
				opened.Add(1)
			}
		},
	}}
	server, done, err := startConfiguredGatewayServer(listener, original, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close(); <-done }()
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	res, err := client.Get("http://" + listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if opened.Load() != 1 {
		t.Fatal("lost configured connection hook")
	}
}

type shutdownListenerError struct {
	net.Listener
	err error
}

func (l shutdownListenerError) Close() error { return l.err }

func TestGatewayIngressRetirementLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		failure := errors.New("close failed")
		l := &gatewayIngress{Listener: shutdownListenerError{err: failure}}
		if err := l.retire(t.Context()); !errors.Is(err, failure) {
			t.Fatalf("close error lost: %v", err)
		}
		l.observe(nil, http.StateNew)
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		defer cancel()
		if err := l.retire(ctx); err != nil || time.Since(start) != 5*time.Millisecond {
			t.Fatalf("short budget: %v after %v", err, time.Since(start))
		}
		cancel()
		if err := l.retire(ctx); err != nil || time.Since(start) != 5*time.Millisecond {
			t.Fatalf("canceled budget: %v after %v", err, time.Since(start))
		}
		if err := l.retire(t.Context()); err != nil || time.Since(start) != 255*time.Millisecond {
			t.Fatalf("unbounded context: %v after %v", err, time.Since(start))
		}
		l.observe(nil, http.StateHijacked)
		if err := l.retire(t.Context()); err != nil || time.Since(start) != 255*time.Millisecond {
			t.Fatalf("waited for hijacked connection: %v after %v", err, time.Since(start))
		}
	})
}
