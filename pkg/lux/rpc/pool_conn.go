package rpc

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"slices"
	"sync"
	"sync/atomic"
)

const connBorrowed uint32 = 0

const (
	connIdle uint32 = 1 << iota
	connClosing
	connClosed
	connCloseWaiter
	connStream
)

// One wrapper per physical connection accounts for every direct Close path,
// including subscription termination, cancellation, and failed exchanges.
type poolConn struct {
	net.Conn
	pool  *Pool
	state atomic.Uint32
	// The stream borrower reads the acknowledgment before starting its reader.
	streamHeader [4]byte
	// Only the current borrower accesses this buffer.
	requestBuf []byte
}

func readClientFrame(conn net.Conn, scratch []byte) ([]byte, error) {
	frame, _, err := readClientFrameInto(conn, scratch, nil)
	return frame, err
}

// Only a successful unary reply can be appended to dst. Traces, errors and
// ordinary calls keep the complete owned frame for the existing decoders.
func readClientFrameInto(conn net.Conn, scratch, dst []byte) ([]byte, bool, error) {
	header := (*[4]byte)(scratch)
	if pooled, ok := conn.(*poolConn); ok && len(scratch) > len(header) {
		return pooled.readResponse(scratch[:min(len(scratch), len(frameInput{}.window))], dst)
	}
	frame, err := readFrame(conn, nil, header)
	return frame, false, err
}

var errTrailingResponseBytes = errors.New("rpc: unexpected bytes after unary response frame")

// A unary borrow owns one request and one response. The reader may reuse the
// request's storage for a small response. Extra bytes invalidate the exchange.
func (c *poolConn) readResponse(window, dst []byte) ([]byte, bool, error) {
	n, readErr := c.Conn.Read(window)
	if n < 4 {
		if readErr == nil {
			_, readErr = io.ReadFull(c.Conn, window[n:4])
		}
		if readErr != nil {
			return nil, false, partialResponseError(n, readErr)
		}
		n = 4
	}
	size := binary.BigEndian.Uint32(window[:4])
	if size > maxFrameSize {
		return nil, false, oversizedReadFrame(size)
	}
	if n-4 > int(size) {
		return nil, false, errTrailingResponseBytes
	}
	if size == 0 {
		return nil, false, nil
	}
	// A read ending exactly at the header may have reported EOF with it.
	// Consume that error just as ReadFull does before reading the status.
	if dst != nil && n == 4 {
		if _, err := io.ReadFull(c.Conn, window[4:5]); err != nil {
			return nil, false, err
		}
		n, readErr = 5, nil
	}
	if dst != nil && window[4] == statusOK {
		length := int(size) - 1
		out := slices.Grow(dst, length)[:len(dst)+length]
		if err := c.readRemainingResponse(out[len(dst):], window[5:n], 1, readErr); err != nil {
			return nil, false, err
		}
		return out, true, nil
	}
	frame := make([]byte, size)
	if err := c.readRemainingResponse(frame, window[4:n], 0, readErr); err != nil {
		return nil, false, err
	}
	return frame, false, nil
}

func (c *poolConn) readRemainingResponse(body, initial []byte, consumed int, readErr error) error {
	if copied := copy(body, initial); copied < len(body) {
		// Count a separately consumed status when diagnosing a truncated reply.
		if readErr == nil || consumed+copied == 0 {
			_, readErr = io.ReadFull(c.Conn, body[copied:])
		}
		return partialResponseError(consumed+copied, readErr)
	}
	return nil
}

func partialResponseError(received int, err error) error {
	if received > 0 && err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

func (c *poolConn) Close() error {
	state := c.state.Or(connClosing)
	if state&connClosing != 0 {
		if state&connClosed == 0 {
			c.pool.waitForClose(c)
		}
		return nil
	}
	defer c.finishClose(state)
	return c.Conn.Close()
}

// closeForReplacement closes a socket taken from the idle queue and transfers
// its reservation to the caller. A competing closer still releases the slot.
func (c *poolConn) closeForReplacement() error {
	if !c.state.CompareAndSwap(connBorrowed, connClosing) {
		return ErrPoolExhausted
	}
	defer c.markClosed()
	_ = c.Conn.Close()
	return nil
}

func (c *poolConn) finishClose(state uint32) {
	p := c.pool
	p.open.Add(-1)
	if state&connStream != 0 {
		p.streams.Add(-1)
	}
	p.signal()
	c.markClosed()
}

func (c *poolConn) markClosed() {
	if c.state.Or(connClosed)&connCloseWaiter != 0 {
		c.pool.releaseCloseWaiter(c)
	}
}

func (p *Pool) releaseCloseWaiter(c *poolConn) {
	// A waiter marks the state and registers under this same lock.
	p.closingMu.Lock()
	waiter := p.closingWaiters[c]
	delete(p.closingWaiters, c)
	p.closingMu.Unlock()
	waiter.Done()
}

func (p *Pool) waitForClose(c *poolConn) {
	p.closingMu.Lock()
	if c.state.Or(connCloseWaiter)&connClosed != 0 {
		p.closingMu.Unlock()
		return
	}
	waiter := p.closingWaiters[c]
	if waiter == nil {
		waiter = new(sync.WaitGroup)
		waiter.Add(1)
		if p.closingWaiters == nil {
			p.closingWaiters = make(map[*poolConn]*sync.WaitGroup)
		}
		p.closingWaiters[c] = waiter
	}
	p.closingMu.Unlock()
	waiter.Wait()
}
