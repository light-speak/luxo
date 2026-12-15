package rpc

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/light-speak/luxo/pkg/lux/api"
)

// A TCP pool can lend a connection just before the server starts shutdown.
// The server still owns the original response. A lost reply is not retryable.
func TestShutdownReceivesOneCrossingUnary(t *testing.T) {
	for name, cut := range map[string]int{"before-first-byte": 0, "split-header": 2, "partial-body": 5} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				testCrossingUnary(t, cut)
			})
		})
	}
}

func testCrossingUnary(t *testing.T, cut int) {
	t.Helper()
	var calls atomic.Int32
	server := newDrainTestServer(t, func(ctx context.Context, req *api.Request) error {
		calls.Add(1)
		select {
		case <-time.After(400 * time.Millisecond):
			req.Buf.B = append(req.Buf.B, 7)
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	peer := drainTestPeer(t, server, true)
	synctest.Wait()
	var f bytes.Buffer
	if err := WriteFrame(&f, encodeRequestEnvelope(requestKindCall, "", encodeCallRequest(1, nil, nil))); err != nil {
		t.Fatal(err)
	}
	if cut > 0 {
		if _, err := peer.Write(f.Bytes()[:cut]); err != nil {
			t.Fatal(err)
		}
	}
	done := startTimedDrain(t, server)
	synctest.Wait()
	time.Sleep(250*time.Millisecond - time.Nanosecond)
	if _, err := peer.Write(f.Bytes()[cut:]); err != nil {
		t.Fatalf("lost crossing request: %v", err)
	}
	synctest.Wait()
	if calls.Load() != 1 {
		t.Fatal("crossing call not admitted")
	}
	// The peer may pipeline another message. It cannot extend the handoff.
	if _, err := peer.Write(f.Bytes()); err != nil {
		t.Fatal(err)
	}
	if response, err := ReadFrame(peer, nil); err != nil || !bytes.Equal(response, []byte{statusOK, 7}) {
		t.Fatalf("crossing response: %x %v", response, err)
	}
	if _, err := ReadFrame(peer, nil); !errors.Is(err, io.EOF) {
		t.Fatalf("retired connection: %v", err)
	}
	if err := <-done; err != nil || calls.Load() != 1 {
		t.Fatalf("calls=%d, shutdown=%v", calls.Load(), err)
	}
}

func TestShutdownBoundsIdleRead(t *testing.T) {
	for _, tt := range []struct {
		name        string
		limit, wait time.Duration
	}{
		{"short", 200 * time.Millisecond, 50 * time.Millisecond},
		{"long", 10 * time.Second, 250 * time.Millisecond},
		{"unbounded", 0, 250 * time.Millisecond},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newDrainTestServer(t, func(context.Context, *api.Request) error { t.Error("incomplete request dispatched"); return nil })
				idle := drainTestPeer(t, s, true)
				partial := drainTestPeer(t, s, true)
				if _, err := partial.Write([]byte{0, 0}); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				ctx := t.Context()
				if tt.limit > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, tt.limit)
					defer cancel()
				}
				start := time.Now()
				if err := s.Shutdown(ctx); err != nil || time.Since(start) != tt.wait {
					t.Fatalf("drain: %v in %v, want %v", err, time.Since(start), tt.wait)
				}
				for _, c := range []net.Conn{idle, partial} {
					if _, err := ReadFrame(c, nil); !errors.Is(err, io.EOF) {
						t.Fatalf("idle read: %v", err)
					}
				}
			})
		})
	}
}

func TestShutdownRejectsCrossingStreamBeforeACK(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newDrainTestServer(t, func(context.Context, *api.Request) error { t.Error("unexpected call"); return nil })
		peer := drainTestPeer(t, s, true)
		synctest.Wait()
		done := startTimedDrain(t, s)
		synctest.Wait()
		if err := WriteFrame(peer, encodeRequestEnvelope(requestKindStream, "", encodeCallRequest(1, nil, nil))); err != nil {
			t.Fatal(err)
		}
		requireStreamRestart(t, peer)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

type handoffDeadlineConn struct {
	net.Conn
	failure string
}

func (c *handoffDeadlineConn) SetReadDeadline(deadline time.Time) error {
	switch c.failure {
	case "arm":
		if !deadline.IsZero() {
			return errors.New("cannot arm read deadline")
		}
	case "clear":
		if deadline.IsZero() {
			return errors.New("cannot clear read deadline")
		}
	case "delayed":
		// Model a buffered frame that becomes available at the cutoff even
		// though the transport has not delivered its read timeout yet.
		return nil
	}
	return c.Conn.SetReadDeadline(deadline)
}

func TestShutdownRefusesExpiredOrUnboundedHandoff(t *testing.T) {
	for _, failure := range []string{"arm", "clear", "delayed"} {
		t.Run(failure, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newDrainTestServer(t, func(context.Context, *api.Request) error { t.Error("late call dispatched"); return nil })
				wire, peer := net.Pipe()
				defer peer.Close()
				conn := &handoffDeadlineConn{wire, failure}
				if !s.registerConnection(conn) {
					t.Fatal("failed to register connection")
				}
				go s.handleConn(conn)
				if err := initiateHandshake(t.Context(), peer, time.Second); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				done := startTimedDrain(t, s)
				synctest.Wait()
				if failure == "delayed" {
					time.Sleep(250 * time.Millisecond)
				}
				if failure != "arm" {
					if err := WriteFrame(peer, encodeRequestEnvelope(requestKindCall, "", encodeCallRequest(1, nil, nil))); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := ReadFrame(peer, nil); !errors.Is(err, io.EOF) {
					t.Fatalf("read after handoff failure: %v", err)
				}
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

func TestShutdownAlreadyCanceledOffersNoHandoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := newDrainTestServer(t, func(context.Context, *api.Request) error {
			t.Error("canceled shutdown dispatched work")
			return nil
		})
		peer := drainTestPeer(t, server, true)
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := server.Shutdown(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled shutdown: %v", err)
		}
		if drain := server.closing.Load(); drain == nil || !drain.until.IsZero() {
			t.Fatalf("canceled shutdown opened an admission window: %+v", drain)
		}
		if _, err := ReadFrame(peer, nil); !errors.Is(err, io.EOF) {
			t.Fatalf("client read: %v", err)
		}
	})
}
