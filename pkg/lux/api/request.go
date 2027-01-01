package api

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	stderrors "errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/errors"
	"github.com/light-speak/luxo/pkg/lux/jsonutil"
	"github.com/light-speak/luxo/pkg/lux/selection"
	"github.com/shopspring/decimal"
)

// bodyPool reuses byte buffers for reading request bodies.
var bodyPool = sync.Pool{
	New: func() any {
		// Allocate backing storage only after receive-budget admission.
		return new([]byte)
	},
}

// binaryRequestPool reuses the fixed-size request envelope on binary transport
// paths. Request data is valid only for the duration of the synchronous handler,
// matching the existing pooled response-buffer lifetime.
var binaryRequestPool = sync.Pool{
	New: func() any {
		return new(Request)
	},
}

// GetRequest gets a zeroed Request from the binary transport pool.
// Callers must return it with PutRequest after synchronous processing finishes.
func GetRequest() *Request {
	return binaryRequestPool.Get().(*Request)
}

// PutRequest clears and returns a Request to the binary transport pool.
func PutRequest(req *Request) {
	req.resetBinary()
	binaryRequestPool.Put(req)
}

// putBody returns a body buffer to the pool, discarding oversized buffers
// to prevent a single large request from permanently inflating pool memory.
func putBody(bp *[]byte) {
	if cap(*bp) > 1<<20 { // >1MB: discard, don't pollute pool
		return
	}
	bodyPool.Put(bp)
}

// readBody reads the full contents of r into a pooled buffer.
// Returns the data, the pool handle (caller must return via bodyPool.Put), and any error.
// MaxRequestBodySize is the default public request limit, not a memory reservation.
const MaxRequestBodySize = 2 << 20

func readBody(r io.Reader) ([]byte, *[]byte, error) {
	return readBodyLimit(r, MaxRequestBodySize)
}

func readBodyLimit(r io.Reader, limit int) ([]byte, *[]byte, error) {
	return readBodyLimitBudget(r, limit, nil)
}

func readBodyLimitBudget(r io.Reader, limit int, lease *receiveLease) ([]byte, *[]byte, error) {
	bp := bodyPool.Get().(*[]byte)
	buf, err := readBodyBufferBudget(r, (*bp)[:0], limit, lease)
	*bp = buf
	if err != nil {
		return nil, bp, err
	}
	return *bp, bp, nil
}

// readBodyBuffer reads through EOF without trusting Content-Length.
func readBodyBuffer(r io.Reader, buf []byte, limit int) ([]byte, error) {
	return readBodyBufferBudget(r, buf, limit, nil)
}

func readBodyBufferBudget(r io.Reader, buf []byte, limit int, lease *receiveLease) ([]byte, error) {
	if limit < 0 || limit == int(^uint(0)>>1) {
		return buf[:0], errInvalidBodyLimits
	}
	storage := cap(buf)
	if err := lease.acquire(storage); err != nil {
		return buf[:0], err
	}
	// Bound the writable slice once, rather than clipping every fragment read.
	used := len(buf)
	buf = buf[:min(cap(buf), limit+1)]
	emptyReads := 0
	for {
		if used == len(buf) {
			size := min(max(4096, cap(buf)*2), limit+1)
			if err := lease.acquire(size); err != nil {
				return buf[:used], err
			}
			next := make([]byte, size)
			copy(next, buf)
			buf = next
			lease.discard(storage)
			storage = size
		}
		space := buf[used:]
		n, err := r.Read(space)
		if n < 0 || n > len(space) {
			return buf[:used], stderrors.New("invalid request body reader count")
		}
		used += n
		if used > limit {
			return buf[:used], errRequestBodyTooLarge
		}
		if err == io.EOF {
			return buf[:used], nil
		}
		if err != nil {
			return buf[:used], err
		}
		if n > 0 {
			emptyReads = 0
		} else {
			emptyReads++
			if emptyReads >= 100 {
				return buf[:used], io.ErrNoProgress
			}
		}
	}
}

// reservedKeys are protocol fields that should not appear in user params.
var reservedKeys = [...]string{
	"$id", "$api", "$select", "$filters", "$sorters",
}

// Request represents a parsed Luvia API request.
type Request struct {
	responseCache *cacheRouteBinding
	API           string                     // $api field
	Select        []*selection.Field         // parsed $select (JSON mode)
	Params        map[string]json.RawMessage // remaining fields as raw JSON
	Buf           *ResponseBuf               // response buffer — handler writes directly here
	Filters       []Filter                   // parsed $filters
	Sorters       []Sorter                   // parsed $sorters
	Page          int                        // page number (default 1)
	PageSize      int                        // page size (default 20)
	FieldMask     []byte                     // effective field mask used by the response writer
	ClientKey     string                     // transport-provided key for per-client policies
	BinaryMode    bool                       // true when X-Luxo-Mode: binary
	Internal      bool                       // trusted internal RPC dispatch; public-edge policies already ran
	pageSizeSet   bool                       // true when pageSize was explicitly supplied
	maskExpanded  bool                       // the canonical request body retains the wire mask

	ownedOverflow bool // storage may be shared by a copy of an owned request

	paramNames    []string // shared, not owned
	paramWords    [inlineParams]uint64
	paramKinds    [inlineParams]paramKind
	paramRefs     [inlineParams]payloadRef
	paramOverflow []binarySlot
	decimal       decimal.Decimal

	// The heterogeneous Go setter can keep one manual value inline.
	paramSlots [inlineObjects]any

	// Canonical binary request bytes are prepared once at the transport edge.
	// Gateways forward these slices directly without decoding and re-encoding.
	binaryRequest []byte
	paramOffset   int

	binaryPlan *binaryAPIPlan
}

const (
	defaultPageSize = 20
	maxPageSize     = 100
)

func (r *Request) applyBinaryListParams() {
	if i := r.paramIndex("page"); i >= 0 {
		if value, ok := r.intAt(i); ok && value > 0 {
			r.Page = int(value)
		}
	}
	if i := r.paramIndex("pageSize"); i >= 0 {
		r.pageSizeSet = true
		if value, ok := r.intAt(i); ok && value >= 0 && value <= maxPageSize {
			r.PageSize = int(value)
		}
	}
}

// ParseRequest reads an HTTP request body and extracts $api, $select, and params.
// MaxJSONBodySize uses the same public request default as Binary.
const MaxJSONBodySize = MaxRequestBodySize

var errInvalidJSONUTF8 = stderrors.New("invalid JSON: invalid UTF-8")

func ParseRequest(r *http.Request) (*Request, error) {
	return parseRequestLimit(r, MaxJSONBodySize)
}

func parseRequestLimit(r *http.Request, limit int) (*Request, error) {
	return parseRequestLimitBudget(r, limit, nil)
}

func parseRequestLimitBudget(r *http.Request, limit int, lease *receiveLease) (*Request, error) {
	defer r.Body.Close()
	if r.ContentLength > int64(limit) {
		return nil, fmt.Errorf("JSON body exceeds %d bytes limit: %w", limit, errRequestBodyTooLarge)
	}
	body, bp, err := readBodyLimitBudget(r.Body, limit, lease)
	if err != nil {
		if bp != nil {
			putBody(bp)
		}
		if stderrors.Is(err, errRequestBodyTooLarge) {
			return nil, fmt.Errorf("JSON body exceeds %d bytes limit: %w", limit, err)
		}
		return nil, fmt.Errorf("read body: %w", err)
	}
	defer putBody(bp)

	if len(body) == 0 {
		return nil, fmt.Errorf("empty request body")
	}
	// Parse names and opaque values together; reject invalid Unicode before it
	// can be replaced. The returned values own their bytes, not the pooled body.
	raw, err := jsonutil.ParseObject(body)
	if err != nil {
		if !utf8.Valid(body) {
			return nil, errInvalidJSONUTF8
		}
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	return parseRawRequest(raw)
}

// parseRawRequest takes ownership of raw on success. Callers must extract any
// transport metadata first and stop using raw once the request is returned.
// Failure leaves the envelope intact; values already own their input bytes.
func parseRawRequest(raw map[string]json.RawMessage) (*Request, error) {
	req := &Request{}

	// Extract $api
	apiRaw, ok := raw["$api"]
	if !ok {
		return nil, fmt.Errorf("missing $api field")
	}
	var err error
	if req.API, err = jsonutil.ParseString(apiRaw); err != nil {
		return nil, fmt.Errorf("$api must be a string")
	}
	if req.API == "" {
		return nil, fmt.Errorf("$api must not be empty")
	}

	// Extract $select (optional)
	if selRaw, ok := raw["$select"]; ok {
		selStr, err := jsonutil.ParseString(selRaw)
		if err != nil {
			return nil, fmt.Errorf("$select must be a string")
		}
		fields, err := selection.Parse(selStr)
		if err != nil {
			return nil, fmt.Errorf("$select: %w", err)
		}
		req.Select = fields
	}

	// Extract envelope controls. Pagination names remain ordinary Schema params.
	if err := req.parseListParams(raw); err != nil {
		return nil, err
	}

	// Reuse the owned envelope rather than allocate and populate a second map.
	for _, key := range reservedKeys {
		delete(raw, key)
	}
	req.Params = raw

	return req, nil
}

// parseListParams extracts $filters and $sorters from the request envelope.
func (req *Request) parseListParams(raw map[string]json.RawMessage) error {
	if filtersRaw, ok := raw["$filters"]; ok {
		filters, err := parseListObjects(filtersRaw, 1000, "op", filterMetadata)
		if err != nil {
			return fmt.Errorf("$filters: %w", err)
		}
		req.Filters = filters
		for i := range req.Filters {
			if req.Filters[i].Field == "" || filterOperatorID(req.Filters[i].Operator) == 0 {
				return fmt.Errorf("$filters[%d]: invalid field or operator", i)
			}
		}
	}
	if sortersRaw, ok := raw["$sorters"]; ok {
		sorters, err := parseListObjects(sortersRaw, 100, "order", sorterMetadata)
		if err != nil {
			return fmt.Errorf("$sorters: %w", err)
		}
		req.Sorters = sorters
		for i := range req.Sorters {
			if req.Sorters[i].Field == "" || (req.Sorters[i].Order != "asc" && req.Sorters[i].Order != "desc") {
				return fmt.Errorf("$sorters[%d]: invalid field or order", i)
			}
		}
	}
	req.Page = 1
	req.PageSize = defaultPageSize
	return nil
}

// parseJSONPagination runs only after the API's explicit pagination contract
// is known. Keep the original values available to typed parameter readers.
func (req *Request) parseJSONPagination() error {
	var err error
	if pageRaw, ok := req.Params["page"]; ok {
		if req.Page, err = parseJSONPageInteger(pageRaw); err != nil {
			return fmt.Errorf("page must be an integer")
		}
	}
	if psRaw, ok := req.Params["pageSize"]; ok {
		req.pageSizeSet = true
		if req.PageSize, err = parseJSONPageInteger(psRaw); err != nil {
			return fmt.Errorf("pageSize must be an integer")
		}
	}
	if req.Page < 1 {
		req.Page = 1
	}
	if req.PageSize < 0 || req.PageSize > maxPageSize {
		req.PageSize = defaultPageSize
	}
	// pageSize == 0 → return all (no pagination)
	return nil
}

// Pagination still uses Go int internally; never truncate on a 32-bit host.
func parseJSONPageInteger(raw []byte) (int, error) {
	value, err := jsonutil.ParseInt64(raw)
	if err != nil || int64(int(value)) != value {
		return 0, fmt.Errorf("expected an integer within platform range")
	}
	return int(value), nil
}

// ParamIsNull reports an explicit null in the request's original transport.
func (r *Request) ParamIsNull(name string) bool {
	if r.Params != nil {
		raw, ok := r.Params[name]
		return ok && bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
	}
	i := r.nameIndex(name)
	return i >= 0 && r.paramIsNull(i)
}

// ParamInt extracts an integer parameter. Returns 400 BadRequest on error.
// Binary mode uses typed slots; JSON mode reads a strict integer token.
func (r *Request) ParamInt(name string) (int64, error) {
	if r.Params == nil {
		if i := r.nameIndex(name); i >= 0 {
			if v, ok := r.intAt(i); ok {
				return v, nil
			}
		}
		return 0, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "missing"})
	}
	raw, ok := r.Params[name]
	if !ok {
		return 0, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "missing"})
	}
	v, err := jsonutil.ParseInt64(raw)
	if err != nil {
		return 0, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "must be an integer"})
	}
	return v, nil
}

// ParamString extracts a string parameter. Returns 400 BadRequest on error.
func (r *Request) ParamString(name string) (string, error) {
	if r.Params == nil {
		if i := r.nameIndex(name); i >= 0 {
			if sv, ok := r.textAt(i); ok {
				return sv, nil
			}
		}
		return "", errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "missing"})
	}
	raw, ok := r.Params[name]
	if !ok {
		return "", errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "missing"})
	}
	v, err := jsonutil.ParseString(raw)
	if err != nil {
		return "", errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "must be a string"})
	}
	return v, nil
}

// ParamDateTime extracts a time.Time parameter.
func (r *Request) ParamDateTime(name string) (time.Time, error) {
	if r.Params == nil {
		if i := r.nameIndex(name); i >= 0 {
			if slot := r.native(i); slot.kind&paramTimeFlag != 0 {
				return slot.timestamp(), nil
			}
			if v, ok := r.objectAt(i).(time.Time); ok {
				return v, nil
			}
		}
		return time.Time{}, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "missing"})
	}
	raw, ok := r.Params[name]
	if !ok {
		return time.Time{}, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "missing"})
	}
	t, err := jsonutil.ParseDateTime(raw)
	if err != nil {
		return time.Time{}, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "must be RFC3339 format"})
	}
	return t, nil
}

// ParamFloat extracts a float64 parameter. Returns 400 BadRequest on error.
func (r *Request) ParamFloat(name string) (float64, error) {
	if r.Params == nil {
		if i := r.nameIndex(name); i >= 0 {
			if slot := r.native(i); slot.kind == paramFloat {
				return math.Float64frombits(slot.word), nil
			}
			if v, ok := r.objectAt(i).(float64); ok {
				return v, nil
			}
		}
		return 0, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "missing"})
	}
	raw, ok := r.Params[name]
	if !ok {
		return 0, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "missing"})
	}
	v, err := jsonutil.ParseFloat64(raw)
	if err != nil {
		return 0, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "must be a number"})
	}
	return v, nil
}

// ParamBool extracts a boolean parameter. Returns 400 BadRequest on error.
func (r *Request) ParamBool(name string) (bool, error) {
	if r.Params == nil {
		if i := r.nameIndex(name); i >= 0 {
			if slot := r.native(i); slot.kind == paramBool {
				return slot.word != 0, nil
			}
			if v, ok := r.objectAt(i).(bool); ok {
				return v, nil
			}
		}
		return false, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "missing"})
	}
	raw, ok := r.Params[name]
	if !ok {
		return false, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "missing"})
	}
	v, err := jsonutil.ParseBool(raw)
	if err != nil {
		return false, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "must be a boolean"})
	}
	return v, nil
}

// ParamIntArray extracts an []int64 parameter. Returns 400 BadRequest on error.
func (r *Request) ParamIntArray(name string) ([]int64, error) {
	if r.Params == nil {
		if i := r.nameIndex(name); i >= 0 {
			if slot := r.native(i); slot.kind == paramInts {
				return intsColumn.get(slot), nil
			}
			if list, ok := r.objectAt(i).([]int64); ok {
				return list, nil
			}
			if v, ok := r.intAt(i); ok {
				return []int64{v}, nil
			}
		}
		return nil, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "missing"})
	}
	raw, ok := r.Params[name]
	if !ok {
		return nil, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "missing"})
	}
	v, err := jsonutil.ParseInt64Array(raw)
	if err != nil {
		return nil, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "must be an array of integers"})
	}
	return v, nil
}

// ParamStringArray extracts a []string parameter. Returns 400 BadRequest on error.
func (r *Request) ParamStringArray(name string) ([]string, error) {
	if r.Params == nil {
		if i := r.nameIndex(name); i >= 0 {
			if slot := r.native(i); slot.kind == paramStrings {
				return textsColumn.get(slot), nil
			}
			if list, ok := r.objectAt(i).([]string); ok {
				return list, nil
			}
			if v, ok := r.textAt(i); ok {
				return []string{v}, nil
			}
		}
		return nil, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "missing"})
	}
	raw, ok := r.Params[name]
	if !ok {
		return nil, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "missing"})
	}
	v, err := jsonutil.ParseStringArray(raw)
	if err != nil {
		return nil, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "must be an array of strings"})
	}
	return v, nil
}

// ParamUUIDArray extracts a []uuid.UUID parameter. Returns 400 BadRequest on error.
func (r *Request) ParamUUIDArray(name string) ([]uuid.UUID, error) {
	if r.Params == nil {
		if i := r.nameIndex(name); i >= 0 {
			if slot := r.native(i); slot.kind == paramUUIDs {
				return uuidsColumn.get(slot), nil
			}
			if list, ok := r.objectAt(i).([]uuid.UUID); ok {
				return list, nil
			}
			if v, ok := r.uuidAt(i); ok {
				return []uuid.UUID{v}, nil
			}
		}
		return nil, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "missing"})
	}
	raw, ok := r.Params[name]
	if !ok {
		return nil, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "missing"})
	}
	var reader jsonUUIDArrayReader
	value, err := jsonutil.ParseArray(raw, reader.parse)
	if err != nil {
		return nil, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "must be an array of UUIDs"})
	}
	return value, nil
}

// ParseArray has already validated this entire JSON value, including Unicode.
type jsonUUIDArrayReader struct{ scratch []byte }

func (r *jsonUUIDArrayReader) parse(raw []byte) (uuid.UUID, error) {
	if len(raw) >= 2 && raw[0] == '"' && bytes.IndexByte(raw, '\\') < 0 {
		return uuid.ParseBytes(raw[1 : len(raw)-1])
	}
	value, err := jsontext.AppendUnquote(r.scratch[:0], raw)
	if err != nil {
		return uuid.Nil, err
	}
	r.scratch = value
	return uuid.ParseBytes(value)
}

// ParamMessage returns the structured binary message prepared by the transport
// boundary. Local JSON handlers use ParamInput and generated JSON readers.
// present distinguishes an omitted optional parameter from an explicit null.
func (r *Request) ParamMessage(name string, optional, nullable bool) ([]byte, bool, error) {
	index, present, err := r.structuredIndex(name, optional, nullable)
	if index < 0 {
		return nil, present, err
	}
	if slot := r.native(index); slot.kind == paramMessage {
		return messageView.get(slot), true, nil
	}
	if v, ok := r.objectAt(index).(BinaryMessage); ok {
		return v, true, nil
	}
	return nil, true, invalidBinaryStructuredParam(name)
}

// ParamMessageArray returns structured Luxo list parameters without JSON conversion.
func (r *Request) ParamMessageArray(name string, optional, nullable bool) (BinaryMessages, bool, error) {
	index, present, err := r.structuredIndex(name, optional, nullable)
	if index < 0 {
		return nil, present, err
	}
	if slot := r.native(index); slot.kind == paramMessages {
		return BinaryMessages(messagesColumn.get(slot)), true, nil
	}
	if v, ok := r.objectAt(index).(BinaryMessages); ok {
		return v, true, nil
	}
	return nil, true, invalidBinaryStructuredParam(name)
}

func (r *Request) structuredIndex(name string, optional, nullable bool) (int, bool, error) {
	index := r.paramIndex(name)
	if index < 0 {
		if optional {
			return -1, false, nil
		}
		return -1, false, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "missing"})
	}
	if r.paramIsNull(index) {
		if !nullable {
			return -1, true, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "must not be null"})
		}
		return -1, true, nil
	}
	return index, true, nil
}

func invalidBinaryStructuredParam(name string) error {
	return errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "invalid binary message"})
}

// InvalidParam converts a generated codec failure into a client-safe parameter error.
func InvalidParam(name string, cause error) error {
	detail := "invalid binary message"
	if cause != nil {
		detail = cause.Error()
	}
	return errors.BadRequest.
		WithData(errors.ParamError{Param: name, Error: detail}).
		WithCause(cause)
}

// SetBinaryParams configures binary mode param storage.
// Small parameter lists use inline storage; larger lists allocate overflow slots.
func (r *Request) SetBinaryParams(names []string, count int) {
	r.clearPreparedJSON()
	r.Params = nil
	r.paramNames = names[:min(max(count, 0), len(names))]
	r.allocateParamOverflow(len(r.paramNames))
	r.ownedOverflow = len(r.paramOverflow) > 0
}

// SetParamSlot sets a param value by index (binary mode).
// If a slot already has a value, repeated calls accumulate into a slice.
// This supports array params encoded as repeated field IDs (e.g. batchLoad keys).
func (r *Request) SetParamSlot(index int, value any) {
	if uint(index) < inlineParams && value != nil && r.paramKinds[index] <= paramObject {
		if r.paramSlots[0] == nil {
			r.markParamPresent(index)
			r.paramSlots[0] = value
			return
		}
		if r.paramKinds[index] != paramObject {
			switch v := value.(type) {
			case string:
				r.storeText(index, v)
				return
			case int64:
				r.paramKinds[index], r.paramWords[index] = paramInt, uint64(v)
				return
			case time.Duration:
				r.paramKinds[index], r.paramWords[index] = paramDuration, uint64(v)
				return
			case float64:
				r.paramKinds[index], r.paramWords[index] = paramFloat, math.Float64bits(v)
				return
			case bool:
				r.paramKinds[index] = paramBool
				if v {
					r.paramWords[index] = 1
				}
				return
			}
		}
	}
	r.updateParamSlot(index, value)
}

func (r *Request) updateParamSlot(index int, value any) {
	if index < 0 || index >= inlineParams+len(r.paramOverflow) {
		return
	}
	slot := r.native(index)
	if value != nil && slot.kind > paramNull {
		value = appendParamValue(r.paramValue(index), value)
	}
	if slot.kind == paramDecimal && slot.ref == (payloadRef{}) {
		r.decimal = decimal.Decimal{}
	}
	// Manual construction can initialize a wide argument list in place.
	// Replacing a prepared value must not edit another copy of the request.
	if index >= inlineParams && (slot.kind != paramEmpty || r.binaryRequest != nil) {
		r.paramOverflow = slices.Clone(r.paramOverflow)
		r.ownedOverflow = true
	}
	r.storeObject(index, value)
}

func appendParamValue(existing, value any) any {
	switch ev := existing.(type) {
	case int64:
		if iv, ok := value.(int64); ok {
			return []int64{ev, iv}
		}
	case []int64:
		if iv, ok := value.(int64); ok {
			return append(ev, iv)
		}
	case string:
		if sv, ok := value.(string); ok {
			return []string{ev, sv}
		}
	case []string:
		if sv, ok := value.(string); ok {
			return append(ev, sv)
		}
	}
	return value
}

// HasParam checks if a parameter exists (supports both JSON and binary mode).
func (r *Request) HasParam(name string) bool {
	if r.Params == nil {
		return r.paramIndex(name) >= 0
	}
	_, ok := r.Params[name]
	return ok
}

// BinaryRequest returns the canonical Luxo request body.
func (r *Request) BinaryRequest() []byte {
	return r.binaryRequest
}

// BinaryParams returns the canonical parameter fields including the end marker.
func (r *Request) BinaryParams() []byte {
	return r.binaryRequest[r.paramOffset:]
}

// HasSeparateWireMask reports whether FieldMask contains a decoded or
// expanded projection. A local JSON call has no forwarding frame.
// Equal mask lengths do not imply the same selection.
func (r *Request) HasSeparateWireMask() bool { return r.maskExpanded }

// WireFieldMask returns the original mask of a canonical request prepared for
// forwarding. Internal batch requests may retain their compact LRPC mask.
func (r *Request) WireFieldMask() []byte {
	if !r.maskExpanded {
		return r.FieldMask
	}
	_, apiBytes := codec.ReadVarint(r.binaryRequest, 0)
	length, sizeBytes := codec.ReadVarint(r.binaryRequest, apiBytes)
	start := apiBytes + sizeBytes
	end := start + int(length)
	// A borrowed mask must not expose parameter bytes as spare capacity.
	return r.binaryRequest[start:end:end]
}
