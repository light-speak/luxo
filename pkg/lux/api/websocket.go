package api

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/errors"
	"github.com/light-speak/luxo/pkg/lux/jsonutil"
	"golang.org/x/net/http/httpguts"
	"nhooyr.io/websocket"
)

// wsConn wraps a WebSocket connection with write serialization.
// WebSocket spec: concurrent writes are not safe, so we serialize with a mutex.
// Reads are single-goroutine (the read loop), no lock needed.
type wsConn struct {
	writeDeadline wsWriteDeadline
	webSocketUpgrade
	workers        sync.WaitGroup     // producers and releases can outlive the read loop
	preparing      context.CancelFunc // guarded by webSocketRegistry.mu
	router         *Router            // shares the registry, immutable limits and global write counter
	calls          atomic.Int64
	writeBytes     atomic.Int64
	conn           *websocket.Conn
	ctx            context.Context   // connection lifetime, never a subscription's context
	auth           *wsAuthentication // optional authenticated lifetime, separate from transport I/O
	acceptLanguage string
	clientKey      string
	mu             sync.Mutex // serialize writes
}

func (c *wsConn) writeText(ctx context.Context, data []byte) error {
	return c.write(ctx, websocket.MessageText, data)
}

func (c *wsConn) writeBinary(ctx context.Context, data []byte) error {
	return c.write(ctx, websocket.MessageBinary, data)
}

func (c *wsConn) write(ctx context.Context, kind websocket.MessageType, data []byte) error {
	return c.writeMessage(ctx, kind, data, false)
}

// A late ServiceRestart rejection is best effort. The closing handshake
// will also signal restart; never evict an accepted response to send it.
func (c *wsConn) writeMessage(ctx context.Context, kind websocket.MessageType, data []byte, rejection bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := c.operationError(); err != nil {
		return err
	}
	var limits *WebSocketLimits
	if c.router != nil {
		if maxBytes := c.router.bodyLimits.ResponseBytes; maxBytes > 0 && len(data) > maxBytes {
			if !rejection {
				_ = c.conn.Close(websocket.StatusMessageTooBig, "response exceeds configured size limit")
			}
			return errWSWriteCapacity
		}
		limits = &c.router.wsLimits
	} else {
		limits = new(normalizeWSLimits(WebSocketLimits{}))
	}
	if rejection {
		// The read loop has returned any permit for the rejected call and
		// cannot admit another while writing. A timed-out rejection closes
		// the socket, so even a reply that is not ready yet takes priority.
		const maxRejectionBytes = 1024
		limit := min(maxRejectionBytes, limits.WriteBytesPerConnection, limits.WriteBytesTotal)
		if c.calls.Load() > 0 || int64(len(data)) > limit || !c.mu.TryLock() {
			return errWSWriteCapacity
		}
		// A stream writer may have reserved its frame before taking the lock.
		if c.writeBytes.Load() != 0 {
			c.mu.Unlock()
			return errWSWriteCapacity
		}
		return c.writeLocked(ctx, kind, data, time.Now().Add(limits.WriteTimeout))
	}
	if !c.reserveWrite(int64(len(data)), *limits) {
		c.conn.CloseNow()
		return errWSWriteCapacity
	}
	defer c.releaseWrite(int64(len(data)))
	return c.writeFrame(ctx, kind, data, limits.WriteTimeout)
}

// Serialize the one drain notice with application writes. Both paths observe
// the same connection lifetime, token expiry, shutdown gate and write deadline.
func (c *wsConn) writeFrame(ctx context.Context, kind websocket.MessageType, data []byte, timeout time.Duration) error {
	return c.writeLocked(ctx, kind, data, c.lockWrite(ctx, timeout))
}

// writeLocked owns the write lock until the frame completes or is discarded.
func (c *wsConn) writeLocked(ctx context.Context, kind websocket.MessageType, data []byte, deadline time.Time) error {
	defer c.mu.Unlock()
	// A queued message can be discarded. Once writing starts, the entire frame
	// must finish: cancelling websocket.Write closes the shared connection.
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		if err := c.operationError(); err != nil {
			return err
		}
		if c.calls.Load() == wsRestarting {
			return context.Canceled
		}
		if time.Until(deadline) <= 0 {
			c.conn.CloseNow()
			return context.DeadlineExceeded
		}
		writeCtx := c.writeDeadline.arm(c.ctx, deadline)
		defer c.writeDeadline.disarm()
		return c.conn.Write(writeCtx, kind, data)
	}
}

// IsWebSocketUpgrade checks the HTTP upgrade tokens using ASCII case folding.
// The WebSocket handshake still validates the method, key, version, and origin.
func IsWebSocketUpgrade(r *http.Request) bool {
	const websocketToken = "websocket"
	upgrade := r.Header["Upgrade"]
	if len(upgrade) == 0 {
		return false
	}
	// A shorter single value cannot contain the token. At exactly its length,
	// a match consists only of ASCII letters with no whitespace or separators.
	if len(upgrade) == 1 && len(upgrade[0]) <= len(websocketToken) {
		value := upgrade[0]
		if len(value) < len(websocketToken) || (value != websocketToken && !strings.EqualFold(value, websocketToken)) {
			return false
		}
	} else if !httpguts.HeaderValuesContainsToken(upgrade, websocketToken) {
		return false
	}
	connection := r.Header["Connection"]
	// A comma boundary makes the final Upgrade token complete.
	return len(connection) == 1 && (connection[0] == "Upgrade" || strings.HasSuffix(connection[0], ", Upgrade")) ||
		httpguts.HeaderValuesContainsToken(connection, "upgrade")
}

// handleWebSocket upgrades the HTTP connection to WebSocket and runs the message loop.
// Reuses the same Router handlers as HTTP — zero code duplication.
//
// Wire format:
//
//	JSON (text frame):
//	  Request:  {"$id": 1, "$api": "getUser", "id": 42}
//	  Response: {"$id": 1, "data": {...}} or {"$id": 1, "error": "...", "code": 404, ...}
//
//	Binary (binary frame):
//	  Call:      [0x01][seq varint][API ID varint][FieldMask len][mask][Params...][0x00]
//	  Success:   [0x02][seq varint][payload]
//	  Error:     [0x03][seq varint][Binary Error Envelope]
//	  Subscribe: [0x10][subscription UInt64][API ID][FieldMask len][mask][Params...][0x00]
//	  Unsub:     [0x11][subscription UInt64]
//	  Stream:    [0x12][subscription UInt64][payload]
//	  Sub OK:    [0x13][subscription UInt64]
//	  Sub Error: [0x14][subscription UInt64][Binary Error Envelope]
//	  Drain:     [0x20] (negotiated only, including JSON connections)
//	  Drain ACK: [0x21]
func (rt *Router) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	policy, err := rt.configuredOriginPolicy()
	if err != nil {
		http.Error(w, "invalid origin configuration", http.StatusInternalServerError)
		return
	}
	if _, allowed := policy.Match(r); !allowed {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	if !rt.reserveWebSocket() {
		http.Error(w, "WebSocket connections unavailable", http.StatusServiceUnavailable)
		return
	}
	ws := &wsConn{
		acceptLanguage: r.Header.Get("Accept-Language"),
		clientKey:      directClientKey(r.RemoteAddr),
		router:         rt,
	}
	defer rt.releaseWebSocket(ws)
	if _, ok := w.(http.Hijacker); ok {
		ws.ResponseWriter = w
		w = ws
	}
	// The shared policy above validates full origins, including missing/null.
	// Disable the library's host-only check and implicit same-host exemption.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	ws.ResponseWriter = nil
	if err != nil {
		return
	}
	conn.SetReadLimit(int64(rt.bodyLimits.RequestBytes))
	defer ws.workers.Wait()
	defer conn.Close(websocket.StatusNormalClosure, "")

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	authCtx, auth := webSocketAuthContext(ctx, conn)
	if auth != nil {
		defer auth.release(conn)
	}
	ws.conn, ws.ctx, ws.auth = conn, ctx, auth
	peer := webSocketPeer{cancel: cancel, negotiated: webSocketDrainRequested(r.URL.RawQuery)}
	if !rt.webSockets.track(ws, peer) {
		_ = conn.CloseNow()
		return
	}
	defer ws.writeDeadline.close()
	rt.readWebSocket(authCtx, ws, peer.negotiated)
}

func (rt *Router) readWebSocket(authCtx context.Context, ws *wsConn, negotiated bool) {
	ctx, conn := ws.ctx, ws.conn
	// Track this connection's stream subscriptions for cleanup on disconnect
	connSubs := connectionSubscriptions{managedWS: true}
	defer connSubs.close(rt.Streams)
	var readDeadline wsWriteDeadline
	defer readDeadline.close()
	readCtx := readDeadline.context(ctx)

	for {
		msgType, reader, err := conn.Reader(readCtx)
		if err != nil {
			return
		}
		lease := rt.newReceiveLease()
		readDeadline.arm(ctx, time.Now().Add(rt.wsLimits.ReadTimeout))
		data, err := rt.readWSFrame(reader, msgType, negotiated, &lease)
		if err != nil {
			lease.release()
			if stderrors.Is(err, errReceiveCapacity) {
				if rt.webSockets.stopping.Load() {
					rt.webSockets.finishNotice(ws)
					rt.discardRetiringMessages(ws, reader, readCtx, &readDeadline)
				} else {
					readDeadline.disarm()
					conn.Close(websocket.StatusTryAgainLater, "receive capacity reached")
				}
			}
			return
		}
		readDeadline.disarm()
		if authCtx.Err() != nil {
			lease.release()
			return
		}
		if !rt.handleWSMessage(authCtx, ws, msgType, data, &connSubs, lease) {
			return
		}
	}
}

// A hijacked request observes peer disconnects through reads. Finish the
// partially consumed message under its original deadline, then keep serving
// transport control frames without allocating or dispatching more requests.
func (rt *Router) discardRetiringMessages(ws *wsConn, reader io.Reader, ctx context.Context, deadline *wsWriteDeadline) {
	scratch := make([]byte, min(256, rt.bodyLimits.RequestBytes))
	for {
		var err error
		for err == nil {
			_, err = reader.Read(scratch)
		}
		if err != io.EOF {
			return
		}
		deadline.disarm()
		_, reader, err = ws.conn.Reader(ctx)
		if err != nil {
			return
		}
		deadline.arm(ws.ctx, time.Now().Add(rt.wsLimits.ReadTimeout))
	}
}

func (rt *Router) readWSFrame(reader io.Reader, kind websocket.MessageType, negotiated bool, lease *receiveLease) ([]byte, error) {
	data, err := readBodyBufferBudget(reader, nil, rt.bodyLimits.RequestBytes, lease)
	if err != errReceiveCapacity || len(data) != 0 || !negotiated || kind != websocket.MessageBinary || !rt.webSockets.stopping.Load() {
		return data, err
	}
	// A pending call may hold the entire receive budget. Only probe an
	// untouched message for a single-byte ACK. The extra byte detects a
	// longer message even when its first fragment contains just the ACK.
	ack, readErr := readBodyBufferBudget(reader, nil, 1, nil)
	if readErr != nil || len(ack) != 1 || ack[0] != BinaryFrameDrainAck {
		return nil, errReceiveCapacity
	}
	return ack, nil
}

// Ownership follows unary dispatch; synchronous subscription preparation finishes
// before releasing the raw buffer's reservation. Buffers are not pooled.
func (rt *Router) handleWSMessage(ctx context.Context, ws *wsConn, kind websocket.MessageType, data []byte, subs *connectionSubscriptions, lease receiveLease) bool {
	if kind == websocket.MessageText {
		if rt.binaryOnly {
			lease.release()
			ws.conn.Close(websocket.StatusUnsupportedData, "Luxo Binary transport required")
			return false
		}
		return rt.handleWSTextOwned(ctx, ws, data, subs, lease)
	}
	if len(data) > 0 && data[0] == BinaryFrameCallRequest {
		rt.dispatchWSBinaryOwned(ctx, ws, data, lease)
		return true
	}
	defer lease.release()
	if len(data) == 0 {
		return true
	}
	switch data[0] {
	case 0x04, 0x05, 0x06, 0x07, 0x08:
		ws.conn.Close(websocket.StatusProtocolError, "retired stream protocol")
		return false
	case BinaryFrameDrainAck:
		if len(data) == 1 && rt.webSockets.stopping.Load() {
			rt.webSockets.finishNotice(ws)
		}
	case BinaryFrameSubscribe, BinaryFrameUnsubscribe:
		rt.handleWSStreamBinary(ctx, ws, data, subs)
	}
	return true
}

// Validate the complete message, not individual fragments. RFC 6455 §8.1.
// Classify only decoded top-level names, including escaped control keys.
func (rt *Router) handleWSText(ctx context.Context, ws *wsConn, data []byte, connSubs *connectionSubscriptions) bool {
	return rt.handleWSTextOwned(ctx, ws, data, connSubs, receiveLease{})
}

func (rt *Router) handleWSTextOwned(ctx context.Context, ws *wsConn, data []byte, connSubs *connectionSubscriptions, lease receiveLease) bool {
	raw, err := jsonutil.ParseObject(data)
	if err != nil {
		lease.release()
		if invalidJSONUnicode(data, err) {
			ws.conn.Close(websocket.StatusInvalidFramePayloadData, "invalid JSON Unicode")
			return false
		}
		return true // Preserve the existing malformed-JSON drop policy.
	}
	if isStreamRequest(raw) {
		defer lease.release()
		rt.handleWSStreamJSON(ctx, ws, raw, connSubs)
	} else {
		rt.dispatchWSJSONOwned(ctx, ws, raw, lease)
	}
	return true
}

func isStreamRequest(raw map[string]json.RawMessage) bool {
	_, sub := raw["$sub"]
	_, unsub := raw["$unsub"]
	return sub || unsub
}

func invalidJSONUnicode(data []byte, err error) bool {
	if !utf8.Valid(data) {
		return true
	}
	// Only the failure path distinguishes invalid escapes from ordinary syntax
	// errors. No second scan is added to successful messages. The strict parser
	// already allows duplicates, so a v1-valid syntactic failure is Unicode.
	_, syntax := stderrors.AsType[*jsontext.SyntacticError](err)
	return syntax && json.Valid(data)
}

// handleWSStreamJSON handles JSON $sub/$unsub messages.
func (rt *Router) handleWSStreamJSON(ctx context.Context, ws *wsConn, raw map[string]json.RawMessage, connSubs *connectionSubscriptions) {
	// Subscribe: {"$id": 1, "$sub": "watchDanmaku", "roomId": 123}
	if _, ok := raw["$sub"]; ok {
		id, valid := parseWSJSONSequence(raw["$id"])
		if !valid {
			return // No trustworthy subscription ID; do not dispatch or reply.
		}
		if !connSubs.reserve(id) {
			rt.writeWSJSONSubscriptionError(ctx, ws, id, errors.New("Conflict", http.StatusConflict, "subscription IDs must increase and cannot be reused"))
			return
		}
		if _, ambiguous := raw["$unsub"]; ambiguous {
			rt.writeWSJSONSubscriptionError(ctx, ws, id, errors.New("BadRequest", http.StatusBadRequest, "subscription cannot also unsubscribe"))
			return
		}
		req, params, err := rt.prepareWSJSONSubscription(raw)
		if err != nil {
			rt.writeWSJSONSubscriptionError(ctx, ws, id, errors.New("BadRequest", http.StatusBadRequest, err.Error()))
			return
		}
		rt.startWSSubscription(ctx, ws, connSubs, id, req, params, false)
		return
	}

	// Unsubscribe: {"$unsub": 1}; API names never identify an existing instance.
	if unsubRaw, ok := raw["$unsub"]; ok && len(raw) == 1 {
		if id, valid := parseWSJSONSequence(unsubRaw); valid {
			rt.unsubscribeWS(connSubs, id)
		}
	}
}

func (rt *Router) prepareWSJSONSubscription(raw map[string]json.RawMessage) (*Request, map[string]any, error) {
	req, params, err := rt.parseJSONSubscription(raw)
	if err != nil {
		return nil, nil, err
	}
	if !rt.isStreamAPI(req.API) {
		return nil, nil, fmt.Errorf("%s is not a stream API", req.API)
	}
	return req, params, nil
}

func (rt *Router) parseJSONSubscription(raw map[string]json.RawMessage) (*Request, map[string]any, error) {
	requestRaw := make(map[string]json.RawMessage, len(raw))
	for key, value := range raw {
		if key != "$sub" && key != "$unsub" {
			requestRaw[key] = value
		}
	}
	requestRaw["$api"] = raw["$sub"]
	req, err := parseRawRequest(requestRaw)
	if err != nil {
		return nil, nil, err
	}
	if rt.streamHandlers[req.API].preparesInputs() {
		if err := rt.prepareCallRequest(req, false, true); err != nil {
			return nil, nil, err
		}
		return req, nil, nil
	}
	if err := rt.prepareRequest(req, false); err != nil {
		return nil, nil, err
	}
	if rt.streamHandlers[req.API].forwards() {
		return req, nil, nil
	}
	canonical, err := rt.Registry.ParseBinaryRequest(req.BinaryRequest())
	if err != nil {
		return nil, nil, err
	}
	return canonical, binaryStreamParams(canonical), nil
}

// handleWSStreamBinary handles binary stream subscribe/unsubscribe.
func (rt *Router) handleWSStreamBinary(ctx context.Context, ws *wsConn, data []byte, connSubs *connectionSubscriptions) {
	if len(data) < 2 {
		return
	}

	frameType := data[0]
	off := 1

	id, n := codec.ReadVarint(data, off)
	if n <= 0 {
		return
	}
	off += n

	if frameType == BinaryFrameUnsubscribe {
		if off != len(data) {
			return
		}
		rt.unsubscribeWS(connSubs, id)
		return
	}
	if !connSubs.reserve(id) {
		rt.writeWSBinarySubscriptionError(ctx, ws, id, errors.New("Conflict", http.StatusConflict, "subscription IDs must increase and cannot be reused"))
		return
	}
	apiID, size := codec.ReadVarint(data, off)
	if size <= 0 {
		rt.writeWSBinarySubscriptionError(ctx, ws, id, errors.New("BadRequest", http.StatusBadRequest, "invalid API ID"))
		return
	}
	apiName, ok := rt.Registry.NameByID(int(apiID))
	if !ok || uint64(int(apiID)) != apiID || int(apiID) < 0 {
		rt.writeWSBinarySubscriptionError(ctx, ws, id, errors.NotFound.WithData(errors.ResourceError{Resource: fmt.Sprintf("API %d", apiID)}))
		return
	}
	if !rt.isStreamAPI(apiName) {
		rt.writeWSBinarySubscriptionError(ctx, ws, id, errors.New("BadRequest", http.StatusBadRequest, apiName+" is not a stream API"))
		return
	}

	// Subscribe body is identical to the canonical HTTP binary request body.
	req := GetRequest()
	defer PutRequest(req)
	if err := rt.Registry.ParseBinaryRequestInto(data[off:], req); err != nil {
		rt.writeWSBinarySubscriptionError(ctx, ws, id, errors.New("BadRequest", http.StatusBadRequest, err.Error()))
		return
	}
	if err := rt.validatePublicSelection(req, true); err != nil {
		rt.writeWSBinarySubscriptionError(ctx, ws, id, errors.New("BadRequest", http.StatusBadRequest, err.Error()))
		return
	}
	rt.startWSSubscription(ctx, ws, connSubs, id, req, rt.streamInputValues(req), true)
}

func (rt *Router) startWSSubscription(ctx context.Context, ws *wsConn, connSubs *connectionSubscriptions, id uint64, req *Request, params map[string]any, binary bool) {
	apiName := req.API
	subCtx, cancel := context.WithCancel(ctx)
	if !rt.webSockets.setPreparation(ws, cancel) {
		cancel()
		rt.rejectSubscription(ctx, ws, id, binary, errServiceRestart)
		return
	}
	req.ClientKey = ws.clientKey
	prepared, identity, err := rt.prepareStreamHandlerMode(subCtx, req, connSubs.managedWS)
	if !rt.webSockets.setPreparation(ws, nil) {
		if prepared.release != nil {
			releaseStreamSource(prepared.release)
		}
		err = errServiceRestart
	}
	if err != nil {
		cancel()
		rt.rejectSubscription(ctx, ws, id, binary, err)
		return
	}
	if prepared.directClose {
		// A managed TCP source disarms its cancellation hook before
		// closing. Do not cancel its parent when stopping the producer.
		prepared.releaseAfterClose(cancel)
		subCtx, cancel = context.WithCancel(ctx)
	}
	sub, writerCtx := rt.Streams.subscribePreparedWriter(ctx, apiName, params, identity, preparedStreamFieldMask(req, prepared), binary, prepared, cancel)
	if sub == nil {
		if prepared.release != nil {
			releaseStreamSource(prepared.release)
		}
		err := errors.New("Unavailable", http.StatusServiceUnavailable, apiName+" subscriber limit reached")
		rt.rejectSubscription(ctx, ws, id, binary, err)
		return
	}
	if !prepared.valid() {
		sub.Params.binary = append([]byte(nil), req.BinaryParams()...)
	}
	connSubs.add(id, apiName, sub)
	if binary {
		err = rt.writeWSBinarySubscriptionSuccess(ctx, ws, id)
	} else {
		err = rt.writeWSJSONSubscriptionSuccess(ctx, ws, id)
	}
	if err != nil {
		rt.Streams.unsubscribeWebSocket(apiName, sub, cancelWebSocketSubscription)
		connSubs.remove(id, sub)
		sub.waitRelease()
		return
	}
	ws.workers.Add(1)
	go func() {
		defer ws.workers.Done()
		rt.writeSubscription(writerCtx, ws, apiName, id, sub, connSubs)
		// A slow-subscriber cleanup can own the application release.
		// Managed TCP teardown already joins its owner on disconnect.
		if !sub.directClose {
			sub.waitRelease()
		}
	}()
	rt.startNativeStreamHandler(subCtx, apiName, sub, prepared.run, &ws.workers)
}

func (rt *Router) rejectSubscription(ctx context.Context, ws *wsConn, id uint64, binary bool, err error) {
	if binary {
		rt.writeWSBinarySubscriptionError(ctx, ws, id, err)
	} else {
		rt.writeWSJSONSubscriptionError(ctx, ws, id, err)
	}
}

func (rt *Router) unsubscribeWS(connSubs *connectionSubscriptions, id uint64) {
	if item, ok := connSubs.take(id); ok {
		rt.Streams.unsubscribeWebSocket(item.apiName, item.sub, cancelWebSocketSubscription)
	}
}

func (rt *Router) writeSubscription(ctx context.Context, ws *wsConn, apiName string, id uint64, sub *StreamSub, connSubs *connectionSubscriptions) {
	defer connSubs.remove(id, sub)
	defer rt.Streams.unsubscribeWebSocket(apiName, sub, cancelWebSocketWriter)
	var err error
	if sub.Binary {
		err = WritePumpBinary(ctx, ws, id, sub)
	} else {
		err = WritePumpJSON(ctx, ws, id, sub)
	}
	if err == nil && ctx.Err() == nil {
		// Receiving the closed channel publishes the immutable terminal result.
		// Only this writer sends it, after all accepted data, at most once.
		rt.writeWSStreamEnd(ctx, ws, id, sub.Binary, sub.result)
	}
}

// subscribeWS gives the producer and writer sibling lifetimes. Finishing the
// producer cancels its work immediately without interrupting accepted writes.
// Explicit unsubscribe, slow-consumer removal and disconnect still abort both.
func (h *StreamHub) subscribeWS(ctx context.Context, apiName string, params map[string]any, identity any, mask []byte, binary bool) (*StreamSub, context.Context, context.Context) {
	return h.subscribePreparedWS(ctx, apiName, params, identity, mask, binary, preparedStream{})
}

func (h *StreamHub) subscribePreparedWS(ctx context.Context, apiName string, params map[string]any, identity any, mask []byte, binary bool, prepared preparedStream) (*StreamSub, context.Context, context.Context) {
	producer, cancelProducer := context.WithCancel(ctx)
	sub, writer := h.subscribePreparedWriter(ctx, apiName, params, identity, mask, binary, prepared, cancelProducer)
	return sub, producer, writer
}

func (h *StreamHub) subscribePreparedWriter(ctx context.Context, apiName string, params map[string]any, identity any, mask []byte, binary bool, prepared preparedStream, cancelProducer context.CancelFunc) (*StreamSub, context.Context) {
	writer, cancelWriter := context.WithCancel(ctx)
	sub := h.subscribePreparedMode(apiName, params, identity, mask, binary, cancelProducer, cancelWriter, prepared)
	if sub == nil {
		cancelProducer()
		cancelWriter()
	}
	return sub, writer
}

// IdentityExtractor extracts identity from context.
// Set by luvia package at init to avoid circular imports.
var IdentityExtractor func(ctx context.Context) any

func identityFromCtx(ctx context.Context) any {
	if IdentityExtractor != nil {
		return IdentityExtractor(ctx)
	}
	return nil
}

func (rt *Router) identityFromCtx(ctx context.Context) any {
	if rt.IdentityExtractor != nil {
		return rt.IdentityExtractor(ctx)
	}
	return identityFromCtx(ctx)
}

// handleWSJSON processes a JSON WebSocket message.
func (rt *Router) handleWSJSON(ctx context.Context, ws *wsConn, raw map[string]json.RawMessage) {
	id, valid := parseWSJSONSequence(raw["$id"])
	if !valid {
		return
	}
	call := wsUnaryCall{router: rt, ws: ws, ctx: ctx, id: id}
	defer call.finish()
	call.handleJSON(raw)
	call.returned = true
}

// parseWSJSONSequence preserves the binary uint64 domain without a float or signed intermediate.
// Parse the integer token directly; this adds no reflection or JSON serialization pass.
func parseWSJSONSequence(raw []byte) (uint64, bool) {
	if len(raw) == 0 || raw[0] < '0' || raw[0] > '9' || (len(raw) > 1 && raw[0] == '0') {
		return 0, false
	}
	id, err := strconv.ParseUint(string(raw), 10, 64)
	return id, err == nil
}

// handleWSBinary processes a binary WebSocket message.
// WS binary format: [frame type][seq varint][binary request body (same as HTTP binary)]
// Reuses ParseBinaryRequest for the actual parsing.
func (rt *Router) handleWSBinary(ctx context.Context, ws *wsConn, data []byte) {
	if len(data) < 3 || data[0] != BinaryFrameCallRequest {
		return
	}
	id, n := codec.ReadVarint(data, 1)
	if n <= 0 {
		return
	}
	call := wsUnaryCall{router: rt, ws: ws, ctx: ctx, id: id, binary: true}
	defer call.finish()
	call.handleBinary(data[1+n:])
	call.returned = true
}

// writeWSJSONError sends a JSON error frame.
func (rt *Router) writeWSJSONError(ctx context.Context, ws *wsConn, seqID uint64, err error) {
	buf := GetBuf()
	appendWSJSONError(buf, seqID, rt.buildWireError(ctx, ws.acceptLanguage, err))
	ws.writeMessage(ctx, websocket.MessageText, buf.B, err == errServiceRestart)
	PutBuf(buf)
}

func appendWSJSONError(buf *ResponseBuf, seqID uint64, err wireError) {
	buf.AppendString(`{"$id":`)
	buf.B = strconv.AppendUint(buf.B, seqID, 10)
	buf.AppendByte(',')
	appendWireErrorFields(buf, err, false)
	buf.AppendByte('}')
}

// writeWSBinaryError sends [0x03][seq varint][canonical binary error envelope].
func (rt *Router) writeWSBinaryError(ctx context.Context, ws *wsConn, seq uint64, err error) {
	buf := GetBuf()
	appendWSBinaryCallError(buf, seq, rt.buildWireError(ctx, ws.acceptLanguage, err))
	ws.writeMessage(ctx, websocket.MessageBinary, buf.B, err == errServiceRestart)
	PutBuf(buf)
}

func (rt *Router) writeWSJSONSubscriptionSuccess(ctx context.Context, ws *wsConn, id uint64) error {
	return rt.writeWSJSONStreamResult(ctx, ws, id, false, nil)
}

func (rt *Router) writeWSJSONSubscriptionError(ctx context.Context, ws *wsConn, id uint64, err error) error {
	return rt.writeWSJSONStreamResult(ctx, ws, id, false, err)
}

func (rt *Router) writeWSJSONStreamResult(ctx context.Context, ws *wsConn, id uint64, terminal bool, err error) error {
	buf := GetBuf()
	defer PutBuf(buf)
	if terminal {
		buf.AppendString(`{"$end":`)
	} else {
		buf.AppendString(`{"$sub":`)
	}
	buf.B = strconv.AppendUint(buf.B, id, 10)
	buf.AppendByte(',')
	if err == nil {
		buf.AppendString(`"ok":true`)
	} else {
		appendWireErrorFields(buf, rt.buildWireError(ctx, ws.acceptLanguage, err), false)
	}
	buf.AppendByte('}')
	return ws.writeMessage(ctx, websocket.MessageText, buf.B, !terminal && err == errServiceRestart)
}

func (rt *Router) writeWSBinarySubscriptionSuccess(ctx context.Context, ws *wsConn, id uint64) error {
	return rt.writeWSBinaryStreamResult(ctx, ws, id, BinaryFrameSubscribeSuccess, nil)
}

func (rt *Router) writeWSBinarySubscriptionError(ctx context.Context, ws *wsConn, id uint64, err error) error {
	return rt.writeWSBinaryStreamResult(ctx, ws, id, BinaryFrameSubscribeError, err)
}

func (rt *Router) writeWSBinaryStreamResult(ctx context.Context, ws *wsConn, id uint64, frame byte, err error) error {
	buf := GetBuf()
	defer PutBuf(buf)
	buf.B = append(buf.B, frame)
	buf.B = codec.AppendVarint(buf.B, id)
	if err != nil {
		appendWireErrorFields(buf, rt.buildWireError(ctx, ws.acceptLanguage, err), true)
	}
	return ws.writeMessage(ctx, websocket.MessageBinary, buf.B, frame == BinaryFrameSubscribeError && err == errServiceRestart)
}

func (rt *Router) writeWSStreamEnd(ctx context.Context, ws *wsConn, id uint64, binary bool, err error) error {
	if !binary {
		return rt.writeWSJSONStreamResult(ctx, ws, id, true, err)
	}
	frame := BinaryFrameStreamComplete
	if err != nil {
		frame = BinaryFrameStreamError
	}
	return rt.writeWSBinaryStreamResult(ctx, ws, id, frame, err)
}

// Read only the negotiated flag. URL.Query allocates a map even without a
// query and silently drops malformed entries, including duplicate flags.
func webSocketDrainRequested(query string) bool {
	found := false
	for field := range strings.SplitSeq(query, "&") {
		key, value, _ := strings.Cut(field, "=")
		name, err := url.QueryUnescape(key)
		if err != nil || name != "luxo_drain" {
			continue
		}
		flag, err := url.QueryUnescape(value)
		if found || err != nil || flag != "1" {
			return false
		}
		found = true
	}
	return found
}
