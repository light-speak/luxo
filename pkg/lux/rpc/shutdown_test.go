package rpc

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/light-speak/luxo/pkg/lux/api"
	luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

func newDrainTestServer(t *testing.T, handler api.HandlerFunc) *Server {
	t.Helper()
	router := api.NewRouter()
	if err := router.Registry.Register("record", 1); err != nil {
		t.Fatal(err)
	}
	router.Handle("record", handler)
	server := NewServer(router)
	t.Cleanup(server.Close)
	return server
}

func drainTestPeer(t *testing.T, server *Server, handshake bool) net.Conn {
	t.Helper()
	serverConn, peer := net.Pipe()
	if !server.registerConnection(serverConn) {
		t.Fatal("failed to register connection")
	}
	go server.handleConn(serverConn)
	t.Cleanup(func() { _ = peer.Close() })
	if handshake {
		if err := initiateHandshake(t.Context(), peer, time.Second); err != nil {
			t.Fatal(err)
		}
	}
	return peer
}

func TestShutdownDrainsAdmittedFrames(t *testing.T) {
	for index, name := range []string{"in-flight", "in-flight-and-queued"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { checkAdmittedFrames(t, index+1) })
		})
	}
}

func checkAdmittedFrames(t *testing.T, admitted int) {
	t.Helper()
	var count atomic.Int32
	resume := make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	server := newDrainTestServer(t, func(ctx context.Context, req *api.Request) error {
		n := count.Add(1)
		select {
		case <-resume:
			req.Buf.B = append(req.Buf.B, byte(n))
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	halfOpen := drainTestPeer(t, server, false)
	idle := drainTestPeer(t, server, true)
	active := drainTestPeer(t, server, true)
	payload := encodeRequestEnvelope(requestKindCall, "", encodeCallRequest(1, nil, nil))
	for range admitted {
		if err := WriteFrame(active, payload); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
	}
	stopped := beginConcurrentShutdown(t, server, &count, halfOpen, idle)
	// The other worker can finish reading after shutdown. It must neither
	// dispatch this frame nor cancel an earlier response.
	if err := WriteFrame(active, payload); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
	release()
	assertDrainedResponses(t, active, admitted, stopped)
	if count.Load() != int32(admitted) || len(server.connections) != 0 || server.ctx.Err() == nil {
		t.Fatal("late dispatch or retained connection")
	}
	if err := server.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func beginConcurrentShutdown(t *testing.T, server *Server, count *atomic.Int32, idle ...net.Conn) <-chan error {
	t.Helper()
	stopped := make(chan error, 2)
	for range 2 {
		go func() { stopped <- server.Shutdown(t.Context()) }()
	}
	synctest.Wait()
	select {
	case err := <-stopped:
		t.Fatalf("finished while handler was active: %v", err)
	default:
	}
	if count.Load() != 1 || server.ctx.Err() != nil {
		t.Fatal("in-flight handler interrupted")
	}
	for _, peer := range idle {
		if _, err := ReadFrame(peer, nil); !errors.Is(err, io.EOF) {
			t.Fatalf("idle peer: %v", err)
		}
	}
	return stopped
}

func assertDrainedResponses(t *testing.T, active net.Conn, admitted int, stopped <-chan error) {
	t.Helper()
	for i := range admitted {
		frame, err := ReadFrame(active, nil)
		if err != nil || !bytes.Equal(frame, []byte{statusOK, byte(i + 1)}) {
			t.Fatalf("response %d: %x %v", i, frame, err)
		}
	}
	if _, err := ReadFrame(active, nil); !errors.Is(err, io.EOF) {
		t.Fatalf("retired peer: %v", err)
	}
	for range 2 {
		if err := <-stopped; err != nil {
			t.Fatal(err)
		}
	}
}

func TestShutdownDeadlineForcesConnectionClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		canceled := make(chan struct{})
		server := newDrainTestServer(t, func(ctx context.Context, _ *api.Request) error {
			<-ctx.Done()
			close(canceled)
			<-release
			return ctx.Err()
		})
		peer := drainTestPeer(t, server, true)
		if err := WriteFrame(peer, encodeRequestEnvelope(requestKindCall, "", encodeCallRequest(1, nil, nil))); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		start := time.Now()
		if err := server.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != time.Second {
			t.Fatalf("shutdown %v after %v", err, time.Since(start))
		}
		<-canceled
		if _, err := ReadFrame(peer, nil); !errors.Is(err, io.EOF) {
			t.Fatalf("timed out connection: %v", err)
		}
	})
}

func TestShutdownStopsAcceptAndTerminatesStream(t *testing.T) {
	router := api.NewRouter()
	if err := router.Schema.RegisterAPI(&schema.API{ID: 1, Name: "watch", Stream: true, ReturnType: "Int"}); err != nil {
		t.Fatal(err)
	}
	if err := router.Registry.RegisterSchemaAPIs(router.Schema); err != nil {
		t.Fatal(err)
	}
	server := NewServer(router)
	addr := startTestRPCServer(t, server)
	client := NewClient(addr)
	defer client.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	sub, err := client.SubscribeContext(ctx, "", 1, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	if err := server.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if server.CheckReady(ctx) == nil {
		t.Fatal("draining listener still ready")
	}
	if conn, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		conn.Close()
		t.Fatal("accepted connection after shutdown")
	}
	select {
	case err := <-sub.Errors():
		app, ok := errors.AsType[*luxerrors.AppError](err)
		if !ok || app.Name != "ServiceRestart" || app.Code != 503 {
			t.Fatalf("stream termination: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if n := router.Streams.SubCount("watch"); n != 0 {
		t.Fatalf("%d subscriptions left", n)
	}
}

func TestShutdownBeforeServing(t *testing.T) {
	s := NewServer(api.NewRouter())
	if err := s.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.ListenAndServe("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	s.Close()
}

// Pause after the preface succeeded but before handleConn can publish a reader.
type drainHandshakeConn struct {
	net.Conn
	ready  chan struct{}
	resume chan struct{}
}

func (c *drainHandshakeConn) SetDeadline(deadline time.Time) error {
	err := c.Conn.SetDeadline(deadline)
	if deadline.IsZero() {
		close(c.ready)
		<-c.resume
	}
	return err
}

func TestShutdownWhileHandshakeFinishes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := NewServer(api.NewRouter())
		serverConn, peer := net.Pipe()
		defer peer.Close()
		conn := &drainHandshakeConn{serverConn, make(chan struct{}), make(chan struct{})}
		if !server.registerConnection(conn) {
			t.Fatal("failed to register connection")
		}
		go server.handleConn(conn)
		if err := initiateHandshake(t.Context(), peer, time.Second); err != nil {
			t.Fatal(err)
		}
		<-conn.ready
		done := make(chan error, 1)
		go func() { done <- server.Shutdown(t.Context()) }()
		synctest.Wait()
		close(conn.resume)
		if err := <-done; err != nil || len(server.connections) != 0 {
			t.Fatalf("late handoff: %v", err)
		}
	})
}
