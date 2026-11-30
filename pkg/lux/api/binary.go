package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"math/bits"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/light-speak/luxo/pkg/lux"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/datetime"
	"github.com/light-speak/luxo/pkg/lux/jsonutil"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/lux/selection"
)

// APIRegistry maps API IDs (from luxo.lock) to handler names and param metadata.
// Built at startup by RegisterHandlers, used for binary protocol routing.
type APIRegistry struct {
	binaryPlans map[int]*binaryAPIPlan
	idToName    map[int]string
	nameToID    map[string]int
	paramOrder  map[string][]ParamMeta
	paramNames  map[string][]string // static name lists for zero-alloc param lookup
	schema      *schema.Schema
}

// SetSchema validates return metadata during startup before replacing it.
// Finish all registration before serving requests; online mutation is unsupported.
func (r *APIRegistry) SetSchema(s *schema.Schema) error {
	if err := s.Prepare(); err != nil {
		return err
	}
	r.schema = s
	r.rebuildBinaryPlans()
	return nil
}

// ParamMeta describes an API parameter for binary decoding.
type ParamMeta struct {
	Name     string
	Type     string // "Int", "Float", "String", "Boolean", etc.
	TypeName string // declared type name for Model parameters
	FieldID  int    // from luxo.lock
	IsList   bool   // true for [T] params
	Nullable bool   // true when the value is prefixed by null/present marker
}

// BinaryMessage is one length-delimited structured Luxo value.
type BinaryMessage []byte

// BinaryMessages is a list of length-delimited structured Luxo values.
type BinaryMessages [][]byte

const maxFieldMaskSize = 10 * 1024 // Entire encoded selection tree, not the per-level field ID limit.

const (
	// BinaryFiltersFieldID and BinarySortersFieldID are reserved request TLV
	// field IDs for list controls. User parameter IDs must remain below them.
	BinaryFiltersFieldID = codec.FiltersFieldID
	BinarySortersFieldID = codec.SortersFieldID
)

var filterOperators = [...]string{
	"", "eq", "ne", "gt", "gte", "lt", "lte", "contains", "startswith", "endswith", "match",
}

// NewAPIRegistry creates an empty registry.
func NewAPIRegistry() *APIRegistry {
	return &APIRegistry{
		idToName:   make(map[int]string),
		nameToID:   make(map[string]int),
		paramOrder: make(map[string][]ParamMeta),
		paramNames: make(map[string][]string),
	}
}

// NameByID returns the API name for a given ID.
func (r *APIRegistry) NameByID(id int) (string, bool) {
	name, ok := r.idToName[id]
	return name, ok
}

// IDByName returns the API ID for a given name.
func (r *APIRegistry) IDByName(name string) (int, bool) {
	id, ok := r.nameToID[name]
	return id, ok
}

// ParamOrder returns param metadata for an API (used by RPC server).
// The returned slice is read-only and remains owned by the registry.
func (r *APIRegistry) ParamOrder(name string) []ParamMeta {
	return r.paramOrder[name]
}

// ParamNames returns the static param name list for an API (used by RPC server).
// The returned slice is read-only and remains owned by the registry.
func (r *APIRegistry) ParamNames(name string) []string {
	return r.paramNames[name]
}

// ParseBinaryRequest decodes a Luxo binary request into a Request struct.
// Wire format:
//
//	[API ID varint] [Field Mask length varint] [Field Mask bytes] [Params...]
//	Params: [fieldID varint] [value] ... [0x00 terminator]
//
// Params are decoded into typed slots; structured values retain their message bytes.
func (r *APIRegistry) ParseBinaryRequest(body []byte) (*Request, error) {
	req := new(Request)
	if err := r.ParseBinaryRequestInto(body, req); err != nil {
		return nil, err
	}
	return req, nil
}

// ParseBinaryRequestInto decodes a binary request into reusable storage.
// The destination is reset before decoding so pooled requests cannot leak state.
func (r *APIRegistry) ParseBinaryRequestInto(body []byte, req *Request) error {
	if req == nil {
		return fmt.Errorf("nil binary request destination")
	}
	*req = Request{}
	if len(body) == 0 {
		return fmt.Errorf("empty binary request")
	}
	plan, fields, fieldMask, off, err := r.parseBinaryHeader(body)
	if err != nil {
		return err
	}

	// Inline decode params into Request.paramSlots — zero map allocation
	paramMeta := plan.params
	req.API = plan.name
	req.binaryPlan = plan
	req.Select = fields
	req.Page = 1
	req.PageSize = defaultPageSize
	req.BinaryMode = true
	req.FieldMask = fieldMask
	req.paramNames = plan.names
	req.paramCount = len(paramMeta)
	req.allocateParamOverflow(len(paramMeta))
	decoder := binaryParamDecoder{req: req, buf: body[off:], meta: paramMeta, lookup: &plan.lookup}
	if err := decoder.decode(); err != nil {
		return err
	}
	definition := plan.definition
	if definition != nil && definition.Paginated {
		req.applyBinaryListParams()
	}
	applyPaginationDefaults(req, definition)
	if err := validateRequiredParams(req, definition); err != nil {
		return err
	}
	req.binaryRequest = body
	req.binaryParams = body[off:]

	return nil
}

func (r *APIRegistry) prepareJSONRequest(req *Request) error {
	req.clearPreparedJSON()
	apiID, registered := r.nameToID[req.API]
	if !registered {
		return nil
	}
	definition := r.apiDefinition(req.API)
	if err := prepareJSONPagination(req, definition); err != nil {
		return err
	}
	params, err := r.encodeJSONRequestParams(req, definition)
	if err != nil {
		req.clearPreparedJSON()
		return err
	}
	request := make([]byte, 0, 20+len(req.FieldMask)+len(params))
	request = codec.AppendVarint(request, uint64(apiID))
	request = codec.AppendVarint(request, uint64(len(req.FieldMask)))
	request = append(request, req.FieldMask...)
	paramOffset := len(request)
	request = append(request, params...)
	req.binaryRequest = request
	req.binaryParams = request[paramOffset:]
	return nil
}

func (r *APIRegistry) apiDefinition(name string) *schema.API {
	if r.schema == nil {
		return nil
	}
	return r.schema.APIs[name]
}

func applyPaginationDefaults(req *Request, definition *schema.API) {
	if definition == nil || !definition.Paginated || req.pageSizeSet {
		return
	}
	pageSize := definition.DefaultPageSize
	if pageSize <= 0 || pageSize > maxPageSize {
		pageSize = defaultPageSize
	}
	req.PageSize = pageSize
}

func prepareJSONPagination(req *Request, definition *schema.API) error {
	if definition == nil || !definition.Paginated {
		return nil
	}
	return preparePaginatedJSON(req, definition)
}

// Keep the schema predicate inlineable for ordinary JSON requests.
func preparePaginatedJSON(req *Request, definition *schema.API) error {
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

func validateRequiredParams(req *Request, definition *schema.API) error {
	if definition == nil {
		return nil
	}
	for i := range definition.Params {
		param := &definition.Params[i]
		if !param.HasDefault && !req.HasParam(param.Name) {
			return fmt.Errorf("param %s: missing", param.Name)
		}
	}
	return nil
}

func (r *APIRegistry) parseBinaryHeader(body []byte) (*binaryAPIPlan, []*selection.Field, []byte, int, error) {
	apiID, n := codec.ReadVarint(body, 0)
	if n <= 0 {
		return nil, nil, nil, 0, fmt.Errorf("invalid API ID varint")
	}
	if apiID == 0 || apiID > codec.MaxAPIID {
		return nil, nil, nil, 0, fmt.Errorf("API ID %d is outside 1..%d", apiID, codec.MaxAPIID)
	}
	plan, ok := r.binaryPlans[int(apiID)]
	if !ok {
		return nil, nil, nil, 0, fmt.Errorf("unknown API ID: %d", apiID)
	}
	maskLen, consumed := codec.ReadVarint(body, n)
	if consumed <= 0 {
		return nil, nil, nil, 0, fmt.Errorf("invalid field mask length")
	}
	off := n + consumed
	if maskLen == 0 {
		return plan, nil, nil, off, nil
	}
	if maskLen > maxFieldMaskSize {
		return nil, nil, nil, 0, fmt.Errorf("field mask size %d exceeds limit %d", maskLen, maxFieldMaskSize)
	}
	if maskLen > uint64(len(body)) {
		return nil, nil, nil, 0, fmt.Errorf("field mask length overflow")
	}
	maskEnd := off + int(maskLen)
	if maskEnd > len(body) {
		return nil, nil, nil, 0, fmt.Errorf("field mask exceeds body")
	}
	mask := body[off:maskEnd]
	if _, _, valid := codec.SplitSelectionMask(mask); !valid {
		return nil, nil, nil, 0, fmt.Errorf("invalid recursive field mask")
	}
	fields, err := r.decodeFieldMask(plan.name, mask)
	return plan, fields, mask, maskEnd, err
}

type binaryParamDecoder struct {
	lookup     *binaryParamLookup
	req        *Request
	buf        []byte
	meta       []ParamMeta
	off        int
	filtersSet bool
	sortersSet bool
}

func (d *binaryParamDecoder) decode() error {
	for d.off < len(d.buf) {
		fieldID, err := d.readFieldID()
		if err != nil {
			return err
		}
		if fieldID == 0 {
			if d.off != len(d.buf) {
				return fmt.Errorf("trailing bytes after param terminator")
			}
			return nil
		}
		if err := d.decodeField(fieldID); err != nil {
			return err
		}
	}
	return fmt.Errorf("missing param terminator")
}

func (d *binaryParamDecoder) readFieldID() (uint64, error) {
	fieldID, n := codec.ReadVarint(d.buf, d.off)
	if n < 0 {
		return 0, fmt.Errorf("param field ID varint overflow")
	}
	if n == 0 {
		return 0, fmt.Errorf("truncated param field ID")
	}
	if fieldID > codec.SortersFieldID {
		return 0, fmt.Errorf("param field ID %d exceeds protocol limit", fieldID)
	}
	d.off += n
	return fieldID, nil
}

func (d *binaryParamDecoder) decodeField(fieldID uint64) error {
	switch fieldID {
	case BinaryFiltersFieldID:
		return d.decodeFilters()
	case BinarySortersFieldID:
		return d.decodeSorters()
	default:
		return d.decodeParam(fieldID)
	}
}

func (d *binaryParamDecoder) decodeFilters() error {
	if d.filtersSet {
		return fmt.Errorf("duplicate binary filters field")
	}
	filters, consumed, err := readBinaryFilters(d.buf, d.off)
	if err != nil {
		return err
	}
	d.req.Filters = filters
	d.off += consumed
	d.filtersSet = true
	return nil
}

func (d *binaryParamDecoder) decodeSorters() error {
	if d.sortersSet {
		return fmt.Errorf("duplicate binary sorters field")
	}
	sorters, consumed, err := readBinarySorters(d.buf, d.off)
	if err != nil {
		return err
	}
	d.req.Sorters = sorters
	d.off += consumed
	d.sortersSet = true
	return nil
}

func (d *binaryParamDecoder) decodeParam(fieldID uint64) error {
	paramIndex := d.lookup.find(int(fieldID))
	if paramIndex < 0 {
		return fmt.Errorf("unknown param field ID %d for API %s", fieldID, d.req.API)
	}
	meta := &d.meta[paramIndex]
	if d.req.paramPresent(paramIndex) {
		return fmt.Errorf("duplicate param field ID %d for API %s", fieldID, d.req.API)
	}
	d.req.markParamPresent(paramIndex)
	if meta.Nullable {
		present, consumed := codec.ReadNullable(d.buf, d.off)
		if consumed == 0 {
			return fmt.Errorf("param %s: invalid nullable marker", meta.Name)
		}
		d.off += consumed
		if !present {
			d.req.markParamNull(paramIndex)
			return nil
		}
	}
	value, consumed, err := readBinaryParam(d.buf, d.off, *meta)
	if err != nil {
		return err
	}
	d.off += consumed
	if value == nil {
		d.req.markParamNull(paramIndex)
		return nil
	}
	*d.req.paramSlot(paramIndex) = value
	return nil
}

func (r *APIRegistry) decodeFieldMask(apiName string, mask []byte) ([]*selection.Field, error) {
	if r.schema == nil {
		return nil, nil
	}
	apiMeta := r.schema.APIs[apiName]
	if apiMeta == nil || apiMeta.ReturnType == "" {
		return nil, nil
	}
	model := r.schema.SelectionModel(apiMeta.ReturnType)
	return decodeFieldMask(mask, model, r.schema, 0)
}

// decodeFieldMask converts a recursive binary selection mask to a selection tree.
func decodeFieldMask(mask []byte, model *schema.Model, schemas *schema.Schema, depth int) ([]*selection.Field, error) {
	if model == nil {
		return nil, nil
	}
	if depth >= codec.MaxSelectionDepth {
		return nil, fmt.Errorf("field mask depth exceeds 32")
	}
	fieldMask, children, ok := codec.SplitSelectionMask(mask)
	if !ok {
		return nil, fmt.Errorf("invalid field mask for %s", model.Name)
	}
	count := countFieldMaskBits(fieldMask)
	if count > len(model.Fields) {
		return nil, fmt.Errorf("field mask for %s contains an unknown field ID", model.Name)
	}
	if count == 1 && len(children) == 0 {
		// A validated canonical bitmap ends in a nonzero byte.
		last := len(fieldMask) - 1
		id := last*8 + bits.TrailingZeros8(fieldMask[last]) + 1
		return allocateSingleSelectedField(model, id)
	}
	// Only nested selections need an ID index; scalar-only masks never use it.
	var selectedByID map[int]*selection.Field
	if len(children) > 0 {
		selectedByID = make(map[int]*selection.Field)
	}
	fields, err := allocateSelectedFields(fieldMask, count, model, selectedByID)
	if err != nil {
		return nil, err
	}
	for off := 0; off < len(children); {
		fieldID, n := codec.ReadVarint(children, off)
		off += n
		length, n := codec.ReadVarint(children, off)
		off += n
		end := off + int(length)
		field := model.FieldByID(int(fieldID))
		selected := selectedByID[int(fieldID)]
		if field == nil || selected == nil || (!field.Relation && field.Type != schema.FieldSealed) {
			return nil, fmt.Errorf("field mask child %d is not a selected relation on %s", fieldID, model.Name)
		}
		nested := schemas.SelectionModel(field.TypeName)
		if nested == nil {
			return nil, fmt.Errorf("field mask nested type %q is not registered", field.TypeName)
		}
		nestedFields, err := decodeFieldMask(children[off:end], nested, schemas, depth+1)
		if err != nil {
			return nil, err
		}
		selected.Children = nestedFields
		off = end
	}
	return fields, nil
}

func allocateSelectedFields(mask []byte, count int, model *schema.Model, relations map[int]*selection.Field) ([]*selection.Field, error) {
	// Each request owns one contiguous node block and its pointer view. Neither
	// the registered schema nor another decoded tree shares mutable nodes.
	nodes := make([]selection.Field, count)
	fields := make([]*selection.Field, 0, count)
	for i := range model.Fields {
		field := &model.Fields[i]
		if !codec.FieldMaskHas(mask, field.ID) {
			continue
		}
		if len(fields) == count {
			return nil, fmt.Errorf("field mask for %s matches duplicate schema field IDs", model.Name)
		}
		selected := &nodes[len(fields)]
		selected.Name = field.Name
		if field.Relation || field.Type == schema.FieldSealed {
			selected.Children = []*selection.Field{}
			if relations != nil {
				relations[field.ID] = selected
			}
		}
		fields = append(fields, selected)
	}
	if len(fields) != count {
		return nil, fmt.Errorf("field mask for %s contains an unknown field ID", model.Name)
	}
	return fields, nil
}

func allocateSingleSelectedField(model *schema.Model, id int) ([]*selection.Field, error) {
	var match *schema.Field
	for i := range model.Fields {
		field := &model.Fields[i]
		if field.ID != id {
			continue
		}
		if match != nil {
			return nil, fmt.Errorf("field mask for %s matches duplicate schema field IDs", model.Name)
		}
		match = field
	}
	if match == nil {
		return nil, fmt.Errorf("field mask for %s contains an unknown field ID", model.Name)
	}
	field := &selection.Field{Name: match.Name}
	if match.Relation || match.Type == schema.FieldSealed {
		field.Children = []*selection.Field{}
	}
	return []*selection.Field{field}, nil
}

func countFieldMaskBits(mask []byte) int {
	count := 0
	for _, value := range mask {
		count += bits.OnesCount8(value)
	}
	return count
}

// EncodeBinaryRequest creates a canonical Luxo binary request. JSON values must
// be json.RawMessage documents (or document lists), not arbitrary Go objects.
func EncodeBinaryRequest(apiID int, fieldMask []byte, params map[string]any, paramMeta []ParamMeta) ([]byte, error) {
	if apiID <= 0 || apiID > codec.MaxAPIID {
		return nil, fmt.Errorf("invalid API ID %d", apiID)
	}
	if len(fieldMask) > maxFieldMaskSize {
		return nil, fmt.Errorf("field mask size %d exceeds limit %d", len(fieldMask), maxFieldMaskSize)
	}
	if len(fieldMask) > 0 {
		if _, _, valid := codec.SplitSelectionMask(fieldMask); !valid {
			return nil, fmt.Errorf("invalid recursive field mask")
		}
	}
	var buf []byte
	buf = codec.AppendVarint(buf, uint64(apiID))
	buf = codec.AppendVarint(buf, uint64(len(fieldMask)))
	buf = append(buf, fieldMask...)

	enc := codec.NewEncoder(buf)
	known := make(map[string]struct{}, len(paramMeta))
	for _, meta := range paramMeta {
		if meta.FieldID <= 0 {
			return nil, fmt.Errorf("param %s: invalid field ID %d", meta.Name, meta.FieldID)
		}
		if meta.FieldID >= BinaryFiltersFieldID {
			return nil, fmt.Errorf("param %s: field ID %d is reserved", meta.Name, meta.FieldID)
		}
		known[meta.Name] = struct{}{}
		v, ok := params[meta.Name]
		if !ok {
			continue
		}
		if err := encodeBinaryParam(&enc, meta, v); err != nil {
			return nil, err
		}
	}
	if value, ok := params["$filters"]; ok {
		filters, valid := value.([]Filter)
		if !valid {
			return nil, fmt.Errorf("$filters: expected []api.Filter, got %T", value)
		}
		if err := writeBinaryFilters(&enc, filters); err != nil {
			return nil, err
		}
		known["$filters"] = struct{}{}
	}
	if value, ok := params["$sorters"]; ok {
		sorters, valid := value.([]Sorter)
		if !valid {
			return nil, fmt.Errorf("$sorters: expected []api.Sorter, got %T", value)
		}
		if err := writeBinarySorters(&enc, sorters); err != nil {
			return nil, err
		}
		known["$sorters"] = struct{}{}
	}
	for name := range params {
		if _, ok := known[name]; !ok {
			return nil, fmt.Errorf("unknown binary parameter %q", name)
		}
	}
	enc.WriteEnd()
	return enc.Bytes(), nil
}

func writeBinaryFilters(enc *codec.Encoder, filters []Filter) error {
	if len(filters) > 1000 {
		return fmt.Errorf("$filters exceeds limit: %d > 1000", len(filters))
	}
	enc.WriteFieldHeader(BinaryFiltersFieldID)
	enc.WriteVarint(uint64(len(filters))) // The query-control limit was checked above.
	for i := range filters {
		operatorID := filterOperatorID(filters[i].Operator)
		if filters[i].Field == "" || operatorID == 0 {
			return fmt.Errorf("$filters[%d]: invalid field or operator", i)
		}
		if err := enc.WriteString(filters[i].Field); err != nil {
			return fmt.Errorf("$filters[%d].field: %w", i, err)
		}
		enc.WriteVarint(uint64(operatorID))
		if err := enc.WriteString(filters[i].Value); err != nil {
			return fmt.Errorf("$filters[%d].value: %w", i, err)
		}
	}
	return nil
}

func readBinaryFilters(data []byte, off int) ([]Filter, int, error) {
	start := off
	count, n := codec.ReadVarint(data, off)
	if n <= 0 || count > 1000 {
		return nil, 0, fmt.Errorf("invalid binary filters count")
	}
	off += n
	filters := make([]Filter, int(count))
	for i := range filters {
		field, consumed := codec.ReadString(data, off)
		if consumed == 0 || field == "" {
			return nil, 0, fmt.Errorf("invalid binary filter field at index %d", i)
		}
		off += consumed
		operatorID, consumed := codec.ReadVarint(data, off)
		if consumed <= 0 || operatorID == 0 || operatorID >= uint64(len(filterOperators)) {
			return nil, 0, fmt.Errorf("invalid binary filter operator at index %d", i)
		}
		off += consumed
		value, consumed := codec.ReadString(data, off)
		if consumed == 0 {
			return nil, 0, fmt.Errorf("invalid binary filter value at index %d", i)
		}
		off += consumed
		filters[i] = Filter{Field: field, Operator: filterOperators[operatorID], Value: value}
	}
	return filters, off - start, nil
}

func writeBinarySorters(enc *codec.Encoder, sorters []Sorter) error {
	if len(sorters) > 100 {
		return fmt.Errorf("$sorters exceeds limit: %d > 100", len(sorters))
	}
	enc.WriteFieldHeader(BinarySortersFieldID)
	enc.WriteVarint(uint64(len(sorters))) // The query-control limit was checked above.
	for i := range sorters {
		if sorters[i].Field == "" || (sorters[i].Order != "asc" && sorters[i].Order != "desc") {
			return fmt.Errorf("$sorters[%d]: invalid field or order", i)
		}
		if err := enc.WriteString(sorters[i].Field); err != nil {
			return fmt.Errorf("$sorters[%d].field: %w", i, err)
		}
		enc.WriteBool(sorters[i].Order == "desc")
	}
	return nil
}

func readBinarySorters(data []byte, off int) ([]Sorter, int, error) {
	start := off
	count, n := codec.ReadVarint(data, off)
	if n <= 0 || count > 100 {
		return nil, 0, fmt.Errorf("invalid binary sorters count")
	}
	off += n
	sorters := make([]Sorter, int(count))
	for i := range sorters {
		field, consumed := codec.ReadString(data, off)
		if consumed == 0 || field == "" {
			return nil, 0, fmt.Errorf("invalid binary sorter field at index %d", i)
		}
		off += consumed
		descending, consumed := codec.ReadBool(data, off)
		if consumed == 0 {
			return nil, 0, fmt.Errorf("invalid binary sorter order at index %d", i)
		}
		off += consumed
		order := "asc"
		if descending {
			order = "desc"
		}
		sorters[i] = Sorter{Field: field, Order: order}
	}
	return sorters, off - start, nil
}

func filterOperatorID(operator string) int {
	for id := 1; id < len(filterOperators); id++ {
		if filterOperators[id] == operator {
			return id
		}
	}
	return 0
}

func encodeBinaryParam(enc *codec.Encoder, meta ParamMeta, value any) error {
	if meta.FieldID <= 0 {
		return fmt.Errorf("param %s: invalid field ID %d", meta.Name, meta.FieldID)
	}
	enc.WriteFieldHeader(meta.FieldID)
	if meta.Nullable {
		if value == nil {
			enc.WriteNull()
			return nil
		}
		if meta.Type == "JSON" && !meta.IsList {
			raw, ok := binaryJSON(value)
			if !ok {
				return fmt.Errorf("param %s: expected valid JSON", meta.Name)
			}
			if isJSONNull(raw) {
				enc.WriteNull()
			} else {
				enc.WritePresent()
				enc.WriteBytes(raw)
			}
			return nil
		}
		enc.WritePresent()
	}
	if meta.IsList {
		return encodeBinaryListValue(enc, meta, value)
	}
	if encodeBinaryScalarValue(enc, meta, value) {
		return nil
	}
	return fmt.Errorf("param %s: expected %s, got %T", meta.Name, meta.Type, value)
}

func encodeBinaryScalarValue(enc *codec.Encoder, meta ParamMeta, value any) bool {
	switch meta.Type {
	case "Int":
		if v, ok := binaryInt(value); ok {
			enc.WriteInt(v)
			return true
		}
	case "Duration":
		if v, ok := binaryDuration(value); ok {
			enc.WriteInt(int64(v))
			return true
		}
	case "Float":
		if v, ok := binaryFloat(value); ok {
			return enc.WriteFloat(v) == nil
		}
	case "DateTime":
		return encodeDateTimeValue(enc, value)
	case "UUID":
		return encodeUUIDValue(enc, value)
	case "String", "Enum":
		if v, ok := value.(string); ok {
			return enc.WriteString(v) == nil
		}
	case "Decimal":
		if v, ok := binaryDecimal(value); ok {
			return enc.WriteString(v) == nil
		}
	case "Boolean":
		if v, ok := value.(bool); ok {
			enc.WriteBool(v)
			return true
		}
	case "Bytes":
		if v, ok := value.([]byte); ok {
			enc.WriteBytes(v)
			return true
		}
	case "JSON":
		if raw, ok := binaryJSON(value); ok {
			if !meta.Nullable && isJSONNull(raw) {
				return false
			}
			enc.WriteBytes(raw)
			return true
		}
	case "Model", "Sealed":
		if message, ok := value.(BinaryMessage); ok {
			enc.WriteBytes(message)
			return true
		}
	}
	return false
}

func binaryInt(value any) (int64, bool) {
	switch v := value.(type) {
	case int:
		return int64(v), true
	case int64:
		return v, true
	case float64:
		return int64(v), v == float64(int64(v))
	}
	return 0, false
}

func binaryFloat(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	}
	return 0, false
}

func binaryDuration(value any) (time.Duration, bool) {
	switch v := value.(type) {
	case time.Duration:
		return v, true
	case int64:
		return time.Duration(v), true
	case int:
		return time.Duration(v), true
	}
	return 0, false
}

func binaryDecimal(value any) (string, bool) {
	switch v := value.(type) {
	case decimal.Decimal:
		return lux.FormatDecimal(v), true
	case string:
		if _, err := decimal.NewFromString(v); err == nil {
			return v, true
		}
	}
	return "", false
}

func binaryJSON(value any) ([]byte, bool) {
	raw, ok := value.(json.RawMessage)
	return raw, ok && jsonutil.ValidUTF8JSON(raw)
}

func isJSONNull(raw []byte) bool {
	return codec.IsJSONNull(raw)
}

func encodeBinaryListValue(enc *codec.Encoder, meta ParamMeta, value any) error {
	if meta.Type == "JSON" {
		if documents, ok := value.([]json.RawMessage); ok {
			return encodeJSONDocuments(enc, meta, documents)
		}
	}
	if meta.Type == "Model" || meta.Type == "Sealed" {
		messages, ok := value.(BinaryMessages)
		if !ok {
			return fmt.Errorf("param %s: expected list of %s, got %T", meta.Name, meta.TypeName, value)
		}
		if err := enc.WriteArrayHeader(len(messages)); err != nil {
			return err
		}
		for _, message := range messages {
			enc.WriteBytes(message)
		}
		return nil
	}
	values, ok := binaryListValues(value)
	if !ok {
		if raw, isRaw := value.(json.RawMessage); isRaw && meta.Type == "JSON" {
			return encodeRawJSONArray(enc, meta, raw)
		}
		return fmt.Errorf("param %s: expected list of %s, got %T", meta.Name, meta.Type, value)
	}
	if err := enc.WriteArrayHeader(len(values)); err != nil {
		return err
	}
	switch meta.Type {
	case "Int":
		return encodeBinaryIntList(enc, meta, values, false)
	case "Duration":
		return encodeBinaryIntList(enc, meta, values, true)
	case "Float":
		return encodeBinaryFloatList(enc, meta, values)
	case "String", "Enum":
		return encodeBinaryStringList(enc, meta, values, false)
	case "Decimal":
		return encodeBinaryStringList(enc, meta, values, true)
	case "Boolean":
		return encodeBinaryBoolList(enc, meta, values)
	case "DateTime":
		return encodeBinaryDateTimeList(enc, meta, values)
	case "UUID":
		return encodeBinaryUUIDList(enc, meta, values)
	case "Bytes", "JSON":
		return encodeBinaryBytesList(enc, meta, values)
	default:
		return fmt.Errorf("param %s: unknown type %s", meta.Name, meta.Type)
	}
}

func encodeBinaryIntList(enc *codec.Encoder, meta ParamMeta, values []any, duration bool) error {
	for i, value := range values {
		if duration {
			parsed, valid := binaryDuration(value)
			if !valid {
				return binaryListElementError(meta, i, value)
			}
			enc.WriteInt(int64(parsed))
			continue
		}
		parsed, valid := binaryInt(value)
		if !valid {
			return binaryListElementError(meta, i, value)
		}
		enc.WriteInt(parsed)
	}
	return nil
}

func encodeBinaryFloatList(enc *codec.Encoder, meta ParamMeta, values []any) error {
	for i, value := range values {
		parsed, valid := binaryFloat(value)
		if !valid {
			return binaryListElementError(meta, i, value)
		}
		if err := enc.WriteFloat(parsed); err != nil {
			return binaryListElementError(meta, i, value)
		}
	}
	return nil
}

func encodeBinaryStringList(enc *codec.Encoder, meta ParamMeta, values []any, decimalType bool) error {
	for i, value := range values {
		parsed, valid := value.(string)
		if decimalType {
			parsed, valid = binaryDecimal(value)
		}
		if !valid {
			return binaryListElementError(meta, i, value)
		}
		if err := enc.WriteString(parsed); err != nil {
			return binaryListElementError(meta, i, value)
		}
	}
	return nil
}

func encodeBinaryBoolList(enc *codec.Encoder, meta ParamMeta, values []any) error {
	for i, value := range values {
		parsed, valid := value.(bool)
		if !valid {
			return binaryListElementError(meta, i, value)
		}
		enc.WriteBool(parsed)
	}
	return nil
}

func encodeBinaryDateTimeList(enc *codec.Encoder, meta ParamMeta, values []any) error {
	for i, value := range values {
		parsed, valid := binaryDateTime(value)
		if !valid {
			return binaryListElementError(meta, i, value)
		}
		if err := enc.WriteDateTime(parsed); err != nil {
			// binaryDateTime already checked the same Unix-second range; time.Time normalizes nanoseconds.
			return err
		}
	}
	return nil
}

func encodeBinaryUUIDList(enc *codec.Encoder, meta ParamMeta, values []any) error {
	for i, value := range values {
		parsed, valid := binaryUUID(value)
		if !valid {
			return binaryListElementError(meta, i, value)
		}
		enc.WriteUUID(parsed)
	}
	return nil
}

func encodeBinaryBytesList(enc *codec.Encoder, meta ParamMeta, values []any) error {
	for i, value := range values {
		var raw []byte
		var valid bool
		if meta.Type == "Bytes" {
			raw, valid = value.([]byte)
		} else {
			raw, valid = binaryJSON(value)
		}
		if !valid {
			return binaryListElementError(meta, i, value)
		}
		enc.WriteBytes(raw)
	}
	return nil
}

func binaryListElementError(meta ParamMeta, index int, value any) error {
	return fmt.Errorf("param %s[%d]: expected %s, got %T", meta.Name, index, meta.Type, value)
}

func binaryListValues(value any) ([]any, bool) {
	switch values := value.(type) {
	case []any:
		return values, true
	case []int:
		out := make([]any, len(values))
		for i := range values {
			out[i] = values[i]
		}
		return out, true
	case []int64:
		out := make([]any, len(values))
		for i := range values {
			out[i] = values[i]
		}
		return out, true
	case []float64:
		out := make([]any, len(values))
		for i := range values {
			out[i] = values[i]
		}
		return out, true
	case []string:
		out := make([]any, len(values))
		for i := range values {
			out[i] = values[i]
		}
		return out, true
	case []bool:
		out := make([]any, len(values))
		for i := range values {
			out[i] = values[i]
		}
		return out, true
	case [][]byte:
		out := make([]any, len(values))
		for i := range values {
			out[i] = values[i]
		}
		return out, true
	case []time.Time:
		out := make([]any, len(values))
		for i := range values {
			out[i] = values[i]
		}
		return out, true
	case []time.Duration:
		out := make([]any, len(values))
		for i := range values {
			out[i] = values[i]
		}
		return out, true
	case []uuid.UUID:
		out := make([]any, len(values))
		for i := range values {
			out[i] = values[i]
		}
		return out, true
	case []decimal.Decimal:
		out := make([]any, len(values))
		for i := range values {
			out[i] = values[i]
		}
		return out, true
	case [][16]byte:
		out := make([]any, len(values))
		for i := range values {
			out[i] = values[i]
		}
		return out, true
	}
	return nil, false
}

// encodeDateTimeValue encodes floor Unix seconds and unsigned nanoseconds.
// Accepts time.Time, int64, float64, or RFC3339 string. Skips on parse failure
// rather than silently encoding epoch 0.
func encodeDateTimeValue(enc *codec.Encoder, v any) bool {
	value, ok := binaryDateTime(v)
	return ok && enc.WriteDateTime(value) == nil
}

func binaryDateTime(v any) (time.Time, bool) {
	switch tv := v.(type) {
	case time.Time:
		return tv, datetime.ValidSeconds(tv.Unix())
	case int64:
		return time.Unix(tv, 0).UTC(), datetime.ValidSeconds(tv)
	case float64:
		return time.Unix(int64(tv), 0).UTC(), tv == float64(int64(tv)) && datetime.ValidSeconds(int64(tv))
	case string:
		if t, err := datetime.ParseRFC3339(tv); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// encodeUUIDParam encodes a UUID param as 16-byte fixed.
// Accepts canonical string, uuid.UUID, or [16]byte. Skips on parse failure
// rather than writing the zero UUID.
func encodeUUIDValue(enc *codec.Encoder, v any) bool {
	u, ok := binaryUUID(v)
	if ok {
		enc.WriteUUID(u)
	}
	return ok
}

func binaryUUID(v any) ([16]byte, bool) {
	switch tv := v.(type) {
	case string:
		if parsed, err := uuid.Parse(tv); err == nil {
			return [16]byte(parsed), true
		}
	case uuid.UUID:
		return [16]byte(tv), true
	case [16]byte:
		return tv, true
	}
	return [16]byte{}, false
}

// readBinaryParam reads a single typed parameter value from binary data.
func readBinaryParam(buf []byte, off int, meta ParamMeta) (any, int, error) {
	if meta.IsList {
		return readBinaryListParam(buf, off, meta)
	}
	switch meta.Type {
	case "Int":
		v, n := codec.ReadSvarint(buf, off)
		if n <= 0 {
			return nil, 0, fmt.Errorf("param %s: truncated int", meta.Name)
		}
		return v, n, nil
	case "Duration":
		v, n := codec.ReadSvarint(buf, off)
		if n <= 0 {
			return nil, 0, fmt.Errorf("param %s: truncated duration", meta.Name)
		}
		return time.Duration(v), n, nil
	case "Float":
		v, n := codec.ReadFixed64(buf, off)
		if n == 0 {
			return nil, 0, fmt.Errorf("param %s: truncated float", meta.Name)
		}
		return v, n, nil
	case "DateTime":
		v, n := codec.ReadDateTime(buf, off)
		if n <= 0 {
			return nil, 0, fmt.Errorf("param %s: invalid datetime", meta.Name)
		}
		return v, n, nil
	case "UUID":
		u, n := codec.ReadUUID(buf, off)
		if n == 0 {
			return nil, 0, fmt.Errorf("param %s: truncated uuid", meta.Name)
		}
		return uuid.UUID(u), n, nil
	case "String", "Enum":
		v, n := codec.ReadString(buf, off)
		if n == 0 {
			return nil, 0, fmt.Errorf("param %s: truncated string", meta.Name)
		}
		return v, n, nil
	case "Decimal":
		return readBinaryDecimalParam(buf, off, meta)
	case "Boolean":
		v, n := codec.ReadBool(buf, off)
		if n == 0 {
			return nil, 0, fmt.Errorf("param %s: truncated bool", meta.Name)
		}
		return v, n, nil
	case "Bytes":
		v, n := codec.ReadBytes(buf, off)
		if n == 0 {
			return nil, 0, fmt.Errorf("param %s: truncated bytes", meta.Name)
		}
		return v, n, nil
	case "JSON":
		return readBinaryJSONParam(buf, off, meta)
	case "Model", "Sealed":
		return readBinaryMessageParam(buf, off, meta)
	default:
		return nil, 0, fmt.Errorf("param %s: unknown type %s", meta.Name, meta.Type)
	}
}

func readBinaryDecimalParam(buf []byte, off int, meta ParamMeta) (any, int, error) {
	value, consumed := codec.ReadString(buf, off)
	if consumed == 0 {
		return nil, 0, fmt.Errorf("param %s: truncated decimal", meta.Name)
	}
	parsed, err := decimal.NewFromString(value)
	if err != nil {
		return nil, 0, fmt.Errorf("param %s: invalid decimal", meta.Name)
	}
	return parsed, consumed, nil
}

func readBinaryJSONParam(buf []byte, off int, meta ParamMeta) (any, int, error) {
	value, consumed := codec.ReadBytes(buf, off)
	if consumed == 0 {
		return nil, 0, fmt.Errorf("param %s: truncated JSON", meta.Name)
	}
	if !jsonutil.ValidUTF8JSON(value) {
		return nil, 0, fmt.Errorf("param %s: invalid JSON", meta.Name)
	}
	if isJSONNull(value) {
		if !meta.Nullable {
			return nil, 0, fmt.Errorf("param %s: expected a non-null JSON value", meta.Name)
		}
		return nil, consumed, nil
	}
	return json.RawMessage(value), consumed, nil
}

func readBinaryMessageParam(buf []byte, off int, meta ParamMeta) (any, int, error) {
	value, consumed := codec.ReadBytes(buf, off)
	if consumed == 0 {
		return nil, 0, fmt.Errorf("param %s: truncated %s message", meta.Name, meta.TypeName)
	}
	return BinaryMessage(value), consumed, nil
}

func readBinaryListParam(buf []byte, off int, meta ParamMeta) (any, int, error) {
	count, n := codec.ReadArrayHeader(buf, off)
	if n == 0 {
		return nil, 0, fmt.Errorf("param %s: invalid array header (limit %d)", meta.Name, codec.MaxArrayElements)
	}
	start := off
	off += n
	if !binaryListPayloadFits(buf, off, count, meta.Type) {
		return nil, 0, fmt.Errorf("param %s: insufficient element bytes for %d %s values", meta.Name, count, meta.Type)
	}
	var value any
	var end int
	var err error
	switch meta.Type {
	case "Int":
		value, end, err = readBinaryIntArray(buf, off, count, meta, false)
	case "Duration":
		value, end, err = readBinaryIntArray(buf, off, count, meta, true)
	case "Float":
		value, end, err = readBinaryFloatArray(buf, off, count, meta)
	case "DateTime":
		value, end, err = readBinaryDateTimeArray(buf, off, count, meta)
	case "String", "Enum":
		value, end, err = readBinaryStringArray(buf, off, count, meta, false)
	case "Decimal":
		value, end, err = readBinaryStringArray(buf, off, count, meta, true)
	case "Boolean":
		value, end, err = readBinaryBoolArray(buf, off, count, meta)
	case "UUID":
		value, end, err = readBinaryUUIDArray(buf, off, count)
	case "Bytes":
		value, end, err = readBinaryBytesArray(buf, off, count, meta, false)
	case "JSON":
		value, end, err = readBinaryBytesArray(buf, off, count, meta, true)
	case "Model", "Sealed":
		value, end, err = readBinaryMessageArray(buf, off, count, meta)
	default:
		return nil, 0, fmt.Errorf("param %s: unknown list type %s", meta.Name, meta.Type)
	}
	if err != nil {
		return nil, 0, err
	}
	return value, end - start, nil
}

func binaryListPayloadFits(buf []byte, off, count int, kind string) bool {
	switch kind {
	case "DateTime":
		return codec.HasElementBytes(buf, off, count, 2)
	case "Float":
		return codec.HasElementBytes(buf, off, count, 8)
	case "UUID":
		return codec.HasElementBytes(buf, off, count, 16)
	default:
		return codec.HasElementBytes(buf, off, count, 1)
	}
}

func readBinaryMessageArray(buf []byte, off, count int, meta ParamMeta) (any, int, error) {
	values := make(BinaryMessages, count)
	for i := range values {
		value, consumed := codec.ReadBytes(buf, off)
		if consumed == 0 {
			return nil, 0, fmt.Errorf("param %s: truncated %s message array", meta.Name, meta.TypeName)
		}
		values[i], off = value, off+consumed
	}
	return values, off, nil
}

func readBinaryIntArray(buf []byte, off, count int, meta ParamMeta, duration bool) (any, int, error) {
	if duration {
		values := make([]time.Duration, count)
		for i := range values {
			value, consumed := codec.ReadSvarint(buf, off)
			if consumed <= 0 {
				return nil, 0, fmt.Errorf("param %s: truncated duration array", meta.Name)
			}
			values[i], off = time.Duration(value), off+consumed
		}
		return values, off, nil
	}
	values := make([]int64, count)
	for i := range values {
		value, consumed := codec.ReadSvarint(buf, off)
		if consumed <= 0 {
			return nil, 0, fmt.Errorf("param %s: truncated int array", meta.Name)
		}
		values[i], off = value, off+consumed
	}
	return values, off, nil
}

func readBinaryFloatArray(buf []byte, off, count int, meta ParamMeta) (any, int, error) {
	values := make([]float64, count)
	for i := range values {
		value, consumed := codec.ReadFixed64(buf, off)
		if consumed == 0 {
			return nil, 0, fmt.Errorf("param %s: truncated float array", meta.Name)
		}
		values[i], off = value, off+consumed
	}
	return values, off, nil
}

func readBinaryDateTimeArray(buf []byte, off, count int, meta ParamMeta) (any, int, error) {
	values := make([]time.Time, count)
	for i := range values {
		value, consumed := codec.ReadDateTime(buf, off)
		if consumed <= 0 {
			return nil, 0, fmt.Errorf("param %s: invalid datetime array", meta.Name)
		}
		values[i], off = value, off+consumed
	}
	return values, off, nil
}

func readBinaryStringArray(buf []byte, off, count int, meta ParamMeta, decimalType bool) (any, int, error) {
	if decimalType {
		return readBinaryDecimalArray(buf, off, count, meta)
	}
	values := make([]string, count)
	for i := range values {
		value, consumed := codec.ReadString(buf, off)
		if consumed == 0 {
			return nil, 0, fmt.Errorf("param %s: truncated string array", meta.Name)
		}
		values[i], off = value, off+consumed
	}
	return values, off, nil
}

func readBinaryDecimalArray(buf []byte, off, count int, meta ParamMeta) (any, int, error) {
	values := make([]decimal.Decimal, count)
	for i := range values {
		text, consumed := codec.ReadBytes(buf, off)
		var parsed decimal.Decimal
		ok := false
		if len(text) > 0 && len(text) <= 18 {
			parsed, ok = parseShortBinaryDecimal(text)
		}
		if !ok {
			if consumed == 0 || !utf8.Valid(text) {
				return nil, 0, fmt.Errorf("param %s: truncated decimal array", meta.Name)
			}
			var err error
			parsed, err = decimal.NewFromString(string(text))
			if err != nil {
				return nil, 0, fmt.Errorf("param %s[%d]: invalid decimal", meta.Name, i)
			}
		}
		values[i], off = parsed, off+consumed
	}
	return values, off, nil
}

// parseShortBinaryDecimal decodes nonempty ASCII text of at most 18 bytes.
// This bound leaves room in int64 for every coefficient and exponent digit.
func parseShortBinaryDecimal(text []byte) (decimal.Decimal, bool) {
	negative := text[0] == '-'
	if negative || text[0] == '+' {
		text = text[1:]
	}
	if len(text) == 0 || len(text) == 1 && text[0] == '.' {
		return decimal.Decimal{}, false
	}
	var coefficient, exponent int64
	point := -1
	end := len(text)
mantissa:
	for index, char := range text {
		digit := char - '0'
		switch {
		case digit <= 9:
			coefficient = coefficient*10 + int64(digit)
		case char == '.' && point < 0:
			point = index
		case char == 'e' || char == 'E':
			if index == 0 || point == 0 && index == 1 {
				return decimal.Decimal{}, false
			}
			var ok bool
			exponent, ok = parseShortBinaryExponent(text[index+1:])
			if !ok {
				return decimal.Decimal{}, false
			}
			end = index
			break mantissa
		default:
			return decimal.Decimal{}, false
		}
	}
	if point >= 0 {
		exponent -= int64(end - point - 1)
	}
	if exponent < math.MinInt32 {
		return decimal.Decimal{}, false
	}
	if negative {
		coefficient = -coefficient
	}
	return decimal.New(coefficient, int32(exponent)), true
}

func parseShortBinaryExponent(text []byte) (int64, bool) {
	if len(text) == 0 {
		return 0, false
	}
	negative := text[0] == '-'
	if negative || text[0] == '+' {
		text = text[1:]
	}
	if len(text) == 0 {
		return 0, false
	}
	var exponent int64
	for _, char := range text {
		digit := char - '0'
		if digit > 9 {
			return 0, false
		}
		exponent = exponent*10 + int64(digit)
	}
	if negative {
		exponent = -exponent
	}
	return exponent, exponent >= math.MinInt32 && exponent <= math.MaxInt32
}

func readBinaryBoolArray(buf []byte, off, count int, meta ParamMeta) (any, int, error) {
	// Validate both bounds before slicing the fixed-width payload.
	end := off + count
	if uint(off) <= uint(end) && uint(end) <= uint(len(buf)) {
		payload := buf[off:end]
		values := make([]bool, len(payload))
		for i, value := range payload {
			if value > 1 {
				goto malformed
			}
			values[i] = value == 1
		}
		return values, end, nil
	}

malformed:
	return nil, 0, fmt.Errorf("param %s: truncated bool array", meta.Name)
}

func readBinaryUUIDArray(buf []byte, off, count int) (any, int, error) {
	values := make([]uuid.UUID, count)
	for i := range values {
		copy(values[i][:], buf[off:off+16])
		off += 16
	}
	return values, off, nil
}

func readBinaryBytesArray(buf []byte, off, count int, meta ParamMeta, jsonType bool) (any, int, error) {
	if jsonType {
		return readBinaryJSONArray(buf, off, count, meta)
	}
	values := make([][]byte, count)
	for i := range values {
		value, consumed := codec.ReadBytes(buf, off)
		if consumed == 0 {
			return nil, 0, fmt.Errorf("param %s: truncated bytes array", meta.Name)
		}
		values[i], off = value, off+consumed
	}
	return values, off, nil
}

func readBinaryJSONArray(buf []byte, off, count int, meta ParamMeta) (any, int, error) {
	values := make([]json.RawMessage, count)
	for i := range values {
		value, consumed := codec.ReadBytes(buf, off)
		if consumed == 0 {
			return nil, 0, fmt.Errorf("param %s: truncated JSON array", meta.Name)
		}
		if !jsonutil.ValidUTF8JSON(value) {
			return nil, 0, fmt.Errorf("param %s[%d]: invalid JSON", meta.Name, i)
		}
		values[i], off = json.RawMessage(value), off+consumed
	}
	return values, off, nil
}
