package rpc

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/cache"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/rpc/internal/idleprobe"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

type acceptTestListener struct {
	accept func() (net.Conn, error)
	closed chan struct{}
	once   sync.Once
}

func (l *acceptTestListener) Accept() (net.Conn, error) { return l.accept() }
func (l *acceptTestListener) Addr() net.Addr            { return &net.TCPAddr{} }
func (l *acceptTestListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

type temporaryAcceptError struct{ permanent bool }

func TestLRPCReadiness(t *testing.T) {
	server := NewServer(api.NewRouter())
	if err := server.CheckReady(t.Context()); err == nil {
		t.Fatal("unstarted LRPC server reported ready")
	}
	client := NewClient(startTestRPCServer(t, server))
	t.Cleanup(client.Close)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := CheckClientReady(ctx, client, idleprobe.SocketIdle); err != nil {
		t.Fatal(err)
	}
	if err := server.CheckReady(ctx); err != nil {
		t.Fatal(err)
	}
	if open := client.pool.open.Load(); open != 0 {
		t.Fatalf("readiness used the business connection pool: open=%d", open)
	}
	stop, stopCancel := context.WithCancel(t.Context())
	stopCancel()
	if err := CheckClientReady(stop, client, idleprobe.SocketIdle); !errors.Is(err, context.Canceled) {
		t.Fatalf("checked client readiness after cancellation: %v", err)
	}
	if err := server.CheckReady(stop); !errors.Is(err, context.Canceled) {
		t.Fatalf("checked server readiness after cancellation: %v", err)
	}
	server.Close()
	if server.CheckReady(ctx) == nil || CheckClientReady(ctx, client, idleprobe.SocketIdle) == nil {
		t.Fatal("stopped LRPC listener reported ready")
	}
	client.Close()
	if err := CheckClientReady(ctx, client, idleprobe.SocketIdle); !errors.Is(err, errPoolClosed) {
		t.Fatalf("closed client readiness: %v", err)
	}
}

func TestLRPCReadinessRequiresSocketProbe(t *testing.T) {
	client := NewClient("unused")
	t.Cleanup(client.Close)
	if err := CheckClientReady(t.Context(), client, nil); err == nil {
		t.Fatal("readiness accepted a missing idle socket probe")
	}
	if client.pool.open.Load() != 0 {
		t.Fatal("readiness took a connection slot without an idle socket probe")
	}
}

func TestLRPCReadinessClosesHandshakeWhenClientCloses(t *testing.T) {
	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	deadline := time.Now().Add(3 * time.Second)
	if err := listener.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()

	client := NewClient(listener.Addr().String())
	t.Cleanup(client.Close)
	readiness := make(chan error, 1)
	go func() { readiness <- CheckClientReady(ctx, client, idleprobe.SocketIdle) }()

	peer, err := listener.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	if err := peer.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	var preface [12]byte
	if _, err := io.ReadFull(peer, preface[:]); err != nil {
		t.Fatal(err)
	}
	if err := validatePreface(preface); err != nil {
		t.Fatal(err)
	}
	client.Close()
	if _, err := peer.Read(preface[:]); !errors.Is(err, io.EOF) {
		t.Fatalf("closing the client did not release the pending readiness socket: %v", err)
	}
	select {
	case err := <-readiness:
		if !errors.Is(err, errPoolClosed) {
			t.Fatalf("closed client readiness = %v", err)
		}
	case <-ctx.Done():
		t.Fatalf("readiness completed after its deadline: %v", ctx.Err())
	}
	if open := client.pool.open.Load(); open != 0 {
		t.Fatalf("closed readiness left %d reservations", open)
	}
}

func TestLRPCReadinessAtConnectionLimit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		maxOpen int
		idle    bool
	}{
		{"borrowed", 2, false},
		{"full idle", 2, true},
		{"idle with headroom", 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			counted := &rpcResponseListener{Listener: listener}
			addr := startTestRPCListener(t, NewServer(api.NewRouter()), counted)
			options := DefaultPoolOptions()
			options.MaxOpen, options.MaxIdle, options.MaxWaiters = tc.maxOpen, 2, 0
			client, err := NewNamedClientWithOptions("ready", addr, options)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			var held [2]net.Conn
			for i := range held {
				conn, err := client.pool.GetContext(ctx)
				if err != nil {
					t.Fatal(err)
				}
				held[i] = conn
				t.Cleanup(func() { _ = conn.Close() })
			}
			if tc.idle {
				for _, conn := range held {
					client.pool.Put(conn)
				}
			}
			err = CheckClientReady(ctx, client, idleprobe.SocketIdle)
			if !tc.idle {
				if accepted := counted.accepted.Load(); accepted != 2 {
					t.Fatalf("readiness opened an extra connection: accepted=%d, want 2", accepted)
				}
				if !errors.Is(err, ErrPoolExhausted) {
					t.Fatalf("readiness with both connections borrowed = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if accepted, open, idle := counted.accepted.Load(), client.pool.open.Load(), len(client.pool.conns); accepted != 3 || open != 2 || idle != 2 {
				t.Fatalf("readiness should make a fresh handshake and preserve idle capacity: accepted=%d open=%d idle=%d", accepted, open, idle)
			}
			if closed := held[0].(*poolConn).state.Load()&connClosed != 0; closed != (tc.maxOpen == 2) {
				t.Fatalf("closed an idle socket = %t at limit %d", closed, tc.maxOpen)
			}
		})
	}
}

type startupValidationListener struct {
	net.Listener
	accepts int
}

func (l *startupValidationListener) Accept() (net.Conn, error) {
	l.accepts++
	return nil, errors.New("startup validation reached Accept")
}

func TestServerRejectsNilRoutesAndReleasesOwnedListener(t *testing.T) {
	for _, internal := range []bool{false, true} {
		router := api.NewRouter()
		if internal {
			router.HandleInternal("missing", nil)
		} else {
			router.Handle("missing", nil)
		}
		server := NewServer(router)
		t.Cleanup(server.Close)
		if err := server.ListenAndServe("invalid-address"); err == nil || !strings.Contains(err.Error(), `"missing"`) {
			t.Fatalf("missing route not checked before listen: %v", err)
		}
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { listener.Close() })
		owned := &startupValidationListener{Listener: listener}
		if err := server.Serve(owned); err == nil || !strings.Contains(err.Error(), `"missing"`) {
			t.Fatalf("missing route not checked before accept: %v", err)
		}
		if owned.accepts != 0 {
			t.Fatal("invalid route started accepting connections")
		}
		rebound, err := net.Listen("tcp", listener.Addr().String())
		if err != nil {
			t.Fatalf("failed startup retained listener: %v", err)
		}
		rebound.Close()
	}
}

func (temporaryAcceptError) Error() string     { return "temporary accept failure" }
func (e temporaryAcceptError) Temporary() bool { return !e.permanent }

type failedReplyConn struct {
	net.Conn
	writes atomic.Int32
	closes atomic.Int32
}

func (c *failedReplyConn) Write(data []byte) (int, error) {
	if c.writes.Add(1) > 1 {
		return 0, io.ErrClosedPipe
	}
	return c.Conn.Write(data)
}

func (c *failedReplyConn) Close() error {
	c.closes.Add(1)
	return c.Conn.Close()
}

func TestServerClosesConnectionWhenMalformedRequestReplyFails(t *testing.T) {
	socket, peer := net.Pipe()
	defer peer.Close()
	conn := &failedReplyConn{Conn: socket}
	server := NewServer(api.NewRouter())
	defer server.Close()
	if !server.registerConnection(conn) {
		t.Fatal("registration failed")
	}
	done := make(chan struct{})
	go func() { server.handleConn(conn); close(done) }()
	if err := initiateHandshake(t.Context(), peer, time.Second); err != nil {
		t.Fatal(err)
	}
	peer.SetDeadline(time.Now().Add(3 * time.Second))
	if err := WriteFrame(peer, []byte{255}); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.Read(make([]byte, 1)); err != io.EOF {
		t.Fatal("failed reply did not close connection", err)
	}
	<-done
	if conn.closes.Load() != 1 || conn.writes.Load() != 2 || len(server.connections) != 0 {
		t.Fatalf("failed response lifecycle: closes=%d writes=%d registered=%d", conn.closes.Load(), conn.writes.Load(), len(server.connections))
	}
}

func TestServerValidatesRouterBeforeListeningOrAccepting(t *testing.T) {
	router := api.NewRouter()
	router.RequireCache("cached")
	server := NewServer(router)
	defer server.Close()
	if err := server.ListenAndServe("invalid-address"); err == nil || !strings.Contains(err.Error(), "cached") {
		t.Fatalf("listened before validating router: %v", err)
	}
	calls := 0
	listener := &acceptTestListener{closed: make(chan struct{}), accept: func() (net.Conn, error) { calls++; return nil, net.ErrClosed }}
	if err := server.Serve(listener); err == nil || !strings.Contains(err.Error(), "cached") {
		t.Fatalf("accepted before validating router: %v", err)
	}
	if calls != 0 {
		t.Fatal("invalid router accepted connections")
	}
	select {
	case <-listener.closed:
	default:
		t.Fatal("failed startup did not close owned listener")
	}
}

func TestServerRejectsMissingCachePolicyBeforeAccepting(t *testing.T) {
	binding, err := api.NewResponseCache(cache.Nop{}, api.CacheNamespace{Project: "p", Environment: "test", Service: "s", Revision: "r"}, api.ResponseOriginOptions{MaxConcurrent: 16})
	if err != nil {
		t.Fatal(err)
	}
	router := api.NewRouterWithOptions(api.RouterOptions{ResponseCache: binding})
	if err := router.Schema.RegisterAPI(&schema.API{Name: "cached", ID: 1, ReturnType: "Int", CacheDependencies: &schema.CacheDependencies{}}); err != nil {
		t.Fatal(err)
	}
	router.RequireCache("cached")
	router.Handle("cached", func(context.Context, *api.Request) error { t.Fatal("invalid route executed"); return nil })
	server := NewServer(router)
	defer server.Close()
	listener := &acceptTestListener{closed: make(chan struct{}), accept: func() (net.Conn, error) {
		t.Error("missing policy accepted an RPC connection")
		return nil, net.ErrClosed
	}}
	if err := server.Serve(listener); err == nil || !strings.Contains(err.Error(), "explicit policy") {
		t.Fatalf("missing policy did not reject startup: %v", err)
	}
	select {
	case <-listener.closed:
	default:
		t.Fatal("failed startup retained listener")
	}
}

func TestServerPublishesDeclaredCacheRouteBeforeRPC(t *testing.T) {
	for _, declared := range []bool{false, true} {
		backend := cache.NewMemory()
		t.Cleanup(func() { _ = backend.Close() })
		binding, err := api.NewResponseCache(backend, api.CacheNamespace{Project: "p", Environment: "test", Service: "s", Revision: "r"}, api.ResponseOriginOptions{MaxConcurrent: 16})
		if err != nil {
			t.Fatal(err)
		}
		router := api.NewRouterWithOptions(api.RouterOptions{ResponseCache: binding})
		router.Schema.RegisterAPI(&schema.API{Name: "cached", ID: 1, ReturnType: "Int", CacheDependencies: &schema.CacheDependencies{}, CachePolicy: &schema.CachePolicy{Mode: "ttl", TTL: time.Minute, Scope: "private"}})
		router.Registry.RegisterSchemaAPIs(router.Schema)
		if declared {
			router.RequireCache("cached")
		}
		var calls atomic.Int32
		router.Handle("cached", func(ctx context.Context, req *api.Request) error {
			return api.CacheResponsePolicy(ctx, req, "", func() error {
				calls.Add(1)
				req.Buf.B = codec.AppendSvarint(req.Buf.B, 42)
				return nil
			})
		})
		client := NewClient(startTestRPCServer(t, NewServer(router)))
		t.Cleanup(client.Close)
		for range 2 {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			response, err := client.CallWithMaskContext(ctx, "", 1, nil, []byte{0})
			cancel()
			if declared {
				if err != nil || !bytes.Equal(response, codec.AppendSvarint(nil, 42)) {
					t.Fatalf("declared cache RPC: response=%x, err=%v", response, err)
				}
			} else if err == nil {
				t.Fatal("undeclared RPC cache accepted")
			}
		}
		wantCalls := int32(0)
		if declared {
			wantCalls = 1
		}
		if calls.Load() != wantCalls {
			t.Fatalf("declared=%t calls=%d, want %d", declared, calls.Load(), wantCalls)
		}
	}
}

type transientTestListener struct {
	net.Listener
	retried bool
}

func (l *transientTestListener) Accept() (net.Conn, error) {
	if !l.retried {
		l.retried = true
		return nil, temporaryAcceptError{}
	}
	return l.Listener.Accept()
}

func TestServerServeRejectsNilAndClosesUnusedListener(t *testing.T) {
	server := NewServer(api.NewRouter())
	if err := server.Serve(nil); err == nil {
		t.Fatal("nil listener was accepted")
	}
	server.Close()
	listener := &acceptTestListener{closed: make(chan struct{}), accept: func() (net.Conn, error) {
		t.Fatal("closed server must not accept connections")
		return nil, net.ErrClosed
	}}
	if err := server.Serve(listener); err != nil {
		t.Fatal(err)
	}
	select {
	case <-listener.closed:
	default:
		t.Fatal("unused listener was not closed")
	}
}

func TestServerServeReturnsPermanentAcceptError(t *testing.T) {
	for _, want := range []error{errors.New("permanent accept failure"), net.ErrClosed, temporaryAcceptError{permanent: true}} {
		t.Run(want.Error(), func(t *testing.T) {
			calls := 0
			listener := &acceptTestListener{closed: make(chan struct{})}
			listener.accept = func() (net.Conn, error) {
				calls++
				if calls > 1 {
					t.Fatal("permanent accept error was retried")
				}
				return nil, want
			}
			server := NewServer(api.NewRouter())
			defer server.Close()
			if err := server.Serve(listener); !errors.Is(err, want) {
				t.Fatalf("Serve error = %v, want %v", err, want)
			}
			select {
			case <-listener.closed:
			default:
				t.Fatal("failed listener was not closed")
			}
		})
	}
}

func TestServerServeResetsBackoffAfterAcceptedConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		peer, conn := net.Pipe()
		peer.Close()
		defer conn.Close()
		calls, previous := 0, time.Now()
		listener := &acceptTestListener{closed: make(chan struct{})}
		listener.accept = func() (net.Conn, error) {
			calls++
			elapsed := time.Since(previous)
			previous = time.Now()
			switch calls {
			case 1, 3:
				return nil, temporaryAcceptError{}
			case 2, 4:
				if elapsed != 5*time.Millisecond {
					t.Fatalf("retry %d delay = %v, want 5ms", calls, elapsed)
				}
				if calls == 2 {
					return conn, nil
				}
			}
			return nil, net.ErrClosed
		}
		server := NewServer(api.NewRouter())
		defer server.Close()
		if err := server.Serve(listener); !errors.Is(err, net.ErrClosed) {
			t.Fatal(err)
		}
	})
}

func TestServerCapacityCountsPendingHandshakeAndReleasesItsSlot(t *testing.T) {
	server := NewServer(api.NewRouter())
	defer server.Close()
	server.maxConnections = 1
	// A failed handshake must free capacity without ever creating a reader.
	for attempt := range 2 {
		pending, peer := net.Pipe()
		if !server.registerConnection(pending) {
			peer.Close()
			t.Fatalf("registration %d rejected with no active connection", attempt)
		}
		conn, other := net.Pipe()
		rejected := &failedReplyConn{Conn: conn}
		accepted := server.registerConnection(rejected)
		if accepted {
			server.unregisterConnection(rejected)
		}
		other.Close()
		conn.Close()
		peer.Close()
		server.handleConn(pending)
		if accepted || rejected.closes.Load() != 1 || len(server.connections) != 0 {
			t.Fatalf("accepted=%t closes=%d retained=%d", accepted, rejected.closes.Load(), len(server.connections))
		}
	}
}

func TestServerServeClosesLateConnectionDuringShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		peer, conn := net.Pipe()
		defer peer.Close()
		defer conn.Close()
		server := NewServer(api.NewRouter())
		listener := &acceptTestListener{closed: make(chan struct{})}
		calls := 0
		listener.accept = func() (net.Conn, error) {
			calls++
			if calls == 1 {
				server.Close()
				return conn, nil
			}
			return nil, net.ErrClosed
		}
		if err := server.Serve(listener); err != nil {
			t.Fatal(err)
		}
		if len(server.connections) != 0 {
			t.Fatal("late connection was retained")
		}
		if _, err := peer.Read(make([]byte, 1)); err == nil {
			t.Fatal("late connection was not closed")
		}
	})
}

func TestServerServeRetriesWithCappedBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		want := errors.New("stop retries")
		delays := []time.Duration{5, 10, 20, 40, 80, 160, 320, 640, 1000, 1000}
		previous, calls := time.Now(), 0
		listener := &acceptTestListener{closed: make(chan struct{})}
		listener.accept = func() (net.Conn, error) {
			if calls > 0 {
				if elapsed := time.Since(previous); elapsed != delays[calls-1]*time.Millisecond {
					t.Fatalf("retry %d delay = %v", calls, elapsed)
				}
			}
			previous = time.Now()
			calls++
			if calls > len(delays) {
				return nil, want
			}
			return nil, temporaryAcceptError{}
		}
		server := NewServer(api.NewRouter())
		defer server.Close()
		if err := server.Serve(listener); !errors.Is(err, want) {
			t.Fatalf("Serve error = %v", err)
		}
		if calls != len(delays)+1 {
			t.Fatalf("Accept calls = %d", calls)
		}
	})
}

func TestServerCloseInterruptsAcceptBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		server := NewServer(api.NewRouter())
		listener := &acceptTestListener{closed: make(chan struct{}), accept: func() (net.Conn, error) {
			return nil, temporaryAcceptError{}
		}}
		done := make(chan error, 1)
		go func() { done <- server.Serve(listener) }()
		synctest.Wait()
		server.Close()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if time.Since(started) != 0 {
			t.Fatal("Close waited for the retry timer")
		}
	})
}

func TestServerServeRejectsConcurrentListener(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		listener := &acceptTestListener{closed: make(chan struct{})}
		listener.accept = func() (net.Conn, error) {
			<-listener.closed
			return nil, net.ErrClosed
		}
		server := NewServer(api.NewRouter())
		defer server.Close()
		done := make(chan error, 1)
		go func() { done <- server.Serve(listener) }()
		synctest.Wait()
		other := &acceptTestListener{closed: make(chan struct{}), accept: func() (net.Conn, error) {
			t.Fatal("concurrent listener must not accept")
			return nil, net.ErrClosed
		}}
		if err := server.Serve(other); err == nil || !strings.Contains(err.Error(), "already serving") {
			t.Fatalf("concurrent Serve error = %v", err)
		}
		select {
		case <-other.closed:
		default:
			t.Fatal("rejected listener was not closed")
		}
		server.Close()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

// Allocate the listening socket before starting Serve, without a port race or sleep.
func startTestRPCServer(t testing.TB, server *Server) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return startTestRPCListener(t, server, listener)
}

func startTestRPCListener(t testing.TB, server *Server, listener net.Listener) string {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		server.Close()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("RPC Serve did not stop")
		}
	})
	return listener.Addr().String()
}

func dialTestRPCConn(t *testing.T, addr string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return conn
}

func assertRPCConnectionRejected(t *testing.T, addr string) {
	t.Helper()
	conn := dialTestRPCConn(t, addr)
	_, err := conn.Read(make([]byte, 1))
	if err == nil {
		t.Fatal("connection at capacity was not rejected")
	}
	if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		t.Fatal("connection at capacity was left open")
	}
}

func TestServerCloseCancelsRunningUnaryHandler(t *testing.T) {
	router := api.NewRouter()
	if err := router.Registry.Register("wait", 1); err != nil {
		t.Fatal(err)
	}
	started := make(chan context.Context, 1)
	release := make(chan struct{})
	defer close(release)
	router.Handle("wait", func(ctx context.Context, _ *api.Request) error {
		started <- ctx
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
			return context.Canceled
		}
	})
	server := NewServer(router)
	client := NewClient(startTestRPCServer(t, server))
	defer client.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	callDone := make(chan error, 1)
	go func() { _, err := client.CallWithMaskContext(ctx, "", 1, nil, nil); callDone <- err }()
	var business context.Context
	select {
	case business = <-started:
	case <-ctx.Done():
		t.Fatal("handler did not start")
	}
	closeDone := make(chan struct{})
	go func() { server.Close(); close(closeDone) }()
	select {
	case <-closeDone:
	case <-ctx.Done():
		t.Fatal("server close did not cancel running handler")
	}
	if business.Err() != context.Canceled {
		t.Fatal("handler context not canceled", business.Err())
	}
	select {
	case err := <-callDone:
		if err == nil {
			t.Fatal("closed request returned success")
		}
	case <-ctx.Done():
		t.Fatal("client did not finish")
	}
}

func TestLRPCReadinessClosesStaleIdleConnectionsOnPeerFailure(t *testing.T) {
	server := NewServer(api.NewRouter())
	client := NewClient(startTestRPCServer(t, server))
	t.Cleanup(client.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	idle, err := client.pool.GetContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	borrowed, err := client.pool.GetContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { borrowed.Close() })
	client.pool.Put(idle)

	stopped, stop := context.WithCancel(ctx)
	stop()
	if err := CheckClientReady(stopped, client, idleprobe.SocketIdle); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled check: %v", err)
	}
	if len(client.pool.conns) != 1 || client.pool.open.Load() != 2 {
		t.Fatal("a canceled check discarded a healthy connection")
	}
	server.Close()
	if err := CheckClientReady(ctx, client, idleprobe.SocketIdle); err == nil || ctx.Err() != nil {
		t.Fatalf("expected an independent peer failure: %v", err)
	}
	if len(client.pool.conns) != 0 || client.pool.open.Load() != 1 {
		t.Fatalf("failed handshake retained stale idle sockets: %d idle, %d open",
			len(client.pool.conns), client.pool.open.Load())
	}
	if borrowed.(*poolConn).state.Load()&connClosing != 0 {
		t.Fatal("readiness closed a borrowed connection")
	}
}

func TestLRPCReadinessAfterRestartWithoutFailedProbe(t *testing.T) {
	for _, tc := range []struct {
		name    string
		maxOpen int
	}{
		{"spare slot", 3},
		{"full pool", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, addr := startReadinessBusinessServer(t, "127.0.0.1:0")
			opts := DefaultPoolOptions()
			opts.MaxIdle = 2
			opts.MaxOpen = tc.maxOpen
			client, err := NewNamedClientWithOptions("test", addr, opts)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			idle := cacheReadinessTestConnections(t, client, ctx, 2)
			server.Close()

			startReadinessBusinessServer(t, addr)
			if err := CheckClientReady(ctx, client, idleprobe.SocketIdle); err != nil {
				t.Fatalf("restarted peer is not ready: %v", err)
			}
			for _, conn := range idle {
				if conn.state.Load()&connClosed == 0 {
					t.Error("readiness returned a closed peer socket to the idle queue")
				}
			}
			if body, err := client.Call(1, nil); !bytes.Equal(body, []byte{22}) || err != nil {
				t.Fatalf("first business call after successful readiness: %x, %v", body, err)
			}
		})
	}
}

func TestLRPCReadinessKeepsHealthyIdleConnections(t *testing.T) {
	_, addr := startReadinessBusinessServer(t, "127.0.0.1:0")
	client := NewClient(addr)
	t.Cleanup(client.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	idle := cacheReadinessTestConnections(t, client, ctx, 2)
	if err := CheckClientReady(ctx, client, idleprobe.SocketIdle); err != nil {
		t.Fatal(err)
	}
	if len(client.pool.conns) != len(idle) || client.pool.open.Load() != int64(len(idle)) {
		t.Fatalf("healthy probe changed idle/open counts: %d/%d", len(client.pool.conns), client.pool.open.Load())
	}
	for _, conn := range idle {
		if conn.state.Load() != connIdle {
			t.Fatalf("healthy connection left idle state: %d", conn.state.Load())
		}
	}
}

func cacheReadinessTestConnections(t testing.TB, client *Client, ctx context.Context, count int) []*poolConn {
	t.Helper()
	sockets := make([]*poolConn, 0, count)
	for range count {
		conn, err := client.pool.GetContext(ctx)
		if err != nil {
			for _, opened := range sockets {
				opened.Close()
			}
			t.Fatal(err)
		}
		sockets = append(sockets, conn.(*poolConn))
	}
	for _, conn := range sockets {
		client.pool.Put(conn)
	}
	return sockets
}

func TestLRPCReadinessDiscardsIdleAfterHandshakeDeadline(t *testing.T) {
	client, addr := primeReadinessIdleConnection(t)
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	listener, result := holdReadinessHandshake(t, client, addr, ctx)
	deadline, _ := ctx.Deadline()
	if err := <-result; !errors.Is(err, context.DeadlineExceeded) || time.Now().Before(deadline) {
		t.Fatalf("readiness did not wait for its deadline: %v", err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	idle := len(client.pool.conns)
	startReadinessBusinessServer(t, addr)
	if err := CheckClientReady(t.Context(), client, idleprobe.SocketIdle); err != nil {
		t.Fatalf("restarted peer is not ready: %v", err)
	}
	if body, err := client.Call(1, nil); !bytes.Equal(body, []byte{22}) || err != nil {
		t.Fatalf("first business call after successful readiness with %d old idle sockets: %x, %v", idle, body, err)
	}
}

func TestLRPCReadinessCanceledHandshakeKeepsIdleConnections(t *testing.T) {
	client, addr := primeReadinessIdleConnection(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, result := holdReadinessHandshake(t, client, addr, ctx)
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("readiness did not propagate cancellation: %v", err)
	}
	if len(client.pool.conns) != 1 || client.pool.open.Load() != 1 {
		t.Fatalf("canceled readiness changed idle/open: %d/%d", len(client.pool.conns), client.pool.open.Load())
	}
}

func TestLRPCReadinessCancellationAfterHandshakeKeepsIdleConnection(t *testing.T) {
	_, addr := startReadinessBusinessServer(t, "127.0.0.1:0")
	client := NewClient(addr)
	t.Cleanup(client.Close)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	idle := cacheReadinessTestConnections(t, client, ctx, 1)[0]

	// Unregistering the shutdown callback comes after dialReserved accepts the
	// fresh TCP handshake. Cancel there, before readiness checks the idle queue.
	client.pool.lifetime = readinessStopContext{Context: client.pool.lifetime, onStop: cancel}
	err := CheckClientReady(ctx, client, func(uintptr) bool {
		t.Error("canceled readiness inspected an idle connection")
		return true
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("readiness did not propagate cancellation after handshake: %v", err)
	}
	if len(client.pool.conns) != 1 || client.pool.open.Load() != 1 || idle.state.Load() != connIdle {
		t.Fatalf("canceled readiness changed idle/open or retained the fresh socket: %d/%d, idle state %d",
			len(client.pool.conns), client.pool.open.Load(), idle.state.Load())
	}
}

type readinessStopContext struct {
	context.Context
	onStop func()
}

// Route context.AfterFunc registration through this test context.
func (readinessStopContext) Value(any) any { return nil }

func (ctx readinessStopContext) AfterFunc(f func()) func() bool {
	stop := context.AfterFunc(ctx.Context, f)
	return func() bool {
		stopped := stop()
		if stopped {
			ctx.onStop()
		}
		return stopped
	}
}

func primeReadinessIdleConnection(t *testing.T) (*Client, string) {
	t.Helper()
	server, addr := startReadinessBusinessServer(t, "127.0.0.1:0")
	client := NewClient(addr)
	t.Cleanup(client.Close)
	if body, err := client.Call(1, nil); !bytes.Equal(body, []byte{22}) || err != nil {
		t.Fatalf("prime idle connection: %x, %v", body, err)
	}
	if len(client.pool.conns) != 1 {
		t.Fatal("business call did not leave an idle connection")
	}
	server.Close()
	return client, addr
}

func startReadinessBusinessServer(t *testing.T, addr string) (*Server, string) {
	t.Helper()
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	router := api.NewRouter()
	if err := router.Registry.Register("value", 1); err != nil {
		listener.Close()
		t.Fatal(err)
	}
	router.Handle("value", func(_ context.Context, req *api.Request) error {
		req.Buf.B = append(req.Buf.B, 22)
		return nil
	})
	server := NewServer(router)
	return server, startTestRPCListener(t, server, listener)
}

func holdReadinessHandshake(t *testing.T, client *Client, addr string, ctx context.Context) (*net.TCPListener, <-chan error) {
	t.Helper()
	address, err := net.ResolveTCPAddr("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenTCP("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	deadline := time.Now().Add(3 * time.Second)
	if err := listener.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- CheckClientReady(ctx, client, idleprobe.SocketIdle) }()
	socket, err := listener.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { socket.Close() })
	if err := socket.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	var preface [12]byte
	if _, err := io.ReadFull(socket, preface[:]); err != nil {
		t.Fatal(err)
	}
	if err := validatePreface(preface); err != nil {
		t.Fatal(err)
	}
	return listener, result
}
