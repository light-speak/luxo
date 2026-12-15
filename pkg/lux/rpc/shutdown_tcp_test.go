package rpc

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/lux/api"
)

// On a pool hit exchangeRequest asks for the deadline after GetContext and
// before the first Write. Keep the native TCP connection visible to both
// the idle probe and the Linux observer while the test pauses at that point.
type borrowedTCPContext struct {
	context.Context
	beforeWrite func()
}

func (ctx borrowedTCPContext) Deadline() (time.Time, bool) {
	ctx.beforeWrite()
	return ctx.Context.Deadline()
}

func TestShutdownTCPDrainsAlreadyBorrowedUnary(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var calls atomic.Int32
	server, client, socket := warmShutdownTCPClient(t, ctx, func(_ context.Context, req *api.Request) error {
		req.Buf.B = append(req.Buf.B, byte(calls.Add(1)))
		return nil
	})
	var stopped <-chan error
	gate := borrowedTCPContext{ctx, sync.OnceFunc(func() {
		if socket.state.Load() != connBorrowed || calls.Load() != 2 {
			t.Fatal("expected the warmed connection to be borrowed before the third call")
		}
		stopped = startTimedDrain(t, server)
		// done closes before the listener and connections are drained.
		server.connMu.Lock()
		server.connMu.Unlock()
		startReadinessBusinessServer(t, client.pool.addr)
	})}
	body, err := client.CallWithMaskContext(gate, "", 1, nil, nil)
	if err != nil || !bytes.Equal(body, []byte{3}) || calls.Load() != 3 || stopped == nil {
		t.Fatalf("borrowed call: body=%x err=%v old service calls=%d", body, err, calls.Load())
	}
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	// Close on the server does not guarantee delivery of FIN. Observe it
	// before the next borrow, also ruling out a second response on this socket.
	deadline, _ := ctx.Deadline()
	if err := socket.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	var extra [1]byte
	if n, err := socket.Read(extra[:]); n != 0 || err != io.EOF {
		t.Fatalf("expected only FIN after the response, got %d bytes, %v", n, err)
	}
	body, err = client.CallWithMaskContext(ctx, "", 1, nil, nil)
	if err != nil || !bytes.Equal(body, []byte{22}) || calls.Load() != 3 {
		t.Fatalf("replacement call: body=%x err=%v old service calls=%d", body, err, calls.Load())
	}
}

func TestShutdownTCPNeverReplaysAfterLostReply(t *testing.T) {
	t.Run("FIN", func(t *testing.T) { checkLostTCPReply(t, false) })
	t.Run("RST", func(t *testing.T) { checkLostTCPReply(t, true) })
}

func checkLostTCPReply(t *testing.T, reset bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var effects atomic.Int32
	drop := make(chan net.Conn, 1)
	server, client, socket := warmShutdownTCPClient(t, ctx, func(_ context.Context, req *api.Request) error {
		n := effects.Add(1)
		if n == 3 {
			// Lose the reply after committing the effect. The listener remains
			// available, so an incorrect retry would commit a fourth effect.
			return (<-drop).Close()
		}
		req.Buf.B = append(req.Buf.B, byte(n))
		return nil
	})
	peer := shutdownTCPReader(t, server, socket).conn.(*net.TCPConn)
	if reset {
		if err := peer.SetLinger(0); err != nil {
			t.Fatal(err)
		}
	}
	drop <- peer
	body, err := client.CallWithMaskContext(ctx, "", 1, nil, nil)
	readErr, ok := errors.AsType[*net.OpError](err)
	lost := errors.Is(err, io.EOF) || (ok && readErr.Op == "read" && !readErr.Timeout())
	if !lost || len(body) != 0 || effects.Load() != 3 {
		t.Fatalf("lost reply: body=%x err=%v effects=%d", body, err, effects.Load())
	}
	body, err = client.CallWithMaskContext(ctx, "", 1, nil, nil)
	if err != nil || !bytes.Equal(body, []byte{4}) || effects.Load() != 4 {
		t.Fatalf("explicit next call: body=%x err=%v effects=%d", body, err, effects.Load())
	}
}

func warmShutdownTCPClient(t *testing.T, ctx context.Context, handler api.HandlerFunc) (*Server, *Client, *poolConn) {
	t.Helper()
	server := newDrainTestServer(t, handler)
	client := NewClient(startTestRPCServer(t, server))
	t.Cleanup(client.Close)
	socket := cacheReadinessTestConnections(t, client, ctx, 1)[0]
	t.Cleanup(func() { socket.Close() })
	for n := byte(1); n <= 2; n++ {
		body, err := client.CallWithMaskContext(ctx, "", 1, nil, nil)
		if err != nil || !bytes.Equal(body, []byte{n}) {
			t.Fatalf("warmup %d: body=%x err=%v", n, body, err)
		}
		// A response can arrive before the dispatcher clears busy. Wait for
		// each exchange to finish so the second call activates the observer.
		reader := shutdownTCPReader(t, server, socket)
		for {
			reader.mu.Lock()
			idle := !reader.busy
			reader.mu.Unlock()
			if idle {
				break
			}
			if ctx.Err() != nil {
				t.Fatal(ctx.Err())
			}
			runtime.Gosched()
		}
	}
	server.connMu.Lock()
	observed := server.readObserversStarted
	server.connMu.Unlock()
	if runtime.GOOS == "linux" && !observed {
		t.Fatal("second exchange did not activate the Linux observer")
	}
	return server, client, socket
}

func shutdownTCPReader(t *testing.T, server *Server, socket *poolConn) *connectionReader {
	t.Helper()
	server.connMu.Lock()
	defer server.connMu.Unlock()
	for conn, reader := range server.connections {
		if len(server.connections) == 1 && reader != nil && conn.RemoteAddr().String() == socket.LocalAddr().String() {
			return reader
		}
	}
	t.Fatal("expected exactly one connection matching the warmed client socket")
	return nil
}
