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

func startStreamDuringDrain(t *testing.T, router *api.Router, token string) (*Server, net.Conn) {
	t.Helper()
	if err := router.Schema.RegisterAPI(&schema.API{ID: 1, Name: "watch", Stream: true, ReturnType: "Int"}); err != nil {
		t.Fatal(err)
	}
	if err := router.Registry.RegisterSchemaAPIs(router.Schema); err != nil {
		t.Fatal(err)
	}
	s := NewServer(router)
	t.Cleanup(s.Close)
	peer := drainTestPeer(t, s, true)
	if err := WriteFrame(peer, encodeRequestEnvelope(requestKindStream, token, encodeCallRequest(1, nil, nil))); err != nil {
		t.Fatal(err)
	}
	return s, peer
}

func startTimedDrain(t *testing.T, s *Server) <-chan error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- s.Shutdown(ctx) }()
	<-s.done
	return done
}

func requireStreamRestart(t *testing.T, peer net.Conn) {
	t.Helper()
	terminal, err := ReadFrame(peer, nil)
	if err != nil || len(terminal) < 2 || terminal[0] != statusError {
		t.Fatalf("expected restart, got %x, %v", terminal, err)
	}
	var appErr *luxerrors.AppError
	if err := decodeError(terminal[1:]); !errors.As(err, &appErr) || appErr.Code != 503 || appErr.Name != "ServiceRestart" {
		t.Fatalf("wrong stream termination: %v", err)
	}
}

func requireStreamACK(t *testing.T, peer net.Conn) {
	t.Helper()
	if frame, err := ReadFrame(peer, nil); err != nil || !bytes.Equal(frame, []byte{statusOK}) {
		t.Fatalf("ack = %x, %v", frame, err)
	}
	// The pipe also synchronizes the empty write following the ACK header.
	if _, err := peer.Read(nil); err != nil {
		t.Fatal(err)
	}
}

func TestShutdownWhileWritingStreamFrame(t *testing.T) {
	for _, outcome := range []string{"complete", "error", "queued", "cancel"} {
		t.Run(outcome, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { checkStreamFrameDuringShutdown(t, outcome) })
		})
	}
}

func checkStreamFrameDuringShutdown(t *testing.T, outcome string) {
	t.Helper()
	rt := api.NewRouter()
	verified, cancel := context.WithCancel(t.Context())
	defer cancel()
	rt.InternalRequestContext = func(context.Context, string) (context.Context, error) { return verified, nil }
	finish := make(chan struct{})
	rt.HandleStreamNative("watch", func(ctx context.Context, _ *api.StreamParams, _ any, stream *api.Stream) error {
		if err := stream.Send([]byte{1}); err != nil {
			return err
		}
		if outcome == "queued" {
			if err := stream.Send([]byte{2}); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-finish:
		}
		if outcome == "error" {
			return luxerrors.New("ProducerError", 409, "producer finished")
		}
		return nil
	})
	s, peer := startStreamDuringDrain(t, rt, "example")
	requireStreamACK(t, peer)
	// Hold the first write until both the drain and the producer's result
	// are ready. No buffered message has been admitted to the wire yet.
	synctest.Wait()
	done := startTimedDrain(t, s)
	if outcome == "cancel" {
		cancel()
	}
	close(finish)
	synctest.Wait()
	if frame, err := ReadFrame(peer, nil); err != nil || !bytes.Equal(frame, []byte{statusStream, 1}) {
		t.Fatalf("in-flight frame = %x, %v", frame, err)
	}
	if outcome != "cancel" {
		requireStreamRestart(t, peer)
	}
	if frame, err := ReadFrame(peer, nil); !errors.Is(err, io.EOF) {
		t.Fatalf("unexpected extra frame = %x, %v", frame, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestShutdownWaitsForStreamProducer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := api.NewRouter()
		started, finished := make(chan struct{}), make(chan struct{})
		rt.HandleStreamNative("watch", func(ctx context.Context, _ *api.StreamParams, _ any, _ *api.Stream) error {
			close(started)
			<-ctx.Done()
			time.Sleep(500 * time.Millisecond)
			close(finished)
			return ctx.Err()
		})
		s, peer := startStreamDuringDrain(t, rt, "")
		requireStreamACK(t, peer)
		<-started
		done := startTimedDrain(t, s)
		requireStreamRestart(t, peer)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		select {
		case <-finished:
		default:
			t.Error("server reported a clean shutdown while the producer was still releasing dependencies")
		}
		<-finished
	})
}

func TestShutdownCancelsStreamSetup(t *testing.T) {
	for _, stage := range []string{"verify", "prepare", "late-source"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rt := api.NewRouter()
				started := make(chan struct{})
				var released atomic.Int32
				var token string
				if stage == "verify" {
					token = "example"
					rt.InternalRequestContext = func(ctx context.Context, _ string) (context.Context, error) {
						close(started)
						<-ctx.Done()
						return nil, ctx.Err()
					}
				} else {
					rt.HandleStreamForwarded("watch", func(ctx context.Context, _ *api.Request, _ any) (api.PreparedStreamSource, error) {
						close(started)
						<-ctx.Done()
						source := api.PreparedStreamSource{
							Run:   func(context.Context, *api.Stream) error { t.Error("producer started during drain"); return nil },
							Close: func() { released.Add(1) },
						}
						if stage == "late-source" {
							return source, nil
						}
						return source, ctx.Err()
					})
				}
				s, peer := startStreamDuringDrain(t, rt, token)
				<-started
				done := startTimedDrain(t, s)
				requireStreamRestart(t, peer)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if stage != "verify" && released.Load() != 1 {
					t.Fatalf("releases = %d", released.Load())
				}
			})
		})
	}
}

func TestShutdownObservesDisconnectAfterLateFrame(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{})
		s := newDrainTestServer(t, func(ctx context.Context, _ *api.Request) error { close(started); <-ctx.Done(); return ctx.Err() })
		peer := drainTestPeer(t, s, true)
		payload := encodeRequestEnvelope(requestKindCall, "", encodeCallRequest(1, nil, nil))
		if err := WriteFrame(peer, payload); err != nil {
			t.Fatal(err)
		}
		<-started
		done := startTimedDrain(t, s)
		if err := WriteFrame(peer, payload); err != nil {
			t.Fatal(err)
		}
		peer.Close()
		if err := <-done; err != nil {
			t.Fatalf("peer disconnect was not observed during drain: %v", err)
		}
	})
}

func TestShutdownRejectsQueuedStreamAfterAcceptedCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		s := newDrainTestServer(t, func(ctx context.Context, req *api.Request) error {
			<-release
			req.Buf.B = append(req.Buf.B, 7)
			return nil
		})
		peer := drainTestPeer(t, s, true)
		for _, kind := range []byte{requestKindCall, requestKindStream} {
			if err := WriteFrame(peer, encodeRequestEnvelope(kind, "", encodeCallRequest(1, nil, nil))); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}
		done := startTimedDrain(t, s)
		close(release)
		if frame, err := ReadFrame(peer, nil); err != nil || !bytes.Equal(frame, []byte{statusOK, 7}) {
			t.Fatalf("lost admitted call: %x, %v", frame, err)
		}
		requireStreamRestart(t, peer)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestShutdownCancelsIndependentUnaryContext(t *testing.T) {
	for _, trigger := range []string{"disconnect", "deadline"} {
		t.Run(trigger, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				type key struct{}
				verified, cancel := context.WithTimeout(context.WithValue(t.Context(), key{}, "user"), time.Minute)
				defer cancel()
				started, stopped := make(chan struct{}), make(chan struct{})
				s := newDrainTestServer(t, func(ctx context.Context, _ *api.Request) error {
					if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) != time.Minute || ctx.Value(key{}) != "user" {
						t.Error("lost verifier values or deadline")
					}
					close(started)
					<-ctx.Done()
					close(stopped)
					return ctx.Err()
				})
				s.internalRequestContext = func(context.Context, string) (context.Context, error) { return verified, nil }
				peer := drainTestPeer(t, s, true)
				if err := WriteFrame(peer, encodeRequestEnvelope(requestKindCall, "example", encodeCallRequest(1, nil, nil))); err != nil {
					t.Fatal(err)
				}
				<-started
				if trigger == "disconnect" {
					_ = peer.Close()
				} else if err := <-startTimedDrain(t, s); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("expected a full drain period: %v", err)
				}
				synctest.Wait()
				select {
				case <-stopped:
				default:
					t.Error("handler did not observe " + trigger)
				}
				if verified.Err() != nil {
					t.Error("server canceled a context owned by the verifier")
				}
			})
		})
	}
}

func TestVerifiedRequestKeepsConnectionCancellation(t *testing.T) {
	verified := t.Context()
	s := &Server{internalRequestContext: func(context.Context, string) (context.Context, error) {
		return verified, nil
	}}
	parent, cancel := context.WithCancel(verified)
	cancel()
	ctx, release, err := s.requestContext(parent, "example")
	if err != nil {
		t.Fatal(err)
	}
	defer release.close()
	if !errors.Is(ctx.Err(), context.Canceled) || verified.Err() != nil {
		t.Fatal("a late verifier result lost cancellation or canceled its owner")
	}
}

func TestShutdownCancelsForwardedSourceBeforeWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := api.NewRouter()
		verified := t.Context()
		rt.InternalRequestContext = func(context.Context, string) (context.Context, error) { return verified, nil }
		started, released := make(chan struct{}), make(chan struct{})
		rt.HandleStreamForwarded("watch", func(source context.Context, _ *api.Request, _ any) (api.PreparedStreamSource, error) {
			return api.PreparedStreamSource{
				Run: func(ctx context.Context, _ *api.Stream) error {
					close(started)
					<-ctx.Done()
					return ctx.Err()
				},
				Close: func() {
					// The forwarder started its remote work with the preparation
					// context. Only that worker can return its connection.
					<-source.Done()
					close(released)
				},
			}, nil
		})
		s, peer := startStreamDuringDrain(t, rt, "example")
		requireStreamACK(t, peer)
		<-started
		done := startTimedDrain(t, s)
		requireStreamRestart(t, peer)
		if err := <-done; err != nil {
			t.Errorf("source held until the deadline: %v", err)
		}
		<-released
		if verified.Err() != nil {
			t.Fatal("closed the verifier's parent")
		}
	})
}
