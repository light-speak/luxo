package api

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/errors"
	"nhooyr.io/websocket"
)

func TestWSReadDeadlineDoesNotExpireIdleConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := testWSRouter()
		rt.wsLimits.ReadTimeout = time.Second
		ctx, conn := newInMemoryWebSocket(t, rt)
		time.Sleep(2 * time.Second)
		writeWSFrame(t, ctx, conn, websocket.MessageText, sequenceRequest(websocket.MessageText, "getUser", 1))
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		assertSequenceResponse(t, websocket.MessageText, "getUser", 1, data)
	})
}

func TestWSIncompleteMessageExpiresAndReleasesBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := testWSRouter()
		rt.wsLimits.ReadTimeout = time.Second
		ctx, conn := newInMemoryWebSocket(t, rt)
		writer, err := conn.Writer(ctx, websocket.MessageBinary)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = writer.Write(bytes.Repeat([]byte{'x'}, 8192)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if rt.receiveBytes.Load() != 0 || rt.wsConnections.Load() != 0 {
			t.Fatal("slow incomplete message retained receive capacity")
		}
		_ = writer.Close()
	})
}

func TestWSUnaryAdmissionRejectsBeforeDispatch(t *testing.T) {
	for _, mode := range []websocket.MessageType{websocket.MessageText, websocket.MessageBinary} {
		t.Run(mode.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rt := testWSRouter()
				rt.wsLimits = normalizeWSLimits(WebSocketLimits{CallsPerConnection: 1, CallsTotal: 1})
				started := make(chan struct{}, 2)
				release := make(chan struct{})
				original := rt.handlers["getUser"].call
				rt.Handle("getUser", func(ctx context.Context, req *Request) error {
					started <- struct{}{}
					select {
					case <-release:
						return original(ctx, req)
					case <-ctx.Done():
						return ctx.Err()
					}
				})
				ctx, conn := newInMemoryWebSocket(t, rt)
				writeWSFrame(t, ctx, conn, mode, sequenceRequest(mode, "getUser", 1))
				<-started
				writeWSFrame(t, ctx, conn, mode, sequenceRequest(mode, "getUser", 2))
				_, data, err := conn.Read(ctx)
				if err != nil {
					t.Fatal(err)
				}
				requireWSCallError(t, mode, data, 2, 503)
				select {
				case <-started:
					t.Fatal("overloaded handler executed")
				default:
				}
				close(release)
				_, data, err = conn.Read(ctx)
				if err != nil {
					t.Fatal(err)
				}
				assertSequenceResponse(t, mode, "getUser", 1, data)
				synctest.Wait()
				if rt.wsCalls.Load() != 0 {
					t.Fatal("permit leaked")
				}
			})
		})
	}
}

func TestWSAdmissionBudgets(t *testing.T) {
	rt := NewRouterWithOptions(RouterOptions{WebSocket: WebSocketLimits{CallsPerConnection: 2, CallsTotal: 2}})
	a, b := &wsConn{}, &wsConn{}
	if !rt.acquireWSCall(a) || !rt.acquireWSCall(a) {
		t.Fatal("initial admission failed")
	}
	if rt.acquireWSCall(a) || rt.acquireWSCall(b) {
		t.Fatal("limit exceeded")
	}
	if b.calls.Load() != 0 {
		t.Fatal("global rejection leaked local permit")
	}
	rt.releaseWSCall(a)
	if !rt.acquireWSCall(b) {
		t.Fatal("released capacity not available")
	}
	rt.releaseWSCall(a)
	rt.releaseWSCall(b)
	if rt.wsCalls.Load() != 0 {
		t.Fatal("global permit leaked")
	}
}

func TestWSInvalidSequenceIsNotAdmitted(t *testing.T) {
	rt := NewRouterWithOptions(RouterOptions{})
	ws := &wsConn{}
	rt.dispatchWSJSON(t.Context(), ws, map[string]json.RawMessage{"$id": []byte(`"1"`)})
	if rt.wsCalls.Load() != 0 || ws.calls.Load() != 0 {
		t.Fatal("invalid sequence admitted")
	}
}

func TestWSWriteBudgets(t *testing.T) {
	rt := new(Router)
	a, b := &wsConn{router: rt}, &wsConn{router: rt}
	limits := WebSocketLimits{WriteBytesPerConnection: 8, WriteBytesTotal: 10}
	if !a.reserveWrite(8, limits) || a.reserveWrite(1, limits) {
		t.Fatal("local write limit")
	}
	if b.reserveWrite(3, limits) || b.writeBytes.Load() != 0 {
		t.Fatal("global rejection leaked bytes")
	}
	if !b.reserveWrite(2, limits) {
		t.Fatal("exact capacity rejected")
	}
	a.releaseWrite(8)
	b.releaseWrite(2)
	if rt.wsWriteBytes.Load() != 0 {
		t.Fatal("write bytes leaked")
	}
}

func TestWSLimitsRejectNegativeConfiguration(t *testing.T) {
	for _, limits := range []WebSocketLimits{
		{CallsPerConnection: -1}, {CallsTotal: -1}, {WriteBytesPerConnection: -1},
		{WriteBytesTotal: -1}, {WriteTimeout: -1},
		{ConnectionsTotal: -1}, {ReadTimeout: -1},
	} {
		if err := NewRouterWithOptions(RouterOptions{WebSocket: limits}).Prepare(); err == nil {
			t.Fatal("negative limit accepted")
		}
	}
}

func TestWSDisconnectReleasesCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := testWSRouter()
		started := make(chan struct{})
		rt.Handle("getUser", func(ctx context.Context, req *Request) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		})
		ctx, conn := newInMemoryWebSocket(t, rt)
		writeWSFrame(t, ctx, conn, websocket.MessageText, sequenceRequest(websocket.MessageText, "getUser", 1))
		<-started
		if rt.receiveBytes.Load() == 0 {
			t.Fatal("running handler lost receive reservation")
		}
		conn.CloseNow()
		synctest.Wait()
		if rt.wsCalls.Load() != 0 || rt.wsWriteBytes.Load() != 0 || rt.receiveBytes.Load() != 0 || rt.wsConnections.Load() != 0 {
			t.Fatal("disconnect leaked budget")
		}
	})
}

func TestWSOversizedWriteClosesConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := testWSRouter()
		rt.wsLimits = normalizeWSLimits(WebSocketLimits{WriteBytesPerConnection: 1})
		ctx, conn := newInMemoryWebSocket(t, rt)
		writeWSFrame(t, ctx, conn, websocket.MessageText, sequenceRequest(websocket.MessageText, "getUser", 1))
		if _, _, err := conn.Read(ctx); err == nil {
			t.Fatal("oversized response accepted")
		}
		synctest.Wait()
		if rt.wsCalls.Load() != 0 || rt.wsWriteBytes.Load() != 0 {
			t.Fatal("overflow leaked budget")
		}
	})
}

func TestWSSlowWriteDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := testWSRouter()
		rt.wsLimits = normalizeWSLimits(WebSocketLimits{WriteTimeout: time.Millisecond})
		ctx, conn, wire := newPausedWebSocket(t, rt)
		pause := wire.pauseNextWrite()
		writeWSFrame(t, ctx, conn, websocket.MessageText, sequenceRequest(websocket.MessageText, "getUser", 1))
		<-pause.started
		time.Sleep(2 * time.Millisecond)
		synctest.Wait()
		select {
		case <-wire.closed:
		default:
			t.Fatal("slow write not closed")
		}
		if rt.wsCalls.Load() != 0 {
			t.Fatal("slow writer retained permit")
		}
	})
}

// A contended sync.Mutex is not durably blocked in synctest. Exercise the
// queued-writer deadline with the real clock instead of advancing fake time.
func TestWSQueuedWriteDeadline(t *testing.T) {
	rt := testWSRouter()
	rt.wsLimits = normalizeWSLimits(WebSocketLimits{WriteTimeout: 100 * time.Millisecond})
	ctx, conn, wire := newPausedWebSocket(t, rt)
	pause := wire.pauseNextWrite()
	writeWSFrame(t, ctx, conn, websocket.MessageText, sequenceRequest(websocket.MessageText, "getUser", 1))
	<-pause.started
	writeWSFrame(t, ctx, conn, websocket.MessageText, sequenceRequest(websocket.MessageText, "getUser", 2))
	select {
	case <-wire.closed:
	case <-time.After(time.Second):
		t.Fatal("queued write deadline not enforced")
	}
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for rt.wsCalls.Load() != 0 || rt.wsWriteBytes.Load() != 0 {
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatal("queued write retained budget")
		}
	}
}

func TestWSFailedHandlerReleasesBudgetForNextCall(t *testing.T) {
	for _, mode := range []websocket.MessageType{websocket.MessageText, websocket.MessageBinary} {
		for _, panics := range []bool{false, true} {
			t.Run(mode.String()+"/panic="+strconv.FormatBool(panics), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					rt := testWSRouter()
					rt.wsLimits = normalizeWSLimits(WebSocketLimits{CallsPerConnection: 1, CallsTotal: 1})
					original := rt.handlers["getUser"].call
					var calls atomic.Int64
					rt.Handle("getUser", func(ctx context.Context, req *Request) error {
						if calls.Add(1) == 1 {
							if panics {
								panic("injected handler failure")
							}
							return errors.NotFound
						}
						return original(ctx, req)
					})
					ctx, conn := newInMemoryWebSocket(t, rt)
					writeWSFrame(t, ctx, conn, mode, sequenceRequest(mode, "getUser", 1))
					_, data, err := conn.Read(ctx)
					if err != nil {
						t.Fatal(err)
					}
					code := 404
					if panics {
						code = 500
					}
					requireWSCallError(t, mode, data, 1, code)
					synctest.Wait()
					if rt.wsCalls.Load() != 0 || rt.wsWriteBytes.Load() != 0 || rt.receiveBytes.Load() != 0 {
						t.Fatal("failed handler retained request budget")
					}
					writeWSFrame(t, ctx, conn, mode, sequenceRequest(mode, "getUser", 2))
					_, data, err = conn.Read(ctx)
					if err != nil {
						t.Fatal(err)
					}
					assertSequenceResponse(t, mode, "getUser", 2, data)
					if calls.Load() != 2 {
						t.Fatal("next handler was not admitted")
					}
					conn.CloseNow()
					synctest.Wait()
					if rt.wsCalls.Load() != 0 || rt.wsWriteBytes.Load() != 0 || rt.receiveBytes.Load() != 0 || rt.wsConnections.Load() != 0 {
						t.Fatal("disconnect retained request or connection budget")
					}
				})
			})
		}
	}
}

func requireWSCallError(t *testing.T, mode websocket.MessageType, data []byte, id uint64, code int) {
	t.Helper()
	if mode == websocket.MessageText {
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatal(err)
		}
		if string(raw["code"]) != strconv.Itoa(code) || string(raw["$id"]) != strconv.FormatUint(id, 10) {
			t.Fatalf("unexpected error: %s", data)
		}
		return
	}
	gotID, n := codec.ReadVarint(data, 1)
	if n <= 0 || gotID != id || data[0] != BinaryFrameCallError {
		t.Fatalf("unexpected error frame: %x", data)
	}
	wireErr, err := DecodeBinaryError(data[1+n:], 0)
	if err != nil || wireErr.Code != code {
		t.Fatalf("unexpected binary error: %+v, %v", wireErr, err)
	}
}

func TestWSRestartRejectsWhenOnlyAnotherConnectionIsBusy(t *testing.T) {
	for _, mode := range []websocket.MessageType{websocket.MessageText, websocket.MessageBinary} {
		t.Run(mode.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rt := subscriptionIdentityRouter()
				rt.wsLimits.CallsTotal = 1
				entered, release, calls := holdWebSocketCalls(rt)
				ctx, busy := newInMemoryWebSocket(t, rt)
				_, idle := negotiatedWebSocket(t, rt)
				writeWSFrame(t, ctx, busy, mode, sequenceRequest(mode, "getUser", 3))
				<-entered
				done := rt.stopWebSockets(false)
				requireWSFrame(t, ctx, idle, websocket.MessageBinary, []byte{BinaryFrameDrain})
				synctest.Wait()
				// Before the ACK, a global limit can reject a call after its
				// temporary local permit has been returned. This socket is idle.
				writeWSFrame(t, ctx, idle, mode, sequenceRequest(mode, "getUser", 4))
				_, data, err := idle.Read(ctx)
				if err != nil || !bytes.Contains(data, []byte("ServiceRestart")) {
					t.Fatalf("expected a restart rejection: %x, %v", data, err)
				}
				requireWSCallError(t, mode, data, 4, 503)
				writeLateWSSubscription(t, ctx, idle, mode)
				requireSubscriptionError(t, ctx, idle, mode == websocket.MessageBinary, 6, 503)
				writeWSFrame(t, ctx, idle, websocket.MessageBinary, []byte{BinaryFrameDrainAck})
				requireServiceRestart(t, ctx, idle)
				close(release)
				_, data, err = busy.Read(ctx)
				if err != nil || calls.Load() != 1 {
					t.Fatalf("admission changed: calls=%d, err=%v", calls.Load(), err)
				}
				assertSequenceResponse(t, mode, "getUser", 3, data)
				requireServiceRestart(t, ctx, busy)
				<-done
			})
		})
	}
}

func TestWSRestartRejectionYieldsToStreamTerminal(t *testing.T) {
	for _, mode := range []websocket.MessageType{websocket.MessageText, websocket.MessageBinary} {
		t.Run(mode.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rt := testWSRouter()
				ctx, conn := newInMemoryWebSocket(t, rt)
				synctest.Wait()
				var ws *wsConn
				rt.webSockets.mu.Lock()
				for p := range rt.webSockets.peers {
					ws = p
				}
				rt.webSockets.mu.Unlock()
				// A stream writer has reserved its frame but has not locked
				// the socket yet. It does not own a unary call permit.
				if ws == nil || !ws.reserveWrite(64, rt.wsLimits) {
					t.Fatal("missing write reservation")
				}
				defer ws.releaseWrite(64)
				reject := rt.writeWSJSONSubscriptionError
				if mode == websocket.MessageBinary {
					reject = rt.writeWSBinarySubscriptionError
				}
				if err := reject(ctx, ws, 8, errServiceRestart); err != errWSWriteCapacity {
					t.Errorf("rejection ignored a queued stream writer: %v", err)
				}
				if err := rt.writeWSStreamEnd(ctx, ws, 7, mode == websocket.MessageBinary, errServiceRestart); err != nil {
					t.Fatal(err)
				}
				kind, data, err := conn.Read(ctx)
				prefix := []byte(`{"$end":7,`)
				if mode == websocket.MessageBinary {
					prefix = []byte{BinaryFrameStreamError, 7}
				}
				if err != nil || kind != mode || !bytes.HasPrefix(data, prefix) || !bytes.Contains(data, []byte("ServiceRestart")) {
					t.Fatalf("expected the accepted stream terminal: %x, %v", data, err)
				}
			})
		})
	}
}
