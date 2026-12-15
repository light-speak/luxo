package api

import (
	"bufio"
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"nhooyr.io/websocket"
)

// The WebSocket library serializes CloseNow behind an ongoing close
// handshake. Retain the hijacked socket so the owner's deadline can
// interrupt even a peer that stops reading a 1012 close frame.
type webSocketUpgrade struct {
	http.ResponseWriter
	socket net.Conn
}

func (ws *wsConn) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := ws.ResponseWriter.(http.Hijacker).Hijack()
	if err == nil {
		// Publish the transport at handoff. Accept still has to build the
		// WebSocket before it is safe to drain it or cancel its work.
		ws.socket = conn
		if !ws.router.webSockets.track(ws, webSocketPeer{}) {
			// Hijack already succeeded. Returning an error would make Accept
			// write an HTTP error to a connection no longer owned by HTTP.
			ws.abort()
		}
	}
	return conn, rw, err
}

// Preserve eager header flushing on response writers that provide it.
func (u *webSocketUpgrade) WriteHeaderNow() {
	if eager, ok := u.ResponseWriter.(interface{ WriteHeaderNow() }); ok {
		eager.WriteHeaderNow()
	}
}

func (u *webSocketUpgrade) abort() {
	socket := u.socket
	if secure, ok := socket.(*tls.Conn); ok {
		// No graceful budget remains for a TLS close notification.
		socket = secure.NetConn()
	}
	_ = socket.Close()
}

type webSocketPeer struct {
	cancel     context.CancelFunc // nil between Hijack and completion of Accept
	negotiated bool
	ack        *webSocketDrainAck
}

// Only negotiated peers need this state, and only during shutdown. The
// deadline controls admission even while the timer is waiting for mu.
type webSocketDrainAck struct {
	*time.Timer
	deadline time.Time
}

// net/http stops tracking a connection as soon as it is hijacked. Count an
// upgrade before Accept so a concurrent shutdown also joins late handshakes.
type webSocketRegistry struct {
	mu       sync.Mutex
	peers    map[*wsConn]webSocketPeer
	stopping atomic.Bool
	forced   bool
	drained  chan struct{}
}

// ShutdownWebSockets permanently refuses upgrades and new work. Each connection
// sends 1012 after its accepted unary responses finish. A deadline cancels
// remaining work, including a stalled subscription or close handshake.
func (rt *Router) ShutdownWebSockets(ctx context.Context) error {
	done := rt.stopWebSockets(false)
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		rt.stopWebSockets(true)
		return ctx.Err()
	}
}

func (rt *Router) stopWebSockets(force bool) <-chan struct{} {
	r := &rt.webSockets
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopping.Load() && (!force || r.forced || r.drained == nil) {
		return r.drained
	}
	r.stopping.Store(true)
	r.forced = force
	if rt.wsConnections.Load() == 0 && rt.wsCalls.Load() == 0 {
		return nil
	}
	if r.drained == nil {
		r.drained = make(chan struct{})
	}
	for ws, peer := range r.peers {
		if force {
			if peer.cancel != nil {
				peer.cancel()
			}
			go ws.abort()
		} else if peer.cancel != nil {
			r.beginDrainLocked(ws, peer)
		}
	}
	return r.drained
}

// A negotiated peer stops sending new requests before acknowledging the
// notice. TCP ordering puts all its previously sent calls before that ACK.
// A silent client cannot keep admission open past the acknowledgment budget.
func (r *webSocketRegistry) beginDrainLocked(ws *wsConn, peer webSocketPeer) {
	if ws.preparing != nil {
		ws.preparing()
	}
	if !peer.negotiated {
		ws.restartWhenIdle(peer.cancel)
		return
	}
	// Start the budget before competing for the write lock. A blocked
	// stream writer cannot extend admission for a client that never reads.
	deadline := time.Now().Add(time.Second)
	peer.ack = &webSocketDrainAck{
		Timer:    time.AfterFunc(time.Until(deadline), func() { r.finishNotice(ws) }),
		deadline: deadline,
	}
	r.peers[ws] = peer
	go func() {
		// A bounded, one-byte control frame per negotiated connection cannot
		// consume the last byte reserved for an accepted business response.
		if ws.writeFrame(ws.ctx, websocket.MessageBinary, []byte{BinaryFrameDrain}, ws.router.wsLimits.WriteTimeout) != nil {
			r.finishNotice(ws)
		}
	}()
}

func (r *webSocketRegistry) finishNotice(ws *wsConn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	peer := r.peers[ws]
	if peer.ack == nil || r.forced {
		return
	}
	peer.ack.Stop()
	peer.ack = nil
	r.peers[ws] = peer
	ws.restartWhenIdle(peer.cancel)
}

// Subscription preparation runs on the read path. A blocked prepare must
// release that path for the drain ACK, even with pending unary calls.
func (r *webSocketRegistry) setPreparation(ws *wsConn, cancel context.CancelFunc) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopping.Load() {
		return false
	}
	ws.preparing = cancel
	return true
}

func (r *webSocketRegistry) accepts(ws *wsConn) bool {
	if !r.stopping.Load() {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	ack := r.peers[ws].ack
	return !r.forced && ack != nil && time.Until(ack.deadline) > 0
}

// A negative call count permanently closes admission on this peer. reserveWS
// rejects it even if a frame was read just before the router started shutdown.
const wsRestarting int64 = -1

// The last returning unary call and the shutdown initiator may both observe
// an idle connection. Only one starts the close handshake.
func (ws *wsConn) restartWhenIdle(cancel context.CancelFunc) {
	if !ws.calls.CompareAndSwap(0, wsRestarting) {
		return
	}
	go func() {
		// Serialize the close with a stream frame already being written.
		// The read loop must stay alive to complete the close handshake.
		ws.mu.Lock()
		ws.mu.Unlock()
		_ = ws.conn.Close(websocket.StatusServiceRestart, "service restarting")
		cancel()
	}()
}

func (rt *Router) reserveWebSocket() bool {
	r := &rt.webSockets
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.stopping.Load() && reserveWS(&rt.wsConnections, 1, rt.wsLimits.ConnectionsTotal)
}

func (r *webSocketRegistry) track(ws *wsConn, peer webSocketPeer) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.forced {
		return false
	}
	if r.peers == nil {
		r.peers = make(map[*wsConn]webSocketPeer)
	}
	r.peers[ws] = peer
	if r.stopping.Load() && peer.cancel != nil {
		r.beginDrainLocked(ws, peer)
	}
	return true
}

func (rt *Router) releaseWebSocket(ws *wsConn) {
	r := &rt.webSockets
	r.mu.Lock()
	defer r.mu.Unlock()
	if timer := r.peers[ws].ack; timer != nil {
		timer.Stop()
	}
	delete(r.peers, ws)
	rt.wsConnections.Add(-1)
	rt.finishWebSocketsLocked()
}

func (rt *Router) releaseLocalWSCall(ws *wsConn) {
	if ws.calls.Add(-1) != 0 || !rt.webSockets.stopping.Load() {
		return
	}
	r := &rt.webSockets
	r.mu.Lock()
	defer r.mu.Unlock()
	if peer, ok := r.peers[ws]; ok && !r.forced && peer.ack == nil {
		ws.restartWhenIdle(peer.cancel)
	}
	rt.finishWebSocketsLocked()
}

func (rt *Router) finishWebSocketsLocked() {
	r := &rt.webSockets
	if r.drained != nil && rt.wsConnections.Load() == 0 && rt.wsCalls.Load() == 0 {
		close(r.drained)
		r.drained = nil
	}
}
