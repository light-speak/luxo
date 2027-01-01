package h2transport

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/pkg/lux/api"
	"golang.org/x/net/http/httpguts"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

var errResponse = errors.New("invalid or oversized experimental unary HTTP response")

// An untouched committed header is distinct from an uncommitted response.
// This empty snapshot is read only and is never returned by Header.
var emptyResponseHeader = http.Header{}

// This snapshot never escapes through Header. HPACK derives Content-Length
// directly from the owned body, as it does for ordinary HTTP responses.
var binaryResponseHeader = http.Header{
	"Cache-Control": {"no-store"},
	"Content-Type":  {"application/x-luxo"},
	"X-Luxo-Mode":   {"binary"},
}

// The compatibility bridge intentionally captures one bounded unary response.
// It does not implement Hijacker, Flusher, server push or WebSocket Upgrade.
type response struct {
	header    http.Header
	committed http.Header
	status    int
	body      []byte
	limit     int
	err       error
	owner     *api.ResponseBuf
	budget    *byteBudget
	// Zero denotes other methods. HEAD starts at -1 and counts nonempty writes.
	headBytes int
}

func (r *response) canTake(buf *api.ResponseBuf) bool {
	return buf != nil && r.err == nil && r.owner == nil && cap(r.body) == 0 && len(buf.B) <= r.limit && r.headBytes == 0
}

// TakeDefaultBinaryResponse is only valid on an untouched response. If
// middleware requested a mutable header, use the normal snapshot path.
func (r *response) TakeDefaultBinaryResponse(buf *api.ResponseBuf) bool {
	if r.header != nil || r.status != 0 || !r.canTake(buf) || !r.budget.take(cap(buf.B)) {
		return false
	}
	r.status, r.committed = http.StatusOK, binaryResponseHeader
	r.owner, r.body = buf, buf.B
	return true
}

func (r *response) TakeBinaryResponse(buf *api.ResponseBuf) bool {
	if !r.canTake(buf) {
		return false
	}
	if r.status == 0 {
		r.WriteHeader(http.StatusOK)
	} else if !responseStatusAllowsBody(r.status) {
		return false
	}
	if !r.budget.take(cap(buf.B)) {
		r.err = errQueueFull
		return false
	}
	r.owner, r.body = buf, buf.B
	return true
}

func (r *response) release() {
	if r == nil {
		return
	}
	r.budget.give(cap(r.body))
	if r.owner != nil {
		api.PutBuf(r.owner)
		r.owner = nil
	}
	r.body = nil
}

func (r *response) Header() http.Header {
	if r.header == nil {
		if len(r.committed) > 0 {
			// Post-commit middleware may read or change its own map.
			r.header = r.committed.Clone()
			r.header.Set("Content-Length", strconv.Itoa(len(r.body)))
		} else {
			r.header = make(http.Header)
		}
	}
	return r.header
}

func (r *response) WriteHeader(status int) {
	if r.status != 0 {
		return
	}
	if status < 200 || status > 599 {
		r.err = errResponse
		return
	}
	r.status = status
	if r.header == nil {
		r.committed = emptyResponseHeader
		return
	}
	r.committed = r.header.Clone()
}

func (r *response) Write(data []byte) (int, error) {
	if r.owner != nil {
		r.err = errResponse
		return 0, r.err
	}
	if r.status == 0 {
		r.WriteHeader(http.StatusOK)
	}
	if r.err != nil {
		return 0, r.err
	}
	if !responseStatusAllowsBody(r.status) {
		return 0, http.ErrBodyNotAllowed
	}
	if r.headBytes != 0 {
		return r.countHeadBytes(len(data))
	}
	if len(data) > r.limit-len(r.body) {
		r.err = errResponse
		return 0, r.err
	}
	needed := len(r.body) + len(data)
	if needed > cap(r.body) {
		capacity := min(r.limit, max(needed, cap(r.body)+min(cap(r.body), r.limit-cap(r.body))))
		if !r.budget.take(capacity) {
			r.err = errQueueFull
			return 0, r.err
		}
		body := make([]byte, len(r.body), capacity)
		copy(body, r.body)
		r.budget.give(cap(r.body))
		r.body = body
	}
	r.body = append(r.body, data...)
	return len(data), nil
}

func (r *response) countHeadBytes(length int) (int, error) {
	size := max(r.headBytes, 0)
	if length > r.limit-size {
		r.err = errResponse
		return 0, r.err
	}
	if length > 0 {
		r.headBytes = size + length
	}
	return length, nil
}

func (w *controlWriter) writeResponse(id uint32, r *response) error {
	q := w.data.queue
	if index := q.streams[id]; index == 0 {
		return nil
	} // Reset before completion.
	if r == nil || r.err != nil {
		return errResponse
	}
	if err := w.encodeResponseHead(r); err != nil {
		// Header validation fails before changing HPACK state or emitting bytes.
		if err == errResponse {
			return w.abortStream(id, http2.ErrCodeInternal)
		}
		return err
	}
	bodyless := r.headBytes != 0 || !responseStatusAllowsBody(r.status)
	if !bodyless {
		if err := q.submit(id, r.body); err != nil {
			return err
		}
	}
	block := w.headerBlock.Bytes()
	size := min(len(block), w.frameSize)
	if err := w.data.framer.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: block[:size], EndHeaders: size == len(block), EndStream: bodyless}); err != nil {
		return err
	}
	for block = block[size:]; len(block) > 0; block = block[size:] {
		size = min(len(block), w.frameSize)
		if err := w.data.framer.WriteContinuation(id, size == len(block), block[:size]); err != nil {
			return err
		}
	}
	if bodyless {
		return q.cancel(id)
	}
	return nil
}

func (w *controlWriter) encodeResponseHead(r *response) error {
	header := r.committed
	if header == nil {
		header = r.header
	}
	if r.status < 200 || r.status > 599 {
		return errResponse
	}
	var length string
	if r.headBytes != 0 || !responseStatusAllowsBody(r.status) {
		var err error
		length, err = r.bodylessContentLength(header)
		if err != nil {
			return err
		}
	} else {
		length = strconv.Itoa(len(r.body))
	}
	size := uint64(42) // :status
	if length != "" {
		size += uint64(len(length) + 32 + 14) // content-length
	}
	for name, values := range header {
		name = lowerResponseHeaderName(name)
		if name == "content-length" && r.status == http.StatusNoContent {
			continue
		}
		if !validResponseHeader(name, values, length) {
			return errResponse
		}
		if name == "content-length" {
			continue
		}
		for _, value := range values {
			size += uint64(32 + len(name) + len(value))
		}
	}
	if size > uint64(min(w.headerLimit, requestHeaderLimit)) {
		return errResponse
	}
	w.headerBlock.Reset()
	if err := w.encoder.WriteField(hpack.HeaderField{Name: ":status", Value: strconv.Itoa(r.status)}); err != nil {
		return err
	}
	if length != "" {
		if err := w.encoder.WriteField(hpack.HeaderField{Name: "content-length", Value: length}); err != nil {
			return err
		}
	}
	for name, values := range header {
		name = lowerResponseHeaderName(name)
		if name == "content-length" {
			continue
		}
		for _, value := range values {
			if err := w.encoder.WriteField(hpack.HeaderField{Name: name, Value: value}); err != nil {
				return err
			}
		}
	}
	return nil
}

func responseStatusAllowsBody(status int) bool {
	switch status {
	case http.StatusNoContent, http.StatusResetContent, http.StatusNotModified:
		return false
	default:
		return true
	}
}

func (r *response) bodylessContentLength(header http.Header) (string, error) {
	if r.status == http.StatusNoContent {
		return "", nil
	}
	var length string
	for name, values := range header {
		if !strings.EqualFold(name, "content-length") {
			continue
		}
		for _, value := range values {
			size, valid := parseContentLength(value)
			if !valid || length != "" && length != value {
				return "", errResponse
			}
			if r.status == http.StatusResetContent && size != 0 {
				return "", errResponse
			}
			length = value
		}
	}
	if length == "" && r.headBytes > 0 && r.status != http.StatusNotModified {
		length = strconv.Itoa(r.headBytes)
	}
	return length, nil
}

func lowerResponseHeaderName(name string) string {
	switch name {
	case "Content-Type", "content-type":
		return "content-type"
	case "Content-Length", "content-length":
		return "content-length"
	case "Date", "date":
		return "date"
	default:
		return lowerOtherResponseHeaderName(name)
	}
}

func lowerOtherResponseHeaderName(name string) string {
	var common string
	switch len(name) {
	case len("content-type"):
		common = "content-type"
	case len("content-length"):
		common = "content-length"
	case len("date"):
		common = "date"
	}
	if common != "" && strings.EqualFold(name, common) {
		return common
	}
	return strings.ToLower(name)
}

func validResponseHeader(name string, values []string, length string) bool {
	if !httpguts.ValidHeaderFieldName(name) {
		return false
	}
	switch name {
	case "connection", "proxy-connection", "keep-alive", "transfer-encoding", "upgrade", "trailer":
		return false
	}
	for _, value := range values {
		if !httpguts.ValidHeaderFieldValue(value) || name == "content-length" && value != length {
			return false
		}
	}
	return true
}
