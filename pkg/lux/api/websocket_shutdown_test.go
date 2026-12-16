package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"nhooyr.io/websocket"
)

func TestWebSocketShutdownWaitsForUnaryResponses(t *testing.T) {
	for _, mode := range []websocket.MessageType{websocket.MessageText, websocket.MessageBinary} {
		t.Run(mode.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { testWSShutdownPendingResponse(t, mode) })
		})
	}
}

func holdWebSocketCalls(rt *Router) (<-chan struct{}, chan<- struct{}, *atomic.Int32) {
	entered, release := make(chan struct{}, 2), make(chan struct{})
	var calls atomic.Int32
	original := rt.handlers["getUser"].call
	rt.Handle("getUser", func(ctx context.Context, req *Request) error {
		calls.Add(1)
		entered <- struct{}{}
		select {
		case <-release:
			return original(ctx, req)
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	return entered, release, &calls
}

func testWSShutdownPendingResponse(t *testing.T, mode websocket.MessageType) {
	rt := subscriptionIdentityRouter()
	entered, release, calls := holdWebSocketCalls(rt)
	ctx, conn := newInMemoryWebSocket(t, rt)
	subscribeIdentity(t, ctx, conn, mode == websocket.MessageBinary, 1)
	_, idle := newInMemoryWebSocket(t, rt)
	for _, id := range []uint64{3, 4} {
		writeWSFrame(t, ctx, conn, mode, sequenceRequest(mode, "getUser", id))
		<-entered
	}
	stopped := make(chan error, 2)
	for range 2 {
		go func() { stopped <- rt.ShutdownWebSockets(ctx) }()
	}
	synctest.Wait()
	requireServiceRestart(t, ctx, idle)
	writeWSFrame(t, ctx, conn, mode, sequenceRequest(mode, "getUser", 5))
	writeLateWSSubscription(t, ctx, conn, mode)
	synctest.Wait()
	if calls.Load() != 2 || len(stopped) != 0 || rt.Streams.SubCount("watchIdentity") != 1 {
		t.Fatal("admitted work after shutdown or lost pending response")
	}
	close(release)
	var responses [2][]byte
	for i := range responses {
		var err error
		_, responses[i], err = conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
	}
	assertDrainResponses(t, mode, responses)
	requireServiceRestart(t, ctx, conn)
	for range 2 {
		if err := <-stopped; err != nil {
			t.Fatal(err)
		}
	}
	if rt.wsConnections.Load() != 0 || rt.wsCalls.Load() != 0 || rt.Streams.SubCount("watchIdentity") != 0 || rt.wsWriteBytes.Load() != 0 || rt.receiveBytes.Load() != 0 {
		t.Fatal("drained socket retained work")
	}
}

func assertDrainResponses(t *testing.T, mode websocket.MessageType, frames [2][]byte) {
	t.Helper()
	first, second := uint64(3), uint64(4)
	if mode == websocket.MessageBinary && len(frames[0]) > 1 && frames[0][1] == 4 || mode == websocket.MessageText && bytes.Contains(frames[0], []byte(`"$id":4`)) {
		first, second = second, first
	}
	assertSequenceResponse(t, mode, "getUser", first, frames[0])
	assertSequenceResponse(t, mode, "getUser", second, frames[1])
}

func requireServiceRestart(t *testing.T, ctx context.Context, conn *websocket.Conn) {
	t.Helper()
	if _, _, err := conn.Read(ctx); websocket.CloseStatus(err) != websocket.StatusServiceRestart {
		t.Fatalf("expected service restart: %v", err)
	}
}

func TestWebSocketShutdownRejectsUpgrade(t *testing.T) {
	rt := testWSRouter()
	if err := rt.ShutdownWebSockets(t.Context()); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/luvia", nil)
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("Connection", "Upgrade")
	w := httptest.NewRecorder()
	rt.ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable || rt.wsConnections.Load() != 0 {
		t.Fatalf("late upgrade: HTTP %d", w.Code)
	}
	if err := rt.ShutdownWebSockets(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestWebSocketShutdownCancelsBlockedWorkAtDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := testWSRouter()
		started, aborted := make(chan struct{}), make(chan struct{})
		rt.Handle("getUser", func(ctx context.Context, _ *Request) error {
			close(started)
			<-ctx.Done()
			close(aborted)
			return ctx.Err()
		})
		ctx, conn := newInMemoryWebSocket(t, rt)
		writeWSFrame(t, ctx, conn, websocket.MessageBinary, sequenceRequest(websocket.MessageBinary, "getUser", 3))
		<-started
		deadline, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		now := time.Now()
		if err := rt.ShutdownWebSockets(deadline); !errors.Is(err, context.DeadlineExceeded) || time.Since(now) != time.Second {
			t.Fatalf("shutdown: %v after %v", err, time.Since(now))
		}
		<-aborted
		synctest.Wait()
		if rt.wsCalls.Load() != 0 || rt.wsConnections.Load() != 0 {
			t.Fatal("deadline retained a connection")
		}
		if err := rt.ShutdownWebSockets(ctx); err != nil {
			t.Fatal(err)
		}
	})
}

type heldWSUpgrade struct {
	http.ResponseWriter
	hijacked                    bool
	handOff, handedOff, release chan struct{}
}

func (w *heldWSUpgrade) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, buf, err := w.ResponseWriter.(http.Hijacker).Hijack()
	<-w.handOff
	w.hijacked = true
	return conn, buf, err
}

// Accept reads the subprotocol header after Hijack has returned. Pause here,
// where HTTP has relinquished the socket but the WS peer is not ready yet.
func (w *heldWSUpgrade) Header() http.Header {
	if w.hijacked {
		w.hijacked = false
		close(w.handedOff)
		<-w.release
	}
	return w.ResponseWriter.Header()
}

func TestWebSocketShutdownJoinsHandshakes(t *testing.T) {
	for _, tc := range []struct {
		name            string
		before, timeout bool
	}{
		{"graceful-before-handoff", true, false},
		{"graceful-after-handoff", false, false},
		{"timeout-before-handoff", true, true},
		{"timeout-after-handoff", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { testWSShutdownHandshake(t, tc.before, tc.timeout) })
		})
	}
}

func testWSShutdownHandshake(t *testing.T, before, timeout bool) {
	rt := testWSRouter()
	w := &heldWSUpgrade{handOff: make(chan struct{}), handedOff: make(chan struct{}), release: make(chan struct{})}
	ctx, conn := newInMemoryWebSocket(t, http.HandlerFunc(func(writer http.ResponseWriter, r *http.Request) {
		w.ResponseWriter = writer
		rt.ServeHTTP(w, r)
	}))
	if !before {
		close(w.handOff)
		<-w.handedOff
	}
	deadline, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- rt.ShutdownWebSockets(deadline) }()
	synctest.Wait()
	if len(done) != 0 {
		t.Error("shutdown overlooked an upgrade")
	}
	if timeout {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}
	if before {
		close(w.handOff)
		<-w.handedOff
	}
	if timeout {
		read, stop := context.WithTimeout(ctx, time.Second)
		if _, _, err := conn.Read(read); err == nil || read.Err() != nil {
			t.Errorf("socket still open while registration stalled: %v", err)
		}
		stop()
	}
	close(w.release)
	if !timeout {
		requireServiceRestart(t, ctx, conn)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	synctest.Wait()
	if rt.wsConnections.Load() != 0 {
		t.Fatal("upgrade retained its slot")
	}
}

func writeLateWSSubscription(t *testing.T, ctx context.Context, conn *websocket.Conn, mode websocket.MessageType) {
	t.Helper()
	request := []byte(`{"$id":6,"$sub":"watchIdentity"}`)
	if mode == websocket.MessageBinary {
		request = []byte{BinaryFrameSubscribe, 6, 71, 0, 0}
	}
	writeWSFrame(t, ctx, conn, mode, request)
}

func TestWebSocketShutdownStopsQueuedWriters(t *testing.T) {
	ws := &wsConn{ctx: t.Context()}
	ws.calls.Store(wsRestarting)
	if err := ws.writeBinary(t.Context(), []byte{1}); !errors.Is(err, context.Canceled) {
		t.Fatalf("late stream write = %v", err)
	}
	if ws.writeBytes.Load() != 0 {
		t.Fatal("late stream write retained budget")
	}
}

func TestWebSocketShutdownBoundedForSilentClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := testWSRouter()
		ctx, _ := newInMemoryWebSocket(t, rt)
		synctest.Wait()
		deadline, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		now := time.Now()
		err := rt.ShutdownWebSockets(deadline)
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(now) != time.Second {
			t.Fatalf("timeout = %v after %v", err, time.Since(now))
		}
		synctest.Wait()
		if rt.wsConnections.Load() != 0 {
			t.Fatal("shutdown did not force silent peer off socket")
		}
	})
}

func negotiatedWebSocket(t *testing.T, rt *Router) (context.Context, *websocket.Conn) {
	t.Helper()
	ctx, conn := newInMemoryWebSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.RawQuery = "region=1&luxo_drain=1"
		rt.ServeHTTP(w, r)
	}))
	synctest.Wait()
	return ctx, conn
}

func TestWebSocketDrainOrderedCutoff(t *testing.T) {
	for _, mode := range []websocket.MessageType{websocket.MessageText, websocket.MessageBinary} {
		t.Run(mode.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { exerciseDrainCutoff(t, mode) })
		})
	}
}

func exerciseDrainCutoff(t *testing.T, mode websocket.MessageType) {
	rt := subscriptionIdentityRouter()
	rt.SetBinaryOnly(mode == websocket.MessageBinary)
	entered, release, _ := holdWebSocketCalls(rt)
	ctx, conn := negotiatedWebSocket(t, rt)
	writeWSFrame(t, ctx, conn, websocket.MessageBinary, []byte{0x21})
	synctest.Wait()
	stopped := make(chan error, 1)
	go func() { stopped <- rt.ShutdownWebSockets(ctx) }()
	requireWSFrame(t, ctx, conn, websocket.MessageBinary, []byte{0x20})
	writeWSFrame(t, ctx, conn, websocket.MessageBinary, []byte{0x21, 0})
	writeWSFrame(t, ctx, conn, mode, sequenceRequest(mode, "getUser", 3))
	<-entered
	writeWSFrame(t, ctx, conn, websocket.MessageBinary, []byte{0x21})
	writeWSFrame(t, ctx, conn, websocket.MessageBinary, []byte{0x21})
	writeWSFrame(t, ctx, conn, mode, sequenceRequest(mode, "getUser", 4))
	synctest.Wait()
	if len(entered) != 0 {
		t.Fatal("late call admitted")
	}
	close(release)
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertSequenceResponse(t, mode, "getUser", 3, data)
	requireServiceRestart(t, ctx, conn)
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
}

func TestWebSocketDrainAckDeadlineBeforeTimerCallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := testWSRouter()
		ctx, conn := negotiatedWebSocket(t, rt)
		start := time.Now()
		stopped := make(chan error, 1)
		go func() { stopped <- rt.ShutdownWebSockets(ctx) }()
		requireWSFrame(t, ctx, conn, websocket.MessageBinary, []byte{BinaryFrameDrain})
		synctest.Wait()

		// Delay only the callback, as if it had not acquired the registry
		// lock. The admission deadline must remain one second after start.
		var ws *wsConn
		rt.webSockets.mu.Lock()
		for socket, peer := range rt.webSockets.peers {
			if peer.ack != nil && peer.ack.Reset(2*time.Second) {
				ws = socket
			}
		}
		rt.webSockets.mu.Unlock()
		if ws == nil {
			t.Fatal("missing pending drain acknowledgment")
		}
		time.Sleep(time.Second - time.Nanosecond)
		if !rt.acquireWSCall(ws) {
			t.Fatal("rejected a call before the ACK deadline")
		}
		for range 2 {
			time.Sleep(time.Nanosecond)
			if rt.acquireWSCall(ws) {
				rt.releaseWSCall(ws)
				t.Errorf("admitted a call at %v while the timer callback was delayed", time.Since(start))
			}
		}
		rt.releaseWSCall(ws)
		requireServiceRestart(t, ctx, conn)
		if err := <-stopped; err != nil || time.Since(start) != 2*time.Second {
			t.Fatalf("delayed callback did not close the idle socket: %v, %v", time.Since(start), err)
		}
	})
}

func TestWebSocketDrainAckBound(t *testing.T) {
	for _, scenario := range []string{"ack", "timeout", "disconnect"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rt := testWSRouter()
				ctx, conn := negotiatedWebSocket(t, rt)
				start := time.Now()
				stopped := make(chan error, 1)
				go func() { stopped <- rt.ShutdownWebSockets(ctx) }()
				requireWSFrame(t, ctx, conn, websocket.MessageBinary, []byte{0x20})
				var elapsed time.Duration
				switch scenario {
				case "ack":
					writeWSFrame(t, ctx, conn, websocket.MessageBinary, []byte{0x21})
					requireServiceRestart(t, ctx, conn)
				case "timeout":
					elapsed = time.Second
					requireServiceRestart(t, ctx, conn)
				case "disconnect":
					// Let the notice writer finish successfully. Disconnecting
					// mid-write takes the separate write-failure path instead.
					synctest.Wait()
					var ack *webSocketDrainAck
					rt.webSockets.mu.Lock()
					for _, peer := range rt.webSockets.peers {
						ack = peer.ack
					}
					rt.webSockets.mu.Unlock()
					conn.CloseNow()
					synctest.Wait()
					if ack == nil || ack.Stop() {
						t.Fatal("disconnect did not stop the pending ACK timer")
					}
				}
				if err := <-stopped; err != nil || time.Since(start) != elapsed {
					t.Fatalf("shutdown took %v, want %v: %v", time.Since(start), elapsed, err)
				}
			})
		})
	}
}

type slowUpgradeWriter struct {
	http.ResponseWriter
	hold chan struct{}
}

func (w slowUpgradeWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, buf, err := w.ResponseWriter.(http.Hijacker).Hijack()
	if err != nil {
		return nil, nil, err
	}
	wrapped := &slowNoticeConn{Conn: conn, hold: w.hold}
	buf.Writer.Reset(wrapped)
	return wrapped, buf, nil
}

type slowNoticeConn struct {
	net.Conn
	hold chan struct{}
}

func (c *slowNoticeConn) Write(p []byte) (int, error) {
	<-c.hold
	return c.Conn.Write(p)
}

func TestWebSocketDrainCountsBlockedNotice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := testWSRouter()
		hold := make(chan struct{})
		ctx, conn := newInMemoryWebSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.URL.RawQuery = "luxo_drain=1"
			rt.ServeHTTP(slowUpgradeWriter{w, hold}, r)
		}))
		synctest.Wait()
		var peer *wsConn
		rt.webSockets.mu.Lock()
		for ws := range rt.webSockets.peers {
			peer = ws
		}
		rt.webSockets.mu.Unlock()
		// Keep one call in flight until after the notice is delivered.
		// A close handshake would also wait on the held writer mutex.
		if peer == nil || !rt.acquireWSCall(peer) {
			t.Fatal("missing peer or rejected initial call")
		}
		stopped := make(chan error, 1)
		go func() { stopped <- rt.ShutdownWebSockets(ctx) }()
		synctest.Wait()
		time.Sleep(time.Second)
		synctest.Wait()
		if rt.webSockets.accepts(peer) {
			t.Error("an unread notice extended admission past one second")
		}
		close(hold)
		requireWSFrame(t, ctx, conn, websocket.MessageBinary, []byte{0x20})
		rt.releaseWSCall(peer)
		requireServiceRestart(t, ctx, conn)
		if err := <-stopped; err != nil {
			t.Fatal(err)
		}
	})
}

func TestWebSocketDrainWriteFailureClosesAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := testWSRouter()
		ctx, conn := negotiatedWebSocket(t, rt)
		rt.webSockets.mu.Lock()
		for peer := range rt.webSockets.peers {
			canceled, cancel := context.WithCancel(ctx)
			cancel()
			peer.auth = &wsAuthentication{ctx: canceled}
		}
		rt.webSockets.mu.Unlock()
		done := make(chan error, 1)
		now := time.Now()
		go func() { done <- rt.ShutdownWebSockets(ctx) }()
		requireServiceRestart(t, ctx, conn)
		if err := <-done; err != nil || time.Since(now) != 0 {
			t.Fatalf("failed notice delayed shutdown by %v: %v", time.Since(now), err)
		}
	})
}

func TestWebSocketDrainNegotiation(t *testing.T) {
	for query, want := range map[string]bool{
		"":                            false,
		"foo=luxo_drain=1":            false,
		"luxo_drain":                  false,
		"luxo_drain=0":                false,
		"luxo_drain=01":               false,
		"luxo_drain=1":                true,
		"region=foo&luxo_drain=1&x=y": true,
		"region=foo&luxo%5Fdrain=%31": true,
		"luxo_drain=1;foo":            false,
		"luxo_drain=1&luxo_drain=1":   false,
		"luxo_drain=1&luxo%5fdrain=0": false,
		"luxo_drain=1&luxo_drain=%zz": false,
		"luxo_drain=%zz":              false,
		"%zz=1":                       false,
	} {
		if got := webSocketDrainRequested(query); got != want {
			t.Errorf("drain negotiation for %q = %t, want %t", query, got, want)
		}
	}
	for _, query := range []string{"", "luxo_drain=1", "region=1&luxo_drain=1"} {
		if n := testing.AllocsPerRun(100, func() { webSocketDrainRequested(query) }); n != 0 {
			t.Errorf("negotiating %q allocated %v times", query, n)
		}
	}
}

func TestWebSocketDrainAcknowledgmentWithFullReceiveBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := testWSRouter()
		rt.bodyLimits = normalizeBodyLimits(BodyLimits{RequestBytes: 4095, ReceiveBytesTotal: 4096})
		entered, release, _ := holdWebSocketCalls(rt)
		ctx, conn := negotiatedWebSocket(t, rt)
		writeWSFrame(t, ctx, conn, websocket.MessageBinary, sequenceRequest(websocket.MessageBinary, "getUser", 3))
		<-entered
		if rt.receiveBytes.Load() != rt.bodyLimits.ReceiveBytesTotal {
			t.Fatal("pending call did not fill the receive budget")
		}
		done := make(chan error, 1)
		go func() { done <- rt.ShutdownWebSockets(ctx) }()
		requireWSFrame(t, ctx, conn, websocket.MessageBinary, []byte{0x20})
		writeWSFrame(t, ctx, conn, websocket.MessageBinary, []byte{0x21})
		synctest.Wait()
		close(release)
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("lost reply while waiting for drain: %v", err)
		}
		assertSequenceResponse(t, websocket.MessageBinary, "getUser", 3, data)
		requireServiceRestart(t, ctx, conn)
		if err := <-done; err != nil || rt.wsWriteBytes.Load() != 0 || rt.receiveBytes.Load() != 0 {
			t.Fatalf("shutdown or byte accounting failed: %v", err)
		}
	})
}

func TestWebSocketDrainNoticeWithFullWriteBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const responseBytes = 13 // getUser(id=42) with sequence 3, including the binary envelope.
		req := sequenceRequest(websocket.MessageBinary, "getUser", 3)
		rt := testWSRouter()
		rt.wsLimits = normalizeWSLimits(WebSocketLimits{WriteBytesPerConnection: responseBytes, WriteBytesTotal: responseBytes})
		hold := make(chan struct{})
		ctx, conn := newInMemoryWebSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.URL.RawQuery = "luxo_drain=1"
			rt.ServeHTTP(slowUpgradeWriter{w, hold}, r)
		}))
		writeWSFrame(t, ctx, conn, websocket.MessageBinary, req)
		synctest.Wait()
		if got := rt.wsWriteBytes.Load(); got != responseBytes {
			close(hold)
			t.Fatalf("pending bytes = %d, want %d", got, responseBytes)
		}
		// Start retirement synchronously while a response holds the write
		// lock. A mutex waiter is not a durable synctest blocking point.
		done := rt.stopWebSockets(false)
		close(hold)
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("lost reply while waiting for drain: %v", err)
		}
		assertSequenceResponse(t, websocket.MessageBinary, "getUser", 3, data)
		requireWSFrame(t, ctx, conn, websocket.MessageBinary, []byte{0x20})
		writeWSFrame(t, ctx, conn, websocket.MessageBinary, []byte{0x21})
		requireServiceRestart(t, ctx, conn)
		<-done
		if rt.wsWriteBytes.Load() != 0 || rt.receiveBytes.Load() != 0 {
			t.Fatal("shutdown leaked a byte reservation")
		}
	})
}

func TestWebSocketDrainReadsExactAckWithFullBudget(t *testing.T) {
	rt := testWSRouter()
	rt.bodyLimits = normalizeBodyLimits(BodyLimits{RequestBytes: 8191, ReceiveBytesTotal: 8192})
	rt.webSockets.stopping.Store(true)
	rt.receiveBytes.Store(rt.bodyLimits.ReceiveBytesTotal)
	lease := rt.newReceiveLease()
	ack := []byte{BinaryFrameDrainAck}
	got, err := rt.readWSFrame(bytes.NewReader(ack), websocket.MessageBinary, true, &lease)
	lease.release()
	if err != nil || !bytes.Equal(got, ack) || rt.receiveBytes.Load() != rt.bodyLimits.ReceiveBytesTotal {
		t.Fatalf("control ACK = %x, err = %v, held = %d", got, err, rt.receiveBytes.Load())
	}
}

func TestWebSocketDrainAckCapacityIsControlOnly(t *testing.T) {
	ack := []byte{BinaryFrameDrainAck}
	for _, tc := range []struct {
		name            string
		kind            websocket.MessageType
		optIn, retiring bool
		message         []byte
	}{
		{"unnegotiated", websocket.MessageBinary, false, true, ack},
		{"still accepting", websocket.MessageBinary, true, false, ack},
		{"text", websocket.MessageText, true, true, ack},
		{"empty", websocket.MessageBinary, true, true, nil},
		{"different tag", websocket.MessageBinary, true, true, []byte{BinaryFrameCallRequest}},
		{"extra byte", websocket.MessageBinary, true, true, []byte{BinaryFrameDrainAck, 0}},
		{"partial body", websocket.MessageBinary, true, true, append(make([]byte, 4096), BinaryFrameDrainAck)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := testWSRouter()
			rt.bodyLimits = normalizeBodyLimits(BodyLimits{RequestBytes: 8191, ReceiveBytesTotal: 8192})
			rt.webSockets.stopping.Store(tc.retiring)
			// For the partial frame only growth fails. Its suffix is not a new ACK.
			held := rt.bodyLimits.ReceiveBytesTotal
			if len(tc.message) > 4096 {
				held -= 4096
			}
			rt.receiveBytes.Store(held)
			lease := rt.newReceiveLease()
			reader := bytes.NewReader(tc.message)
			_, err := rt.readWSFrame(reader, tc.kind, tc.optIn, &lease)
			lease.release()
			if !errors.Is(err, errReceiveCapacity) || rt.receiveBytes.Load() != held {
				t.Fatalf("business capacity bypass or leak: %v", err)
			}
			if len(tc.message) > 4096 && reader.Len() != 1 {
				t.Fatal("read past the reserved buffer")
			}
		})
	}
}

func TestWebSocketShutdownInterruptsCloseDuringPreparation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := preparedInputRouter(t, true)
		entered, finished := make(chan struct{}), make(chan struct{})
		rt.HandleStreamPrepared("watch", func(ctx context.Context, _ *Request, _ any) (PreparedStreamHandler, error) {
			close(entered)
			<-ctx.Done()
			close(finished)
			return nil, ctx.Err()
		})
		ctx, conn := newInMemoryWebSocket(t, rt)
		writeWSFrame(t, ctx, conn, websocket.MessageText, []byte(`{"$id":1,"$sub":"watch","state":"OPEN"}`))
		synctest.Wait()
		select {
		case <-entered:
		default:
			t.Fatal("not admitted")
		}
		deadline, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		start := time.Now()
		err := rt.ShutdownWebSockets(deadline)
		<-finished
		synctest.Wait()
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != time.Second {
			t.Fatalf("shutdown took %s: %v", time.Since(start), err)
		}
		if n := rt.wsConnections.Load(); n != 0 {
			t.Errorf("%d peers still held after canceled preparation", n)
		}
	})
}

func TestWebSocketDrainRejectionPreservesReplyBudget(t *testing.T) {
	for _, mode := range []websocket.MessageType{websocket.MessageText, websocket.MessageBinary} {
		for _, op := range []string{"call", "subscription"} {
			t.Run(mode.String()+"/"+op, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) { testWSRejectionBudget(t, mode, op) })
			})
		}
	}
}

func testWSRejectionBudget(t *testing.T, mode websocket.MessageType, op string) {
	const budget = 4096
	rt := subscriptionIdentityRouter()
	rt.wsLimits = normalizeWSLimits(WebSocketLimits{WriteBytesPerConnection: budget, WriteBytesTotal: budget, WriteTimeout: 50 * time.Millisecond})
	entered, release, _ := holdWebSocketCalls(rt)
	hold := make(chan struct{})
	ctx, conn := newInMemoryWebSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt.ServeHTTP(slowUpgradeWriter{w, hold}, r)
	}))
	writeWSFrame(t, ctx, conn, mode, sequenceRequest(mode, "getUser", 3))
	<-entered
	done := rt.stopWebSockets(false)
	if op == "subscription" {
		writeLateWSSubscription(t, ctx, conn, mode)
	} else {
		writeWSFrame(t, ctx, conn, mode, sequenceRequest(mode, "getUser", 4))
	}
	synctest.Wait()
	// A full-size reply or stream terminal must still fit in both budgets.
	rt.webSockets.mu.Lock()
	for ws := range rt.webSockets.peers {
		if !ws.reserveWrite(budget, rt.wsLimits) {
			t.Errorf("rejection took %d local and %d global business bytes", ws.writeBytes.Load(), rt.wsWriteBytes.Load())
		} else {
			ws.releaseWrite(budget)
		}
	}
	rt.webSockets.mu.Unlock()
	// A peer that cannot receive the rejection for a full write timeout
	// recovers before the accepted call returns. Only that call should write.
	time.Sleep(2 * rt.wsLimits.WriteTimeout)
	synctest.Wait()
	close(hold)
	close(release)
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertSequenceResponse(t, mode, "getUser", 3, data)
	requireServiceRestart(t, ctx, conn)
	<-done
	if rt.wsWriteBytes.Load() != 0 {
		t.Fatal("shutdown retained write capacity")
	}
}

func TestWebSocketDrainSkipsLargeOrQueuedRejections(t *testing.T) {
	ws := &wsConn{ctx: t.Context()}
	// The shutdown gate avoids a real write if a regression bypasses the limit.
	ws.calls.Store(wsRestarting)
	if err := ws.writeMessage(t.Context(), websocket.MessageText, make([]byte, 1025), true); !errors.Is(err, errWSWriteCapacity) {
		t.Errorf("oversized restart rejection: %v", err)
	}
	ws.mu.Lock()
	defer ws.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- ws.writeMessage(t.Context(), websocket.MessageBinary, []byte{1}, true) }()
	select {
	case err := <-done:
		if !errors.Is(err, errWSWriteCapacity) {
			t.Errorf("contended restart rejection: %v", err)
		}
	case <-time.After(time.Second):
		t.Error("rejection queued behind a business frame")
	}
}

func TestWebSocketDrainPreservesActiveCallsUnderLegacyPressure(t *testing.T) {
	for _, scope := range []string{"write", "write-total", "read", "response"} {
		t.Run(scope, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rt := testWSRouter()
				if scope == "write" {
					rt.wsLimits = normalizeWSLimits(WebSocketLimits{WriteBytesPerConnection: 16})
				} else if scope == "write-total" {
					rt.wsLimits = normalizeWSLimits(WebSocketLimits{WriteBytesTotal: 16})
				} else if scope == "response" {
					rt.bodyLimits = normalizeBodyLimits(BodyLimits{ResponseBytes: 16})
				} else {
					rt.bodyLimits = normalizeBodyLimits(BodyLimits{RequestBytes: 4095, ReceiveBytesTotal: 4096})
				}
				entered, release, _ := holdWebSocketCalls(rt)
				ctx, conn := newInMemoryWebSocket(t, rt)
				writeWSFrame(t, ctx, conn, websocket.MessageBinary, sequenceRequest(websocket.MessageBinary, "getUser", 3))
				<-entered
				done := make(chan error, 1)
				go func() { done <- rt.ShutdownWebSockets(ctx) }()
				synctest.Wait()
				writeWSFrame(t, ctx, conn, websocket.MessageBinary, sequenceRequest(websocket.MessageBinary, "getUser", 4))
				synctest.Wait()
				close(release)
				_, data, err := conn.Read(ctx)
				if err != nil {
					t.Fatal("lost originally admitted response", err)
				}
				assertSequenceResponse(t, websocket.MessageBinary, "getUser", 3, data)
				requireServiceRestart(t, ctx, conn)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

type eagerWebSocketUpgrade struct {
	http.ResponseWriter
	http.Hijacker
	flushed *atomic.Bool
}

func (w eagerWebSocketUpgrade) WriteHeaderNow() {
	w.flushed.Store(true)
}

func TestWebSocketUpgradePreservesEagerHeaders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := testWSRouter()
		var flushed atomic.Bool
		ctx, conn := newInMemoryWebSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rt.ServeHTTP(eagerWebSocketUpgrade{w, w.(http.Hijacker), &flushed}, r)
		}))
		writeWSFrame(t, ctx, conn, websocket.MessageBinary, sequenceRequest(websocket.MessageBinary, "getUser", 3))
		_, frame, err := conn.Read(ctx)
		if err != nil || !flushed.Load() {
			t.Fatalf("upgrade lost eager flush: %v", err)
		}
		assertSequenceResponse(t, websocket.MessageBinary, "getUser", 3, frame)
	})
}

func TestWebSocketAbortClosesUnderlyingTLSConnection(t *testing.T) {
	l, r := net.Pipe()
	defer r.Close()
	defer l.Close()
	upgrade := webSocketUpgrade{socket: tls.Server(l, &tls.Config{})}
	upgrade.abort()
	if err := r.SetDeadline(time.Now().Add(time.Second)); err == nil {
		t.Fatal("retained the TLS socket after the shutdown deadline")
	}
}

func TestWebSocketShutdownJoinsCanceledProducer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := subscriptionIdentityRouter()
		started, finished := make(chan struct{}), make(chan struct{})
		rt.HandleStreamNative("watchIdentity", func(ctx context.Context, _ *StreamParams, _ any, _ *Stream) error {
			close(started)
			<-ctx.Done()
			time.Sleep(500 * time.Millisecond)
			close(finished)
			return ctx.Err()
		})
		ctx, conn := newInMemoryWebSocket(t, rt)
		subscribeIdentity(t, ctx, conn, false, 1)
		<-started
		done := make(chan error, 1)
		go func() { done <- rt.ShutdownWebSockets(ctx) }()
		requireServiceRestart(t, ctx, conn)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		select {
		case <-finished:
		default:
			t.Error("closed before stream producer released dependencies")
		}
		<-finished
	})
}

func TestWebSocketDrainCancelsPendingSubscription(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(map[bool]string{false: "canceled", true: "late-source"}[late], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rt := subscriptionIdentityRouter()
				entered := make(chan struct{})
				var released atomic.Int32
				rt.HandleStreamForwarded("watchIdentity", func(ctx context.Context, _ *Request, _ any) (PreparedStreamSource, error) {
					close(entered)
					<-ctx.Done()
					if !late {
						return PreparedStreamSource{}, ctx.Err()
					}
					return PreparedStreamSource{
						Run:   func(context.Context, *Stream) error { t.Error("unexpected producer"); return nil },
						Close: func() { released.Add(1) },
					}, nil
				})
				ctx, conn := negotiatedWebSocket(t, rt)
				writeWSFrame(t, ctx, conn, websocket.MessageBinary, []byte{BinaryFrameSubscribe, 1, 71, 0, 0})
				<-entered
				done := make(chan error, 1)
				started := time.Now()
				go func() { done <- rt.ShutdownWebSockets(ctx) }()
				notified := false
				for {
					kind, data, err := conn.Read(ctx)
					if websocket.CloseStatus(err) == websocket.StatusServiceRestart {
						break
					}
					if err != nil {
						t.Fatal(err)
					}
					if kind != websocket.MessageBinary {
						t.Fatalf("unexpected message type %v", kind)
					}
					if bytes.Equal(data, []byte{BinaryFrameDrain}) {
						notified = true
						writeWSFrame(t, ctx, conn, kind, []byte{BinaryFrameDrainAck})
					} else if !bytes.Contains(data, []byte("ServiceRestart")) {
						t.Fatalf("unexpected frame: %x", data)
					}
				}
				if err := <-done; err != nil || !notified || time.Since(started) >= time.Second {
					t.Fatalf("drain stalled behind setup: notice=%v elapsed=%v, %v", notified, time.Since(started), err)
				}
				if late && released.Load() != 1 {
					t.Fatalf("source released %d times", released.Load())
				}
			})
		})
	}
}

func TestWebSocketDrainDetectsDisconnectAtReceiveCapacity(t *testing.T) {
	for _, mode := range []websocket.MessageType{websocket.MessageText, websocket.MessageBinary} {
		for _, negotiated := range []bool{false, true} {
			name := "legacy"
			if negotiated {
				name = "negotiated"
			}
			t.Run(mode.String()+"/"+name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) { testDrainDisconnect(t, mode, negotiated) })
			})
		}
	}
}

func testDrainDisconnect(t *testing.T, mode websocket.MessageType, negotiated bool) {
	rt := testWSRouter()
	rt.bodyLimits = normalizeBodyLimits(BodyLimits{RequestBytes: 4095, ReceiveBytesTotal: 4096})
	entered, release, calls := holdWebSocketCalls(rt)
	defer close(release)
	var ctx context.Context
	var conn *websocket.Conn
	if negotiated {
		ctx, conn = negotiatedWebSocket(t, rt)
	} else {
		ctx, conn = newInMemoryWebSocket(t, rt)
	}
	writeWSFrame(t, ctx, conn, mode, sequenceRequest(mode, "getUser", 3))
	<-entered
	done := make(chan error, 1)
	go func() { done <- rt.ShutdownWebSockets(ctx) }()
	synctest.Wait()
	if negotiated {
		requireWSFrame(t, ctx, conn, websocket.MessageBinary, []byte{BinaryFrameDrain})
	}
	writeWSFrame(t, ctx, conn, mode, sequenceRequest(mode, "getUser", 4))
	synctest.Wait()
	if rt.receiveBytes.Load() != 4096 || calls.Load() != 1 || len(done) != 0 {
		t.Fatal("receive pressure displaced an admitted call")
	}
	conn.CloseNow()
	synctest.Wait()
	select {
	case err := <-done:
		if err != nil || rt.receiveBytes.Load() != 0 || rt.wsCalls.Load() != 0 || rt.wsConnections.Load() != 0 {
			t.Fatalf("disconnect did not release the pending call: %v", err)
		}
	default:
		t.Fatal("disconnect left a handler waiting for the shutdown deadline")
	}
}

func TestWebSocketDrainDiscardPreservesInFlightReply(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := testWSRouter()
		rt.bodyLimits = normalizeBodyLimits(BodyLimits{RequestBytes: 16383, ReceiveBytesTotal: 16384})
		rt.wsLimits.ReadTimeout = time.Second
		entered, release, calls := holdWebSocketCalls(rt)
		ctx, conn := negotiatedWebSocket(t, rt)
		writeWSFrame(t, ctx, conn, websocket.MessageBinary, sequenceRequest(websocket.MessageBinary, "getUser", 3))
		<-entered
		done := make(chan error, 1)
		go func() { done <- rt.ShutdownWebSockets(ctx) }()
		requireWSFrame(t, ctx, conn, websocket.MessageBinary, []byte{BinaryFrameDrain})

		// The second 4 KiB buffer fits but growing it would exceed the shared limit.
		other := rt.newReceiveLease()
		if err := other.acquire(8192); err != nil {
			t.Fatal(err)
		}
		writeWSFrame(t, ctx, conn, websocket.MessageBinary, bytes.Repeat([]byte{'x'}, 8192))
		synctest.Wait()
		if rt.receiveBytes.Load() != 12288 {
			t.Fatal("partial frame retained a buffer reservation")
		}
		other.release()
		// A recovered budget must not resume dispatch on a retiring connection.
		writeWSFrame(t, ctx, conn, websocket.MessageText, sequenceRequest(websocket.MessageText, "getUser", 4))
		writeWSFrame(t, ctx, conn, websocket.MessageBinary, []byte{BinaryFrameDrainAck})
		writeLateWSSubscription(t, ctx, conn, websocket.MessageBinary)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if calls.Load() != 1 || len(done) != 0 || rt.receiveBytes.Load() != 4096 {
			t.Fatal("retired reader dispatched new work or timed out while idle")
		}
		close(release)
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		assertSequenceResponse(t, websocket.MessageBinary, "getUser", 3, data)
		requireServiceRestart(t, ctx, conn)
		if err := <-done; err != nil || rt.receiveBytes.Load() != 0 {
			t.Fatalf("shutdown or receive accounting failed: %v", err)
		}
	})
}

func TestWebSocketDrainDiscardEnforcesReadDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := testWSRouter()
		rt.wsLimits.ReadTimeout = time.Second
		rt.bodyLimits = normalizeBodyLimits(BodyLimits{RequestBytes: 16383, ReceiveBytesTotal: 16384})
		entered, release, _ := holdWebSocketCalls(rt)
		defer close(release)
		ctx, conn := newInMemoryWebSocket(t, rt)
		writeWSFrame(t, ctx, conn, websocket.MessageBinary, sequenceRequest(websocket.MessageBinary, "getUser", 3))
		<-entered
		other := rt.newReceiveLease()
		if err := other.acquire(12288); err != nil {
			t.Fatal(err)
		}
		defer other.release()
		done := make(chan error, 1)
		go func() { done <- rt.ShutdownWebSockets(ctx) }()
		synctest.Wait()
		writeWSFrame(t, ctx, conn, websocket.MessageText, []byte("busy"))
		writer, err := conn.Writer(ctx, websocket.MessageBinary)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(bytes.Repeat([]byte{'x'}, 8192)); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if len(done) != 1 || rt.wsConnections.Load() != 0 || rt.receiveBytes.Load() != 12288 {
			t.Fatal("an incomplete discarded message outlived the frame deadline")
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		_ = writer.Close()
	})
}
