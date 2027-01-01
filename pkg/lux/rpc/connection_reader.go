package rpc

import (
	"context"
	"io"
	"net"
	"sync"
	"time"
)

type incomingRequest struct {
	payload  []byte
	large    *[]byte
	envelope requestEnvelope
	err      error
}

type connectionReadMode uint8

const (
	connectionReadWaiting connectionReadMode = iota
	connectionReadFrames
	connectionReadProbe
)

// Two connection-scoped workers share one read token. The worker receiving a
// request dispatches it directly while its peer observes further input/EOF.
// A busy dispatcher permits one queued frame; a second queued frame closes the
// connection instead of blocking the reader and hiding a later disconnect.
type connectionReader struct {
	ctx         context.Context
	cancel      context.CancelFunc
	preparing   context.CancelFunc // guarded by server.connMu until stream admission
	conn        net.Conn
	server      *Server
	ready       sync.Cond
	buffers     [2][]byte
	workers     sync.WaitGroup
	closeOnce   sync.Once
	mu          sync.Mutex
	mode        connectionReadMode
	busy        bool
	queued      bool
	bufferCount uint8
	header      [4]byte // The read token protects the header and input.
	pending     incomingRequest
	observation socketObservation
	input       frameInput
}

// Admission and the final write share mu, so shutdown cannot miss either
// a just-claimed frame or a connection that has just become idle.
func (r *connectionReader) beginDrain(until time.Time) {
	// The server holds connMu. Interrupt pending stream setup, not an
	// accepted unary handler or the writer sending the restart frame.
	if r.preparing != nil {
		r.preparing()
	}
	// A borrower may already be sending a request. Only time out an idle
	// reader: expiring a busy reader also cancels its accepted handler.
	r.mu.Lock()
	failed := !r.busy && r.conn.SetReadDeadline(until) != nil
	if failed {
		r.cancel()
	}
	r.mu.Unlock()
	if failed {
		r.close()
	}
}

func newConnectionReader(s *Server, conn net.Conn) *connectionReader {
	ctx, cancel := context.WithCancel(s.ctx)
	r := &connectionReader{
		ctx: ctx, cancel: cancel, conn: conn, server: s,
		mode: connectionReadFrames, input: frameInput{source: conn},
	}
	r.ready.L = &r.mu
	return r
}

func (r *connectionReader) serve() {
	defer r.closeObservation()
	r.startPeer()
	defer r.workers.Wait()
	r.run()
}

func (r *connectionReader) startPeer() {
	r.workers.Add(1)
	go r.background()
}

func (r *connectionReader) close() {
	r.closeOnce.Do(func() {
		r.cancel()
		r.mu.Lock()
		r.ready.Broadcast()
		r.mu.Unlock()
		r.conn.Close()
	})
}

func (r *connectionReader) background() {
	defer r.workers.Done()
	r.run()
}

func (r *connectionReader) takeBufferLocked() []byte {
	if r.bufferCount == 0 {
		return nil
	}
	r.bufferCount--
	buffer := r.buffers[r.bufferCount]
	r.buffers[r.bufferCount] = nil
	return buffer
}

// Large requests use temporary, GC-reclaimable size classes shared across
// connections. Do not retain these buffers on idle connections or lend a
// large backing array to a smaller class. Very large frames remain one-shot.
const (
	frameBucketSize      = 8 << 10
	maxPooledRequestSize = 256 << 10
)

var requestFrames [(maxPooledRequestSize - maxRetainedFrameSize) / frameBucketSize]sync.Pool

func borrowRequestFrame(size int) *[]byte {
	index := (size - maxRetainedFrameSize - 1) / frameBucketSize
	if b, _ := requestFrames[index].Get().(*[]byte); b != nil {
		return b
	}
	buf := make([]byte, maxRetainedFrameSize+(index+1)*frameBucketSize)
	return &buf
}

func returnRequestFrame(buf *[]byte) {
	index := (len(*buf)-maxRetainedFrameSize)/frameBucketSize - 1
	requestFrames[index].Put(buf)
}

func (r *connectionReader) readRequest(buffer []byte) (incomingRequest, error) {
	size, err := readFrameSize(&r.input, &r.header)
	if err != nil {
		return incomingRequest{}, err
	}
	var req incomingRequest
	if size > maxRetainedFrameSize {
		// We reserved a connection buffer before the header arrived. Return
		// it unused so alternating frame sizes keep their small storage.
		if cap(buffer) > 0 {
			r.mu.Lock()
			r.keepBufferLocked(buffer)
			r.mu.Unlock()
			buffer = nil
		}
		if size <= maxPooledRequestSize {
			req.large = borrowRequestFrame(size)
			// The handler must never see spare bytes belonging to a previous call.
			buffer = (*req.large)[:size:size]
		}
	}
	req.payload, err = readFrameBody(&r.input, buffer, size)
	if err != nil && req.large != nil {
		returnRequestFrame(req.large)
		return incomingRequest{}, err
	}
	return req, err
}

// The dispatcher holds mu; buffers are published only after business returns.
func (r *connectionReader) recycleLocked(request incomingRequest) {
	if request.large != nil {
		returnRequestFrame(request.large)
		return
	}
	r.keepBufferLocked(request.payload)
}

func (r *connectionReader) keepBufferLocked(buf []byte) {
	payload := retainReadFrame(buf)
	if payload != nil && int(r.bufferCount) < len(r.buffers) {
		r.buffers[r.bufferCount] = payload
		r.bufferCount++
	}
}

func (r *connectionReader) run() {
	defer r.close()
	for {
		mode, buffer := r.waitForRead()
		if mode == connectionReadWaiting {
			return
		}
		if mode == connectionReadProbe {
			r.probe()
			return
		}
		if !r.readRequests(buffer) {
			return
		}
	}
}

func (r *connectionReader) waitForRead() (connectionReadMode, []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for r.mode == connectionReadWaiting && r.ctx.Err() == nil {
		r.ready.Wait()
	}
	if r.ctx.Err() != nil {
		return connectionReadWaiting, nil
	}
	mode := r.mode
	r.mode = connectionReadWaiting
	if mode == connectionReadFrames {
		return mode, r.takeBufferLocked()
	}
	return mode, nil
}

func (r *connectionReader) probe() {
	r.input.Read(r.header[:1])
}

func (r *connectionReader) readRequests(buffer []byte) bool {
	for {
		request, err := r.readRequest(buffer)
		if err != nil {
			return false
		}
		request.envelope, request.err = decodeRequestEnvelope(request.payload[:len(request.payload):len(request.payload)])
		stream := request.err == nil && request.envelope.kind == requestKindStream
		readAhead := r.hasBufferedInput()
		dispatch, ok := r.claim(request, stream)
		if !ok {
			return false
		}
		if dispatch {
			r.observePeer(readAhead)
			return r.dispatch(request)
		}
		if stream {
			r.probe()
			return false
		}
		// Both buffers can still belong to the dispatcher when a frame
		// queues. Observe EOF immediately, but wait for a full header
		// before borrowing a buffer returned by either completed call.
		if !r.waitForQueuedHeader() {
			return false
		}
		r.mu.Lock()
		buffer = r.takeBufferLocked()
		r.mu.Unlock()
	}
}

// Keep a split header and any read-ahead in the existing input window. As
// with frameInput.Read, bytes from the last read precede its deferred error.
func (r *connectionReader) waitForQueuedHeader() bool {
	input := &r.input
	if int(input.end-input.start) >= len(r.header) {
		return true
	}
	n := copy(input.window[:], input.window[input.start:input.end])
	for n < len(r.header) && input.pending == nil {
		got, err := input.source.Read(input.window[n:])
		n += got
		input.pending = err
	}
	input.start, input.end = 0, uint8(n)
	return n >= len(r.header)
}

func (r *connectionReader) claim(request incomingRequest, stream bool) (bool, bool) {
	r.mu.Lock()
	if drain := r.server.closing.Load(); drain != nil {
		if r.busy {
			r.mu.Unlock()
			// The dispatcher owns the last response. Observe EOF without
			// dispatching or closing over an accepted call.
			_, _ = io.Copy(io.Discard, &r.input)
			return false, false
		}
		// Read deadlines alone cannot stop a buffered or delayed frame.
		// Remove the idle deadline before handing off to the handler. A
		// crossing subscription only gets the existing restart terminal.
		if time.Until(drain.until) <= 0 || r.conn.SetReadDeadline(time.Time{}) != nil {
			r.mu.Unlock()
			return false, false
		}
	}
	defer r.mu.Unlock()
	if r.ctx.Err() != nil || r.queued {
		return false, false
	}
	if r.busy {
		r.pending = request
		r.queued = true
		return false, true
	}
	r.busy = true
	r.mode = connectionReadFrames
	if stream {
		r.mode = connectionReadProbe
	}
	return true, true
}

func (r *connectionReader) dispatch(request incomingRequest) bool {
	writer := r.responseWriter()
	for {
		if r.ctx.Err() != nil {
			return false
		}
		if request.err != nil {
			if err := WriteFrame(writer, encodeError(400, "BadRequest", request.err.Error())); err != nil {
				return false
			}
		} else if request.envelope.kind == requestKindStream {
			r.server.processStream(r.ctx, r.conn, request.envelope)
			return false
		} else if err := r.server.processCallContext(r.ctx, writer, request.envelope); err != nil {
			return false
		}
		r.noteExchange()
		r.mu.Lock()
		r.recycleLocked(request)
		if !r.queued {
			// Do not let the peer claim another frame between the final
			// response and the deferred close.
			keepAlive := !r.server.isClosing()
			r.busy = !keepAlive
			r.mu.Unlock()
			return keepAlive
		}
		request = r.pending
		r.pending = incomingRequest{}
		r.queued = false
		r.mu.Unlock()
	}
}
