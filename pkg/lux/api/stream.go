package api

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/light-speak/luxo/pkg/lux/codec"
	luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
)

// StreamHub manages all WebSocket stream subscriptions.
// Central dispatch: event triggers → iterate subs → matcher → push chan.
// Thread-safe for concurrent subscribe/unsubscribe/dispatch.
type StreamHub struct {
	mu   sync.RWMutex
	subs map[string][]*StreamSub // apiName → subscribers
}

// StreamSub represents one client's subscription to a @stream API.
type StreamSub struct {
	Ch           chan []byte        // encoded data ready to write to WS
	Params       *StreamParams      // subscription parameters (roomId, etc.)
	Identity     any                // authenticated user (nil if no @auth)
	FieldMask    []byte             // which fields the client wants
	Binary       bool               // negotiated Luxo binary mode
	directClose  bool               // immutable RPC close mode for connection teardown
	closed       bool               // protected by sendMu
	connHasClaim bool               // the disconnect owns the release, protected by hub.mu
	cancel       context.CancelFunc // cancel this sub's producer
	cancelWriter context.CancelFunc // optional WS writer; independent of completion
	sendMu       sync.RWMutex       // producer registration and Send vs. hub-owned channel close
	releaseMu    sync.Mutex         // held only while a claimed source release is pending
	result       error              // terminal result, protected by sendMu
	onClose      func()             // typed event detachment, called under hub.mu
	release      func()             // remote resource release, called outside hub.mu
}

// StreamParams holds subscription parameters from the client.
type StreamParams struct {
	values map[string]any
	binary []byte
}

// Int returns an int parameter.
func (p *StreamParams) Int(name string) int64 {
	value, _ := p.LookupInt(name)
	return value
}

// LookupInt returns an integer parameter and whether its wire value is valid.
func (p *StreamParams) LookupInt(name string) (int64, bool) {
	if p == nil || p.values == nil {
		return 0, false
	}
	switch v := p.values[name].(type) {
	case int64:
		return v, true
	case int:
		return int64(v), true
	case float64:
		converted := int64(v)
		return converted, float64(converted) == v
	}
	return 0, false
}

// String returns a string parameter.
func (p *StreamParams) String(name string) string {
	value, _ := p.LookupString(name)
	return value
}

// LookupString returns a string parameter and whether it exists with the expected type.
func (p *StreamParams) LookupString(name string) (string, bool) {
	if p == nil || p.values == nil {
		return "", false
	}
	if v, ok := p.values[name].(string); ok {
		return v, true
	}
	return "", false
}

// Float returns a floating-point parameter.
func (p *StreamParams) Float(name string) float64 {
	value, _ := p.LookupFloat(name)
	return value
}

// LookupFloat returns a floating-point parameter and whether its wire value is valid.
func (p *StreamParams) LookupFloat(name string) (float64, bool) {
	if p == nil || p.values == nil {
		return 0, false
	}
	switch v := p.values[name].(type) {
	case float64:
		if !codec.IsFiniteFloat(v) {
			return 0, false
		}
		return v, true
	case int64:
		return float64(v), true
	case int:
		return float64(v), true
	}
	return 0, false
}

// Boolean returns a boolean parameter.
func (p *StreamParams) Boolean(name string) bool {
	value, _ := p.LookupBoolean(name)
	return value
}

// LookupBoolean returns a boolean parameter and whether it exists with the expected type.
func (p *StreamParams) LookupBoolean(name string) (bool, bool) {
	if p == nil || p.values == nil {
		return false, false
	}
	value, ok := p.values[name].(bool)
	return value, ok
}

// Duration returns a duration parameter as canonical nanoseconds.
func (p *StreamParams) Duration(name string) int64 {
	value, _ := p.LookupDuration(name)
	return value
}

// LookupDuration returns canonical duration nanoseconds and whether the value is valid.
func (p *StreamParams) LookupDuration(name string) (int64, bool) {
	if p == nil || p.values == nil {
		return 0, false
	}
	switch value := p.values[name].(type) {
	case time.Duration:
		return int64(value), true
	case string:
		parsed, err := time.ParseDuration(value)
		return int64(parsed), err == nil
	default:
		return p.LookupInt(name)
	}
}

// UUID returns a UUID parameter in its allocation-free 16-byte wire form.
func (p *StreamParams) UUID(name string) [16]byte {
	value, _ := p.LookupUUID(name)
	return value
}

// LookupUUID returns a UUID parameter and whether the value is valid.
func (p *StreamParams) LookupUUID(name string) ([16]byte, bool) {
	if p == nil || p.values == nil {
		return [16]byte{}, false
	}
	switch value := p.values[name].(type) {
	case uuid.UUID:
		return [16]byte(value), true
	case [16]byte:
		return value, true
	case string:
		parsed, err := uuid.Parse(value)
		return [16]byte(parsed), err == nil
	default:
		return [16]byte{}, false
	}
}

// Get returns a raw parameter value.
func (p *StreamParams) Get(name string) any {
	if p == nil || p.values == nil {
		return nil
	}
	return p.values[name]
}

// StreamMatcher decides whether to push data to a subscriber.
// Return true to push, false to skip.
type StreamMatcher func(data []byte, params *StreamParams, identity any) bool

// StreamSubscriberMatcher matches already-decoded event data against one subscriber.
// Generated Luxo matchers use this path so event fields are not decoded per subscriber.
type StreamSubscriberMatcher func(params *StreamParams, identity any) bool

// Stream is passed to @native @stream handlers without event source.
// The handler calls Send() to push data to the client.
type Stream struct {
	sub *StreamSub
	ctx context.Context
}

// TypedStream encodes generated @stream @native return values according to the
// subscriber's field selection and negotiated transport mode.
type TypedStream[T any] struct {
	stream *Stream
	encode func(value T, fieldMask []byte, binary bool) ([]byte, error)
}

// NewTypedStream binds a generated typed encoder to a raw stream transport.
func NewTypedStream[T any](stream *Stream, encode func(value T, fieldMask []byte, binary bool) ([]byte, error)) *TypedStream[T] {
	return &TypedStream[T]{stream: stream, encode: encode}
}

// Send encodes and pushes one typed stream value.
func (s *TypedStream[T]) Send(value T) error {
	data, err := s.encode(value, s.stream.sub.FieldMask, s.stream.sub.Binary)
	if err != nil {
		return err
	}
	return s.stream.Send(data)
}

// SendWait encodes one value and waits at most five seconds for a free
// queue slot. Use it for ordered replay from a durable application cursor.
func (s *TypedStream[T]) SendWait(value T) error {
	data, err := s.encode(value, s.stream.sub.FieldMask, s.stream.sub.Binary)
	if err != nil {
		return err
	}
	return s.stream.SendWait(data)
}

// Context returns the subscription context.
func (s *TypedStream[T]) Context() context.Context {
	return s.stream.Context()
}

// streamOrigin pins the subscription's owner, even if routing later changes.
type streamOrigin struct {
	hub     *StreamHub
	apiName string
	parent  context.Context
}

// InternalStream is a transport-neutral subscription used by RPC bridges.
type InternalStream struct {
	streamOrigin
	sub      *StreamSub
	state    atomic.Uint32
	producer *internalStreamProducer
	handler  StreamHandlerFunc
	ctx      context.Context
	run      PreparedStreamHandler
}

// A native producer needs both the handler's stream and a way for shutdown
// to join it. Event subscriptions and cancellations before Start need neither.
type internalStreamProducer struct {
	stream Stream
	done   sync.WaitGroup
}

const (
	internalStreamPending uint32 = iota
	internalStreamStarted
	internalStreamClosed
)

// Start begins producing after the owning transport acknowledges the subscription.
// It is idempotent; a subscription closed before Start never invokes its handler.
func (s *InternalStream) Start() {
	parentDone := s.parent.Done()
	// The CAS selects one starter. Keep the queue open until it registers
	// the worker, without making a duplicate Start wait for queue space.
	s.sub.sendMu.RLock()
	if s.sub.closed || !s.state.CompareAndSwap(internalStreamPending, internalStreamStarted) {
		s.sub.sendMu.RUnlock()
		return
	}
	active := s.ctx.Err() == nil
	// The parent can report cancellation before it reaches the producer context.
	select {
	case <-parentDone:
		active = false
	default:
	}
	if active && (s.handler != nil || s.run != nil) {
		s.producer = &internalStreamProducer{stream: Stream{sub: s.sub, ctx: s.ctx}}
		s.producer.done.Add(1)
		go s.streamOrigin.produce(&s.producer.stream, s.handler, s.run, &s.producer.done)
	}
	s.handler = nil
	s.run = nil
	s.sub.sendMu.RUnlock()
	if !active {
		s.Close()
	}
}

// Messages returns canonical Luxo binary stream payloads.
func (s *InternalStream) Messages() <-chan []byte {
	return s.sub.Ch
}

// Err returns the terminal result. Read Messages until closed before interpreting
// nil as successful completion; an active subscription also returns nil.
func (s *InternalStream) Err() error {
	s.sub.sendMu.RLock()
	defer s.sub.sendMu.RUnlock()
	return s.sub.result
}

// Close removes the subscription and cancels its handler context. Release
// callbacks run outside the hub lock so cleanup can safely reenter Close.
func (s *InternalStream) Close() {
	if s.state.Load() != internalStreamClosed {
		s.closeSlow()
	}
}

// Keep the repeated Close fast path inline. Publication must follow the
// release claim, so a concurrent CloseAndWait cannot pass that claim.
func (s *InternalStream) closeSlow() {
	err := s.parent.Err()
	if err == nil {
		err = context.Canceled
	}
	s.hub.mu.Lock()
	if s.state.Load() == internalStreamClosed {
		s.hub.mu.Unlock()
		return
	}
	s.sub.stopWriting()
	// Every removal closes the queue under sendMu before dropping hub.mu.
	// Even if another owner removed it, no Start can still register work.
	release := s.hub.finishLocked(s.apiName, s.sub, err)
	s.handler = nil
	s.run = nil
	s.state.Store(internalStreamClosed)
	s.hub.mu.Unlock()
	if release.callback != nil {
		release.run()
	}
}

// CloseAndWait closes the subscription and joins its producer and source
// cleanup. Only the owning transport may wait; callbacks can still reenter
// Close without waiting on themselves. Producers must honor cancellation.
func (s *InternalStream) CloseAndWait() {
	s.Close()
	if s.producer != nil {
		s.producer.done.Wait()
	}
	s.sub.waitRelease()
}

// Only transport owners may join cleanup after removing a subscription.
// Never wait from inside a release callback or while holding a hub lock.
func (s *StreamSub) waitRelease() {
	s.releaseMu.Lock()
	s.releaseMu.Unlock()
}

// ErrStreamFull is returned when the subscriber channel is full (client too slow).
var ErrStreamFull = fmt.Errorf("stream: subscriber channel full, client too slow")

// Send pushes encoded data to the client.
// Returns ErrStreamFull immediately if channel is full — caller should stop pushing.
func (s *Stream) Send(data []byte) error {
	return s.send(data, false)
}

// SendWait preserves ordering during a replay burst without expanding the
// queue. A full queue can stall this producer for at most five seconds per
// item. As with Send, ownership transfers only on success.
func (s *Stream) SendWait(data []byte) error {
	return s.send(data, true)
}

func (s *Stream) send(data []byte, wait bool) error {
	s.sub.sendMu.RLock()
	defer s.sub.sendMu.RUnlock()
	if s.sub.closed {
		return context.Canceled
	}
	if err := s.ctx.Err(); err != nil {
		return err
	}
	select {
	case s.sub.Ch <- data:
		return nil
	default:
		if !wait {
			return ErrStreamFull
		}
	}
	select {
	case s.sub.Ch <- data:
		return nil
	case <-s.ctx.Done():
		return s.ctx.Err()
	case <-time.After(5 * time.Second):
		return ErrStreamFull
	}
}

// close is called once under the hub's write lock. Event dispatch already holds
// the hub read lock; only native Send needs the per-subscription lock as well.
// Lock order is hub.mu -> sendMu; Send never acquires hub.mu.
func (s *StreamSub) close(err error) pendingStreamRelease {
	if s.onClose != nil {
		s.onClose()
		s.onClose = nil
	}
	// A waiting native producer holds a read lock to exclude close(Ch).
	// Wake it before waiting for the lock. With no active sender, preserve
	// the existing close-before-cancel order for public hub subscribers.
	cancel := s.cancel
	if !s.sendMu.TryLock() {
		if cancel != nil {
			cancel()
			cancel = nil
		}
		s.sendMu.Lock()
	}
	s.closed = true
	s.result = err
	close(s.Ch)
	s.sendMu.Unlock()
	if cancel != nil {
		cancel()
	}
	release := pendingStreamRelease{callback: s.release}
	s.release = nil
	if release.callback != nil {
		// Publish the claim before releasing hub.mu. A disconnect that loses
		// the claim can now wait without holding the hub or connection lock.
		s.releaseMu.Lock()
		release.owner = s
	}
	return release
}

// Context returns the stream's context (cancelled when client disconnects).
func (s *Stream) Context() context.Context {
	return s.ctx
}

// FieldMask returns the subscriber's canonical recursive selection mask.
func (s *Stream) FieldMask() []byte {
	return s.sub.FieldMask
}

// Binary reports whether the subscriber negotiated Luxo binary transport.
func (s *Stream) Binary() bool {
	return s.sub.Binary
}

// IdentityClaims provides field access for stream matcher identity.
// The identity stored in StreamSub is a Claims-like object with Int/String methods.
type IdentityClaims interface {
	ID() int64
	Int(key string) int64
	String(key string) string
}

// IdentityID extracts int64 ID from identity (nil-safe).
func IdentityID(identity any) int64 {
	if c, ok := identity.(IdentityClaims); ok {
		return c.ID()
	}
	return 0
}

// IdentityInt extracts an int64 claim from identity by key (nil-safe).
func IdentityInt(identity any, key string) int64 {
	if c, ok := identity.(IdentityClaims); ok {
		return c.Int(key)
	}
	return 0
}

// IdentityString extracts a string claim from identity by key (nil-safe).
func IdentityString(identity any, key string) string {
	if c, ok := identity.(IdentityClaims); ok {
		return c.String(key)
	}
	return ""
}

// NewStreamHub creates an empty hub.
func NewStreamHub() *StreamHub {
	return &StreamHub{
		subs: make(map[string][]*StreamSub),
	}
}

// MaxSubscribersPerAPI limits subscribers per API to prevent memory exhaustion.
const MaxSubscribersPerAPI = 10000

// Subscribe adds a subscriber for an API.
// The provided cancel function is called when the subscriber is too slow (channel full).
// Typically this cancels the subscriber's context, causing WritePump to exit.
// Returns nil if the per-API subscriber limit is reached.
func (h *StreamHub) Subscribe(apiName string, params map[string]any, identity any, fieldMask []byte, cancel context.CancelFunc) *StreamSub {
	return h.SubscribeMode(apiName, params, identity, fieldMask, false, cancel)
}

// SubscribeMode adds a subscriber and records its negotiated wire mode.
func (h *StreamHub) SubscribeMode(apiName string, params map[string]any, identity any, fieldMask []byte, binary bool, cancel context.CancelFunc) *StreamSub {
	return h.subscribeMode(apiName, params, identity, fieldMask, binary, cancel, nil)
}

func (h *StreamHub) subscribeMode(apiName string, params map[string]any, identity any, fieldMask []byte, binary bool, cancel, cancelWriter context.CancelFunc) *StreamSub {
	return h.subscribePreparedMode(apiName, params, identity, fieldMask, binary, cancel, cancelWriter, preparedStream{})
}

func (h *StreamHub) subscribePreparedMode(apiName string, params map[string]any, identity any, fieldMask []byte, binary bool, cancel, cancelWriter context.CancelFunc, prepared preparedStream) *StreamSub {
	sub := &StreamSub{
		Ch:           make(chan []byte, 64), // buffered to absorb bursts
		Params:       &StreamParams{values: params},
		Identity:     identity,
		FieldMask:    fieldMask,
		Binary:       binary,
		directClose:  prepared.directClose,
		cancel:       cancel,
		cancelWriter: cancelWriter,
		release:      prepared.release,
	}

	h.mu.Lock()
	if len(h.subs[apiName]) >= MaxSubscribersPerAPI {
		h.mu.Unlock()
		return nil
	}
	h.subs[apiName] = append(h.subs[apiName], sub)
	if prepared.bind != nil {
		prepared.bind(sub)
	}
	h.mu.Unlock()

	return sub
}

// Unsubscribe removes a subscriber.
func (h *StreamHub) Unsubscribe(apiName string, sub *StreamSub) {
	if release, _ := h.cancelSubscription(apiName, sub, cancelStream); release.callback != nil {
		release.run()
	}
}

type subscriptionCancelOrigin uint8

const (
	cancelStream subscriptionCancelOrigin = iota
	cancelWebSocketSubscription
	cancelWebSocketWriter
	cancelWebSocketConnection
)

// Return the removed resource without invoking application code while callers
// still hold their own lifecycle gates. WebSocket callers may need to wait for
// another managed owner after dropping the hub lock.
func (h *StreamHub) cancelSubscription(apiName string, sub *StreamSub, origin subscriptionCancelOrigin) (pendingStreamRelease, bool) {
	// Stop the writer before closing Ch. Otherwise it can observe the closed
	// queue while its context is live and emit cancellation as an Internal end.
	// A completed producer is already absent from the hub, but its writer may
	// still be draining. Explicit cancellation must stop that writer as well.
	if sub != nil {
		sub.stopWriting()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	release := h.finishLocked(apiName, sub, context.Canceled)
	if origin == cancelStream || sub == nil || !sub.directClose {
		return release, false
	}
	if release.callback == nil {
		return release, origin != cancelWebSocketWriter || !sub.connHasClaim
	}
	if origin == cancelWebSocketConnection {
		// The connection already detached this registration. Its read loop
		// holds the parent context until this exact release has returned.
		sub.connHasClaim = true
	}
	return release, false
}

func (s *StreamSub) stopWriting() {
	if s.cancelWriter != nil {
		s.cancelWriter()
	}
}

// finish publishes one result before closing the queue. Removal owns completion;
// a later handler return or cancellation cannot overwrite the first result.
func (h *StreamHub) finish(apiName string, sub *StreamSub, err error) {
	h.mu.Lock()
	release := h.finishLocked(apiName, sub, err)
	h.mu.Unlock()
	if release.callback != nil {
		release.run()
	}
}

func (h *StreamHub) finishLocked(apiName string, sub *StreamSub, err error) pendingStreamRelease {

	subs := h.subs[apiName]
	for i, s := range subs {
		if s == sub {
			kept := append(subs[:i], subs[i+1:]...)
			subs[len(subs)-1] = nil
			if len(kept) == 0 {
				delete(h.subs, apiName)
			} else {
				h.subs[apiName] = kept
			}
			return sub.close(err)
		}
	}
	return pendingStreamRelease{}
}

// Dispatch sends data to matching subscribers and propagates encoding failures.
// A matcher uses one default encoding; subscriber projections reuse the same dispatcher.
func (h *StreamHub) Dispatch(apiName string, rawData any, matcher StreamMatcher, encodeFn func(data any, fieldMask []byte) ([]byte, error)) error {
	var match StreamSubscriberMatcher
	var defaultEncoded []byte
	if matcher != nil {
		if h.SubCount(apiName) == 0 {
			return nil
		}
		var err error
		defaultEncoded, err = encodeFn(rawData, nil)
		if err != nil {
			return err
		}
		match = func(params *StreamParams, identity any) bool {
			return matcher(defaultEncoded, params, identity)
		}
	}
	return h.DispatchPreparedEvent(apiName, match, func(mask []byte, _ bool) ([]byte, error) {
		if matcher != nil && len(mask) == 0 {
			return defaultEncoded, nil
		}
		return encodeFn(rawData, mask)
	})
}

// DispatchEvent encodes the stream result for each negotiated transport mode.
// matchData is the already-encoded binary event used by legacy matchers.
func (h *StreamHub) DispatchEvent(apiName string, matchData []byte, matcher StreamMatcher, encodeFn func(fieldMask []byte, binary bool) ([]byte, error)) error {
	var match StreamSubscriberMatcher
	if matcher != nil {
		match = func(params *StreamParams, identity any) bool {
			return matcher(matchData, params, identity)
		}
	}
	return h.DispatchPreparedEvent(apiName, match, encodeFn)
}

// DispatchPreparedEvent sends an event whose generated matcher captures typed
// event fields. The event is decoded once by OnDecode, independent of subscriber count.
// An encoding failure stops this dispatch. Previously sent valid messages cannot be retracted.
func (h *StreamHub) DispatchPreparedEvent(apiName string, matcher StreamSubscriberMatcher, encodeFn func(fieldMask []byte, binary bool) ([]byte, error)) error {
	h.mu.RLock()

	var encodings streamEncodings
	var slow []*StreamSub
	defer h.finishDispatch(apiName, &slow)
	for _, sub := range h.subs[apiName] {
		if matcher != nil && !matcher(sub.Params, sub.Identity) {
			continue
		}
		encoded, err := cachedStreamEncoding(&encodings, sub.FieldMask, sub.Binary, encodeFn)
		if err != nil {
			return err
		}
		if !enqueueStreamData(sub, encoded) {
			slow = append(slow, sub)
		}
	}
	return nil
}

// Native callbacks may panic; the event bus owns recovery, but the hub must
// release its lock and process already-detected slow subscribers on every exit.
func (h *StreamHub) finishDispatch(apiName string, slow *[]*StreamSub) {
	h.mu.RUnlock()
	h.removeSlowSubscribers(apiName, *slow)
}

type streamEncoding struct {
	mask   []byte
	binary bool
	data   []byte
}

// Keep the common single-projection cache on the stack. Additional masks or
// transport modes allocate only when the dispatch actually needs them.
type streamEncodings struct {
	first    streamEncoding
	hasFirst bool
	rest     []streamEncoding
}

func cachedStreamEncoding(encodings *streamEncodings, mask []byte, binary bool, encodeFn func([]byte, bool) ([]byte, error)) ([]byte, error) {
	if encodings.hasFirst && encodings.first.binary == binary && bytes.Equal(encodings.first.mask, mask) {
		return encodings.first.data, nil
	}
	for i := range encodings.rest {
		cached := &encodings.rest[i]
		if cached.binary == binary && bytes.Equal(cached.mask, mask) {
			return cached.data, nil
		}
	}
	data, err := encodeFn(mask, binary)
	if err != nil {
		return nil, err
	}
	entry := streamEncoding{mask: mask, binary: binary, data: data}
	if !encodings.hasFirst {
		encodings.first, encodings.hasFirst = entry, true
	} else {
		encodings.rest = append(encodings.rest, entry)
	}
	return data, nil
}

// DispatchEncoded sends pre-encoded data to all matching subscribers.
// Used when data is already Luxo binary (from event bus).
// Slow subscribers (channel full) are disconnected immediately.
func (h *StreamHub) DispatchEncoded(apiName string, encoded []byte, matcher StreamMatcher) {
	h.mu.RLock()

	var slow []*StreamSub
	defer h.finishDispatch(apiName, &slow)
	for _, sub := range h.subs[apiName] {
		if matcher != nil && !matcher(encoded, sub.Params, sub.Identity) {
			continue
		}
		if !enqueueStreamData(sub, encoded) {
			slow = append(slow, sub)
		}
	}
}

func enqueueStreamData(sub *StreamSub, data []byte) bool {
	select {
	case sub.Ch <- data:
		return true
	default:
		return false
	}
}

func (h *StreamHub) removeSlowSubscribers(apiName string, slow []*StreamSub) {
	if len(slow) == 0 {
		return
	}
	h.mu.Lock()
	var releases []pendingStreamRelease
	defer func() {
		h.mu.Unlock()
		for _, release := range releases {
			release.run()
		}
	}()

	slowSet := make(map[*StreamSub]struct{}, len(slow))
	for _, sub := range slow {
		slowSet[sub] = struct{}{}
	}
	subs := h.subs[apiName]
	kept := subs[:0]
	for _, sub := range subs {
		if _, remove := slowSet[sub]; remove {
			sub.stopWriting()
			if release := sub.close(ErrStreamFull); release.callback != nil {
				releases = append(releases, release)
			}
			continue
		}
		kept = append(kept, sub)
	}
	for i := len(kept); i < len(subs); i++ {
		subs[i] = nil
	}
	if len(kept) == 0 {
		delete(h.subs, apiName)
		return
	}
	h.subs[apiName] = kept
}

// SubCount returns the number of active subscribers for an API.
func (h *StreamHub) SubCount(apiName string) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.subs[apiName])
}

// OpenInternalStream creates a binary subscription for an internal transport.
// It shares validation, matching, backpressure, and native handlers with WebSocket.
func (rt *Router) OpenInternalStream(ctx context.Context, req *Request) (*InternalStream, error) {
	stream, err := rt.PrepareInternalStream(ctx, req)
	if err != nil {
		return nil, err
	}
	stream.Start()
	return stream, nil
}

// PrepareInternalStream validates and reserves a subscription without invoking
// its native producer. Transports must call Start after a successful ACK and
// Close on every path, including ACK failure. OpenInternalStream starts directly.
func (rt *Router) PrepareInternalStream(ctx context.Context, req *Request) (*InternalStream, error) {
	if req == nil || !rt.isStreamAPI(req.API) {
		return nil, luxerrors.New("BadRequest", 400, fmt.Sprintf("api: %q is not a stream", requestAPIName(req)))
	}
	prepared, identity, err := rt.prepareStreamHandler(ctx, req)
	if err != nil {
		return nil, err
	}
	streamCtx, cancel := context.WithCancel(ctx)
	params := rt.streamInputValues(req)
	hub := rt.Streams
	sub := hub.subscribePreparedMode(req.API, params, identity, preparedStreamFieldMask(req, prepared), true, cancel, nil, prepared)
	if sub == nil {
		cancel()
		if prepared.release != nil {
			releaseStreamSource(prepared.release)
		}
		return nil, luxerrors.New("Unavailable", 503, fmt.Sprintf("api: stream %q reached subscriber limit", req.API))
	}
	if !prepared.valid() {
		sub.Params.binary = append([]byte(nil), req.BinaryParams()...)
	}
	return &InternalStream{
		streamOrigin: streamOrigin{hub: hub, apiName: req.API, parent: ctx},
		sub:          sub,
		ctx:          streamCtx,
		handler:      rt.streamHandlers[req.API].handler,
		run:          prepared.run,
	}, nil
}

func (rt *Router) startNativeStreamHandler(ctx context.Context, apiName string, sub *StreamSub, run PreparedStreamHandler, workers *sync.WaitGroup) {
	route, ok := rt.streamHandlers[apiName]
	if !ok || route.eventPrepare != nil {
		return
	}
	// Keep the owner and handler input in one allocation. Launch the same
	// worker as an RPC stream without adding another producer stack frame.
	source := &struct {
		streamOrigin
		stream Stream
	}{
		streamOrigin: streamOrigin{hub: rt.Streams, apiName: apiName, parent: ctx},
		stream:       Stream{sub: sub, ctx: ctx},
	}
	workers.Add(1)
	go source.produce(&source.stream, route.handler, run, workers)
}

func (o *streamOrigin) produce(stream *Stream, handler StreamHandlerFunc, run PreparedStreamHandler, workers *sync.WaitGroup) {
	defer workers.Done()
	ctx, sub := stream.ctx, stream.sub
	returned := false
	defer func() {
		if !returned {
			// Also finish if user code exits this goroutine without returning.
			_ = recover()
			o.hub.finish(o.apiName, sub, luxerrors.InternalError)
		}
	}()
	var err error
	if run != nil {
		err = run(ctx, stream)
	} else {
		err = handler(ctx, sub.Params, sub.Identity, stream)
	}
	if err == nil {
		// Internal cancellation can reach the owner before the producer.
		// A local close already owns the hub result before canceling the child.
		err = o.parent.Err()
	}
	returned = true
	o.hub.finish(o.apiName, sub, err)
}

// Binary returns the canonical encoded parameter fields including the end marker.
func (p *StreamParams) Binary() []byte {
	if p == nil {
		return nil
	}
	return p.binary
}

func requestAPIName(req *Request) string {
	if req == nil {
		return ""
	}
	return req.API
}

func binaryStreamParams(req *Request) map[string]any {
	params := make(map[string]any, req.paramCount)
	for i := 0; i < req.paramCount && i < len(req.paramNames); i++ {
		if req.paramPresent(i) {
			params[req.paramNames[i]] = *req.paramSlot(i)
		}
	}
	return params
}

// WritePumpJSON runs the write pump for a JSON WS subscription.
// Reads from sub.Ch, wraps in {"$stream":subscriptionID,"data":...}, writes to WS.
// Nil means the closed producer queue was observed; callers must still check ctx.
func WritePumpJSON(ctx context.Context, ws *wsConn, id uint64, sub *StreamSub) error {
	buf := GetBuf()
	defer PutBuf(buf)

	for {
		select {
		case data, ok := <-sub.Ch:
			if !ok {
				return nil
			}
			buf.B = buf.B[:0]
			buf.AppendString(`{"$stream":`)
			buf.B = strconv.AppendUint(buf.B, id, 10)
			buf.AppendString(`,"data":`)
			buf.B = append(buf.B, data...)
			buf.AppendByte('}')
			if err := ws.writeText(ctx, buf.B); err != nil {
				return err
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// WritePumpBinary runs the write pump for a binary WS subscription.
// Reads from sub.Ch, wraps in [0x12][subscription UInt64][payload], writes to WS.
// Nil means the closed producer queue was observed; callers must still check ctx.
func WritePumpBinary(ctx context.Context, ws *wsConn, id uint64, sub *StreamSub) error {
	for {
		select {
		case data, ok := <-sub.Ch:
			if !ok {
				return nil
			}
			buf := GetBuf()
			buf.B = append(buf.B, BinaryFrameStream)
			buf.B = codec.AppendVarint(buf.B, id)
			buf.B = append(buf.B, data...)
			err := ws.writeBinary(ctx, buf.B)
			PutBuf(buf)
			if err != nil {
				return err
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
