package api

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"sync"

	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/jsonutil"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

func (r *APIRegistry) prepareJSONRequest(req *Request) error {
	var wire []byte
	if req.HasSeparateWireMask() {
		wire = req.WireFieldMask()
	}
	return r.prepareJSONRequestWithMask(req, wire)
}

func (r *APIRegistry) prepareJSONRequestWithMask(req *Request, wire []byte) error {
	req.clearPreparedJSON()
	apiID, registered := r.nameToID[req.API]
	if !registered {
		return nil
	}
	definition := r.apiDefinition(req.API)
	if err := prepareJSONControls(req, definition); err != nil {
		return err
	}
	params, err := r.encodeJSONRequestParams(req, definition)
	if err != nil {
		req.clearPreparedJSON()
		return err
	}
	mask := wire
	if mask == nil {
		mask = req.FieldMask
	}
	var header [20]byte
	prefix := codec.AppendVarint(header[:0], uint64(apiID))
	prefix = codec.AppendVarint(prefix, uint64(len(mask)))
	paramOffset := len(prefix) + len(mask)
	size := paramOffset + len(params)
	// Only a fresh, owned wire mask has spare capacity. Shift its bytes
	// before writing the header, since the source and destination may overlap.
	request := wire
	if cap(request) < size {
		request = make([]byte, size)
	} else {
		request = request[:size]
	}
	copy(request[len(prefix):], mask)
	copy(request, prefix)
	copy(request[paramOffset:], params)
	req.binaryRequest = request
	req.binaryParams = request[paramOffset:]
	req.maskExpanded = wire != nil
	return nil
}

func prepareJSONControls(req *Request, definition *schema.API) error {
	if field := rejectedQueryControl(definition, len(req.Filters), len(req.Sorters)); field != "" {
		return queryControlError(definition, field)
	}
	if definition == nil || !definition.Paginated {
		return nil
	}
	if err := req.parseJSONPagination(); err != nil {
		return err
	}
	applyPaginationDefaults(req, definition)
	return nil
}

func (r *APIRegistry) encodeJSONRequestParams(req *Request, definition *schema.API) ([]byte, error) {
	meta := r.paramOrder[req.API]

	if err := validateKnownJSONParams(req, meta); err != nil {
		return nil, err
	}
	var enc codec.Encoder
	for i := range meta {
		value, present, err := r.jsonParamValue(req, meta[i])
		if err != nil {
			return nil, err
		}
		if !present {
			continue
		}
		if err := encodeBinaryParam(&enc, meta[i], value); err != nil {
			return nil, err
		}
		if meta[i].Type == "Model" {
			if req.paramNames == nil {
				req.paramNames = r.paramNames[req.API]
				req.paramCount = len(meta)
				req.allocateParamOverflow(len(meta))
			}
			*req.paramSlot(i) = value
			req.markParamPresent(i)
		}
	}
	if len(req.Filters) > 0 {
		if err := writeBinaryFilters(&enc, req.Filters); err != nil {
			return nil, err
		}
	}
	if len(req.Sorters) > 0 {
		if err := writeBinarySorters(&enc, req.Sorters); err != nil {
			return nil, err
		}
	}
	enc.WriteEnd()
	if err := validateRequiredParams(req, definition); err != nil {
		return nil, err
	}
	return enc.Bytes(), nil
}

func validateKnownJSONParams(req *Request, meta []ParamMeta) error {
	for name := range req.Params {
		known := false
		for i := range meta {
			if meta[i].Name == name {
				known = true
				break
			}
		}
		if !known {
			return fmt.Errorf("unknown parameter %q for API %s", name, req.API)
		}
	}
	return nil
}

func (r *APIRegistry) jsonParamValue(req *Request, meta ParamMeta) (any, bool, error) {
	raw, present := req.Params[meta.Name]
	if !present {
		return nil, false, nil
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, true, nil
	}
	if meta.Type == "Bytes" {
		return decodeJSONBytesParam(raw, meta)
	}
	if meta.Type == "Model" || meta.Type == "Sealed" {
		return r.jsonStructuredParam(raw, meta)
	}
	if meta.Type == "Int" || meta.Type == "Duration" {
		value, err := decodeJSONIntegerParam(raw, meta)
		return value, err == nil, err
	}
	if meta.Type == "Float" {
		value, err := decodeJSONFloatParam(raw, meta)
		return value, err == nil, err
	}
	if meta.Type == "JSON" {
		return raw, true, nil
	}
	return decodeJSONTypedParam(raw, meta)
}

func (r *APIRegistry) jsonStructuredParam(raw json.RawMessage, meta ParamMeta) (any, bool, error) {
	if r.schema == nil {
		return nil, false, fmt.Errorf("param %s: structured schema unavailable", meta.Name)
	}
	if !meta.IsList {
		message, err := r.schema.JSONToBinary(meta.TypeName, raw)
		if err != nil {
			return nil, false, fmt.Errorf("param %s: %w", meta.Name, err)
		}
		return BinaryMessage(message), true, nil
	}
	values, err := jsonutil.ParseRawArray(raw, codec.MaxArrayElements)
	if err != nil {
		return nil, false, fmt.Errorf("param %s: expected structured array: %w", meta.Name, err)
	}
	messages := make(BinaryMessages, len(values))
	for i := range values {
		message, err := r.schema.JSONToBinary(meta.TypeName, values[i])
		if err != nil {
			return nil, false, fmt.Errorf("param %s[%d]: %w", meta.Name, i, err)
		}
		messages[i] = message
	}
	return messages, true, nil
}

// Parse the original decimal tokens without reflection or float64 intermediates.
func decodeJSONIntegerParam(raw []byte, meta ParamMeta) (any, error) {
	if !meta.IsList {
		value, err := jsonutil.ParseInt64(raw)
		if err != nil {
			return nil, fmt.Errorf("param %s: %w", meta.Name, err)
		}
		return value, nil
	}
	raw = bytes.Trim(raw, " \t\r\n")
	if len(raw) < 2 || raw[0] != '[' || raw[len(raw)-1] != ']' {
		return nil, fmt.Errorf("param %s: expected an integer array", meta.Name)
	}
	body := bytes.Trim(raw[1:len(raw)-1], " \t\r\n")
	if len(body) == 0 {
		return []int64{}, nil
	}
	count := bytes.Count(body, []byte{','}) + 1
	if count > codec.MaxArrayElements {
		return nil, fmt.Errorf("param %s: array size %d exceeds limit %d", meta.Name, count, codec.MaxArrayElements)
	}
	values := make([]int64, 0, count)
	for token := range bytes.SplitSeq(body, []byte{','}) {
		value, err := jsonutil.ParseInt64(token)
		if err != nil {
			return nil, fmt.Errorf("param %s[%d]: %w", meta.Name, len(values), err)
		}
		values = append(values, value)
	}
	return values, nil
}

// Metadata identifies the JSON category before reading it. In particular,
// DateTime must not pass through float64 and become a numeric Unix timestamp.
func decodeJSONTypedParam(raw []byte, meta ParamMeta) (any, bool, error) {
	var value any
	var err error
	switch meta.Type {
	case "String", "Enum", "DateTime", "UUID", "Decimal":
		if meta.IsList {
			value, err = jsonutil.ParseStringArrayLimit(raw, codec.MaxArrayElements)
		} else {
			value, err = jsonutil.ParseString(raw)
		}
	case "Boolean":
		if meta.IsList {
			value, err = decodeJSONBoolList(raw)
		} else {
			value, err = jsonutil.ParseBool(raw)
		}
	default:
		return nil, false, fmt.Errorf("param %s: unknown type %s", meta.Name, meta.Type)
	}
	if err != nil {
		return nil, false, fmt.Errorf("param %s: invalid %s: %w", meta.Name, meta.Type, err)
	}
	return value, true, nil
}

func decodeJSONBoolList(raw []byte) ([]any, error) {
	count := 0
	return jsonutil.ParseArray(raw, func(value []byte) (any, error) {
		if count == codec.MaxArrayElements {
			return nil, fmt.Errorf("array size exceeds limit %d", codec.MaxArrayElements)
		}
		count++
		parsed, err := jsonutil.ParseBool(value)
		return parsed, err
	})
}

func decodeJSONBytesParam(raw json.RawMessage, meta ParamMeta) (any, bool, error) {
	if !meta.IsList {
		value, err := jsonutil.ParseBase64(raw)
		if err != nil {
			return nil, false, fmt.Errorf("param %s: expected base64 bytes: %w", meta.Name, err)
		}
		return value, true, nil
	}
	values, err := jsonutil.ParseBase64Array(raw, codec.MaxArrayElements)
	if err != nil {
		return nil, false, fmt.Errorf("param %s: expected a list of base64 bytes: %w", meta.Name, err)
	}
	return values, true, nil
}

func decodeJSONFloatParam(raw []byte, meta ParamMeta) (any, error) {
	if !meta.IsList {
		value, err := jsonutil.ParseFloat64(raw)
		if err != nil {
			return nil, fmt.Errorf("param %s: %w", meta.Name, err)
		}
		return value, nil
	}
	raw = bytes.Trim(raw, " \t\r\n")
	if len(raw) < 2 || raw[0] != '[' || raw[len(raw)-1] != ']' {
		return nil, fmt.Errorf("param %s: expected a number array", meta.Name)
	}
	body := bytes.Trim(raw[1:len(raw)-1], " \t\r\n")
	if len(body) == 0 {
		return []any{}, nil
	}
	count := bytes.Count(body, []byte{','}) + 1
	if count > codec.MaxArrayElements {
		return nil, fmt.Errorf("param %s: array size exceeds limit %d", meta.Name, codec.MaxArrayElements)
	}
	values := make([]any, 0, count)
	for token := range bytes.SplitSeq(body, []byte{','}) {
		value, err := jsonutil.ParseFloat64(token)
		if err != nil {
			return nil, fmt.Errorf("param %s[%d]: %w", meta.Name, len(values), err)
		}
		values = append(values, value)
	}
	return values, nil
}

type rawJSONArrayDecoder struct {
	input   bytes.Buffer
	decoder jsontext.Decoder
}

var rawJSONArrayDecoders = sync.Pool{New: func() any { return new(rawJSONArrayDecoder) }}

func acquireRawJSONArrayDecoder(raw []byte) *rawJSONArrayDecoder {
	reader := rawJSONArrayDecoders.Get().(*rawJSONArrayDecoder)
	reader.input = *bytes.NewBuffer(raw)
	reader.decoder.Reset(&reader.input, jsontext.AllowDuplicateNames(true))
	return reader
}

func (reader *rawJSONArrayDecoder) reset() {
	// Reset both owners so the pool never keeps the request's backing storage.
	reader.input = bytes.Buffer{}
	reader.decoder.Reset(&reader.input)
}

func releaseRawJSONArrayDecoder(reader *rawJSONArrayDecoder) {
	reader.reset()
	rawJSONArrayDecoders.Put(reader)
}

// Already-separated documents need no interface slice or JSON round trip.
func encodeJSONDocuments(enc *codec.Encoder, meta ParamMeta, documents []json.RawMessage) error {
	if len(documents) > codec.MaxArrayElements {
		return fmt.Errorf("param %s: array size exceeds limit %d", meta.Name, codec.MaxArrayElements)
	}
	enc.WriteVarint(uint64(len(documents))) // Validated above before writing any elements.
	for index, document := range documents {
		if !jsonutil.ValidUTF8JSON(document) {
			return fmt.Errorf("param %s[%d]: invalid JSON", meta.Name, index)
		}
		enc.WriteBytes(document)
	}
	return nil
}

// Preserve opaque JSON tokens while requiring valid Unicode in keys and values.
// No numeric conversion, reflection, or per-element JSON marshaling is needed.
func encodeRawJSONArray(enc *codec.Encoder, meta ParamMeta, raw []byte) error {
	reader := acquireRawJSONArrayDecoder(raw)
	defer releaseRawJSONArrayDecoder(reader)
	dec := &reader.decoder
	start, err := dec.ReadToken()
	if err != nil || start.Kind() != '[' {
		return fmt.Errorf("param %s: expected a JSON array", meta.Name)
	}
	var small [8][]byte
	values := small[:0]
	for dec.PeekKind() != ']' {
		value, err := dec.ReadValue()
		if err != nil {
			return fmt.Errorf("param %s[%d]: invalid JSON: %w", meta.Name, len(values), err)
		}
		if !jsonutil.WithinJSONDepth(value) {
			return fmt.Errorf("param %s[%d]: JSON nesting exceeds %d levels", meta.Name, len(values), jsonutil.MaxJSONDepth)
		}
		if len(values) == codec.MaxArrayElements {
			return fmt.Errorf("param %s: array size exceeds limit %d", meta.Name, codec.MaxArrayElements)
		}
		// ReadValue is borrowed until the next decoder call. Retain a slice of
		// the immutable request instead, identified by the consumed byte range.
		end := int(dec.InputOffset())
		values = append(values, raw[end-len(value):end])
	}
	// PeekKind validated the closing delimiter. Only that delimiter and JSON
	// whitespace may remain; do not parse or ignore a second top-level value.
	if !bytes.Equal(bytes.Trim(raw[dec.InputOffset():], " \t\r\n"), []byte("]")) {
		return fmt.Errorf("param %s: unexpected data after JSON array", meta.Name)
	}
	enc.WriteVarint(uint64(len(values))) // The parsing loop already enforced MaxArrayElements.
	for _, value := range values {
		enc.WriteBytes(value)
	}
	return nil
}
