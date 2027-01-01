package rpc

import (
	"encoding/binary"
	"errors"
	"io"
	"math/bits"
	"net"
	"sync"

	"github.com/light-speak/luxo/pkg/lux/codec"
)

type callRequest struct {
	apiID        int
	token        string
	mask, params []byte
}

const (
	// Avoid scatter overhead when the request has little parameter data to borrow.
	minScatterParams = maxRetainedFrameSize / 2
	// Keep very large requests on the contiguous path, which sustained higher throughput.
	maxScatterFrameSize = 256 << 10
)

var errRequestFrameTooLarge = errors.New("rpc: request exceeds maximum frame size")

func (r callRequest) prepare(conn net.Conn) ([]byte, *net.TCPConn, error) {
	size := callFrameSize(r.token, r.apiID, r.mask, r.params)
	if size > maxFrameSize || size < 0 {
		return nil, nil, errRequestFrameTooLarge
	}
	var dst []byte
	tracked, ok := conn.(*poolConn)
	if ok {
		dst = tracked.requestBuf
	}
	frameSize := size + 4
	if cap(dst) < frameSize {
		if ok && frameSize > maxRetainedFrameSize && frameSize <= maxScatterFrameSize && len(r.params) >= minScatterParams {
			if tcp, native := tracked.Conn.(*net.TCPConn); native {
				return r.prepareScatterPrefix(tracked, frameSize), tcp, nil
			}
		}
		capacity := frameSize
		// Expose spare capacity in the small Go allocation classes for
		// response reads. Keep shorter frames eligible for tiny allocation.
		if capacity >= 16 && capacity < len(frameInput{}.window) {
			capacity = (capacity + 7) &^ 7
		}
		dst = make([]byte, 4, capacity)
	} else {
		dst = dst[:4]
		clear(dst)
	}
	dst = appendEnvelopePrefix(dst, requestKindCall, 0, r.token)
	dst = appendCallBody(dst, r.apiID, r.mask, r.params)
	if ok {
		tracked.requestBuf = retainReadFrame(dst)
	}
	return dst, nil, nil
}

// prepareScatterPrefix borrows the parameters through the synchronous socket write.
func (r callRequest) prepareScatterPrefix(tracked *poolConn, frameSize int) []byte {
	header := tracked.requestBuf
	headerCap := max(frameSize-len(r.params), len(frameInput{}.window))
	if cap(header) < headerCap {
		header = make([]byte, 4, headerCap)
	} else {
		header = header[:4]
	}
	binary.BigEndian.PutUint32(header, uint32(frameSize-4))
	header = appendEnvelopePrefix(header, requestKindCall, 0, r.token)
	// Encode only the routing fields here so that appendCallBody stays inlineable.
	header = codec.AppendVarint(header, uint64(r.apiID))
	header = codec.AppendVarint(header, uint64(len(r.mask)))
	header = append(header, r.mask...)
	tracked.requestBuf = retainReadFrame(header)
	return header
}

// WriteTo consumes its slice header and may change the descriptors, even
// after a short write. Pool both together without retaining borrowed bytes.
type scatterVectors struct {
	parts   [2][]byte
	buffers net.Buffers
}

var scatterPool sync.Pool

func writeScatterRequest(w io.Writer, header, params []byte) error {
	length := int64(len(header) + len(params))
	v, _ := scatterPool.Get().(*scatterVectors)
	if v == nil {
		v = new(scatterVectors)
	}
	v.parts[0], v.parts[1] = header, params
	v.buffers = v.parts[:]
	n, err := v.buffers.WriteTo(w)
	*v = scatterVectors{}
	scatterPool.Put(v)
	if err == nil && n != length {
		return io.ErrShortWrite
	}
	return err
}

func varintSize(value uint64) int { return (bits.Len64(value|1) + 6) / 7 }

func callBodySize(apiID int, mask, params []byte) int {
	return varintSize(uint64(apiID)) + varintSize(uint64(len(mask))) + len(mask) + max(1, len(params))
}

func appendCallBody(dst []byte, apiID int, mask, params []byte) []byte {
	dst = codec.AppendVarint(dst, uint64(apiID))
	dst = codec.AppendVarint(dst, uint64(len(mask)))
	// Skip the copy call for requests with an empty selection mask.
	if len(mask) != 0 {
		dst = append(dst, mask...)
	}
	if len(params) == 0 {
		return append(dst, 0)
	}
	return append(dst, params...)
}

func appendEnvelopePrefix(dst []byte, kind, flags byte, token string) []byte {
	dst = append(dst, kind, flags)
	dst = codec.AppendVarint(dst, uint64(len(token)))
	return append(dst, token...)
}

// Reserve the frame prefix and compose into one owned buffer. The writer
// fills the prefix after checking the final size; no body is encoded twice.
func prepareCallFrame(kind byte, token string, apiID int, mask, params []byte) []byte {
	size := callFrameSize(token, apiID, mask, params)
	dst := make([]byte, 4, size+4)
	dst = appendEnvelopePrefix(dst, kind, 0, token)
	return appendCallBody(dst, apiID, mask, params)
}

func prepareTracedCallFrame(token, traceID, path string, details bool, apiID int, mask, params []byte) []byte {
	size := tracedCallFrameSize(token, traceID, path, apiID, mask, params)
	dst := make([]byte, 4, size+4)
	dst = appendEnvelopePrefix(dst, requestKindCall, requestFlagTraced, token)
	dst = codec.AppendVarint(dst, uint64(len(traceID)))
	dst = append(dst, traceID...)
	dst = codec.AppendVarint(dst, uint64(len(path)))
	dst = append(dst, path...)
	flag := byte(0)
	if details {
		flag = 1
	}
	dst = append(dst, flag)
	return appendCallBody(dst, apiID, mask, params)
}

func callFrameSize(token string, apiID int, mask, params []byte) int {
	return 2 + varintSize(uint64(len(token))) + len(token) + callBodySize(apiID, mask, params)
}

func tracedCallFrameSize(token, traceID, path string, apiID int, mask, params []byte) int {
	return callFrameSize(token, apiID, mask, params) + 1 +
		varintSize(uint64(len(traceID))) + len(traceID) + varintSize(uint64(len(path))) + len(path)
}
