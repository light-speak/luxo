package transport

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/light-speak/luxo/pkg/lux/codec"
)

const requestPoolLimit = 64 << 10

var requestBuffers = sync.Pool{New: func() any { return new([]byte) }}
var errRequestReleased = errors.New("request body released")

// The request owner is never pooled: stale Close/GetBody calls cannot affect
// another request. Only its bounded byte storage is reused after the last lease.
type requestBytes struct {
	buf  *[]byte
	refs atomic.Int32
}

func (o *requestBytes) release() {
	if o.refs.Add(-1) != 0 {
		return
	}
	if cap(*o.buf) <= requestPoolLimit {
		*o.buf = (*o.buf)[:0]
		requestBuffers.Put(o.buf)
	}
}

func (o *requestBytes) open() (io.ReadCloser, error) {
	for {
		n := o.refs.Load()
		if n == 0 {
			return nil, errRequestReleased
		}
		if o.refs.CompareAndSwap(n, n+1) {
			return &requestBody{owner: o, reader: *bytes.NewReader(*o.buf)}, nil
		}
	}
}

type requestBody struct {
	mu     sync.Mutex
	owner  *requestBytes
	reader bytes.Reader
	closed bool
}

func (b *requestBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return 0, errRequestReleased
	}
	return b.reader.Read(p)
}

// WithHTTP2Body gives the benchmark transport a synchronous view of an untouched body.
// The consumer must copy the bytes before returning and report whether it used them.
func (b *requestBody) WithHTTP2Body(consume func([]byte) (bool, error)) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return true, errRequestReleased
	}
	if b.reader.Len() != len(*b.owner.buf) {
		return false, nil
	}
	used, err := consume(*b.owner.buf)
	if used {
		b.reader.Reset(nil)
	}
	return used, err
}

func (b *requestBody) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.closed {
		b.closed = true
		b.owner.release()
	}
	return nil
}

func newPooledRequest(ctx context.Context, address string, data []byte) (*http.Request, *requestBytes, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, nil)
	if err != nil {
		return nil, nil, err
	}
	buf := requestBuffers.Get().(*[]byte)
	if cap(*buf) < len(data)+16 {
		*buf = make([]byte, 0, len(data)+16)
	}
	*buf = appendStaticRequest((*buf)[:0], data)
	owner := &requestBytes{buf: buf}
	owner.refs.Store(1)
	req.Body, _ = owner.open() // The creator lease is still held.
	req.GetBody = owner.open
	req.ContentLength = int64(len(*buf))
	return req, owner, nil
}

func appendStaticRequest(buf, data []byte) []byte {
	buf = codec.AppendVarint(buf, 1)
	buf = codec.AppendVarint(buf, 0)
	enc := codec.NewEncoder(buf)
	enc.WriteFieldBytes(1, data)
	enc.WriteEnd()
	return enc.Bytes()
}
