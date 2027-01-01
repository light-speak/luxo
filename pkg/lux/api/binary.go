package api

import (
	"encoding/json"
	"fmt"
	"math"
	"math/bits"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/light-speak/luxo/internal/decimaltext"
	"github.com/light-speak/luxo/internal/rpcmask"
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
	parameters  map[string]registeredParams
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

const maxFieldMaskSize = rpcmask.WireLimit // Entire encoded selection tree, not the per-level field ID limit.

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
		parameters: make(map[string]registeredParams),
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
	return r.parameters[name].params
}

// ParamNames returns the static param name list for an API (used by RPC server).
// The returned slice is read-only and remains owned by the registry.
func (r *APIRegistry) ParamNames(name string) []string {
	return r.parameters[name].names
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
	req.ownedOverflow = len(req.paramOverflow) > 0
	return req, nil
}

// ParseBinaryRequestInto decodes a binary request into reusable storage.
// The destination is reset before decoding. Its scratch storage is exclusive
// to the destination. Finish reading the previous request before reusing it.
func (r *APIRegistry) ParseBinaryRequestInto(body []byte, req *Request) error {
	return r.parseBinaryRequestInto(body, req, false, nil)
}

// ParseRPCRequestInto also accepts the compact mask of a generated internal
// batch request. Only the unary LRPC transport uses this entry point.
func (r *APIRegistry) ParseRPCRequestInto(body []byte, req *Request) error {
	return r.parseBinaryRequestInto(body, req, true, nil)
}

func (r *APIRegistry) parseBinaryRequestInto(body []byte, req *Request, rpc bool, routes map[*binaryAPIPlan]handlerRoute) error {
	if req == nil {
		return fmt.Errorf("nil binary request destination")
	}
	req.resetBinary()
	if len(body) == 0 {
		return fmt.Errorf("empty binary request")
	}
	var maskExpanded bool
	plan, fields, fieldMask, off, err := r.parseBinaryHeader(body, &maskExpanded, rpc)
	if err != nil {
		return err
	}

	// Store native values in the destination without constructing a parameter map.
	paramMeta := plan.params
	req.API = plan.name
	req.binaryPlan = plan
	req.Select = fields
	req.Page = 1
	req.PageSize = defaultPageSize
	req.BinaryMode = true
	req.FieldMask = fieldMask
	req.paramNames = plan.names
	req.allocateParamOverflow(len(paramMeta))
	definition := plan.definition
	params := body[off:]
	// A lone terminator has no values to decode or apply. Required parameters still need validation.
	if len(params) != 1 || params[0] != 0 {
		decoder := binaryParamDecoder{forward: routes != nil && routes[plan].forward, buf: params, meta: paramMeta, lookup: &plan.lookup}
		if err := decoder.decode(req); err != nil {
			*req = Request{}
			return err
		}
		if definition != nil && definition.Paginated {
			req.applyBinaryListParams()
		}
	}
	applyPaginationDefaults(req, definition)
	if plan.checkRequired {
		if err := validateRequiredParams(req, definition); err != nil {
			*req = Request{}
			return err
		}
	}
	req.binaryRequest = body
	req.paramOffset = off
	req.maskExpanded = maskExpanded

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

func validateRequiredParams(req *Request, definition *schema.API) error {
	if definition == nil {
		return nil
	}
	// The schema registration path has already proved declaration order.
	// Independently registered metadata and JSON still bind by name.
	if req.binaryPlan != nil && req.binaryPlan.aligned && len(req.paramNames) == len(definition.Params) {
		for i := range definition.Params {
			if !req.paramPresent(i) && !definition.Params[i].HasDefault {
				return fmt.Errorf("param %s: missing", definition.Params[i].Name)
			}
		}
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

func (r *APIRegistry) parseBinaryHeader(body []byte, expanded *bool, rpc bool) (*binaryAPIPlan, []*selection.Field, []byte, int, error) {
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
	mask := body[off:maskEnd:maskEnd]
	// The zero marker cannot encode a valid bitmap length. Only a generated
	// LRPC batch can expand it. Both paths validate the resulting mask below.
	compact := rpc && rpcmask.IsEncoded(mask) && compactBatchAPI(plan.definition)
	if compact {
		var err error
		mask, err = r.decodeBatchFieldMask(plan.definition.ReturnType, mask)
		if err != nil {
			return nil, nil, nil, 0, err
		}
	}
	fields, mask, err := r.prepareBinaryFieldMask(plan.name, mask, expanded, compact)
	if compact && err == nil {
		*expanded = true
	}
	return plan, fields, mask, maskEnd, err
}

func compactBatchAPI(definition *schema.API) bool {
	if definition == nil || !definition.Internal || definition.Stream || !definition.ReturnList || definition.ReturnType == "" {
		return false
	}
	if target, ok := strings.CutPrefix(definition.Name, "svc:batchLoad:"); ok {
		return target == definition.ReturnType
	}
	target, ok := strings.CutPrefix(definition.Name, "svc:load:")
	if !ok {
		return false
	}
	model, fields, named := strings.Cut(target, ":")
	return named && fields != "" && model == definition.ReturnType
}

func (r *APIRegistry) decodeBatchFieldMask(model string, mask []byte) ([]byte, error) {
	if r.schema.Models[model] == nil {
		return nil, fmt.Errorf("compact batch field mask requires a stored return model")
	}
	return rpcmask.Decode(mask)
}

// Keep the output separate. The decoder borrows data from buf, but the
// destination Request itself need not escape the caller.
type binaryParamDecoder struct {
	lookup     *binaryParamLookup
	buf        []byte
	meta       []ParamMeta
	off        int
	filtersSet bool
	sortersSet bool
	forward    bool
	decimalSet bool
}

func (d *binaryParamDecoder) decode(req *Request) error {
	for d.off < len(d.buf) {
		// Decode common IDs in place. Longer or truncated IDs take the
		// checked varint path. All widths share terminator and duplicate checks.
		fieldID := uint64(d.buf[d.off])
		if fieldID < 0x80 {
			d.off++
		} else if d.off+1 < len(d.buf) && d.buf[d.off+1] < 0x80 {
			fieldID = fieldID&0x7f | uint64(d.buf[d.off+1])<<7
			d.off += 2
		} else {
			var err error
			fieldID, err = d.readFieldID()
			if err != nil {
				return err
			}
		}
		if fieldID == 0 {
			if d.off != len(d.buf) {
				return fmt.Errorf("trailing bytes after param terminator")
			}
			return nil
		}
		if err := d.decodeField(req, fieldID); err != nil {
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

func (d *binaryParamDecoder) decodeField(req *Request, fieldID uint64) error {
	switch fieldID {
	case BinaryFiltersFieldID:
		return d.decodeFilters(req)
	case BinarySortersFieldID:
		return d.decodeSorters(req)
	default:
		return d.decodeParam(req, fieldID)
	}
}

func (d *binaryParamDecoder) decodeFilters(req *Request) error {
	if d.filtersSet {
		return fmt.Errorf("duplicate binary filters field")
	}
	filters, consumed, err := readBinaryFilters(d.buf, d.off)
	if err != nil {
		return err
	}
	if field := rejectedQueryControl(req.binaryPlan.definition, len(filters), 0); field != "" {
		return queryControlError(req.binaryPlan.definition, field)
	}
	req.Filters = filters
	d.off += consumed
	d.filtersSet = true
	return nil
}

func (d *binaryParamDecoder) decodeSorters(req *Request) error {
	if d.sortersSet {
		return fmt.Errorf("duplicate binary sorters field")
	}
	sorters, consumed, err := readBinarySorters(d.buf, d.off)
	if err != nil {
		return err
	}
	if field := rejectedQueryControl(req.binaryPlan.definition, 0, len(sorters)); field != "" {
		return queryControlError(req.binaryPlan.definition, field)
	}
	req.Sorters = sorters
	d.off += consumed
	d.sortersSet = true
	return nil
}

func (d *binaryParamDecoder) decodeParam(req *Request, fieldID uint64) error {
	paramIndex := d.lookup.find(int(fieldID))
	if paramIndex < 0 {
		return fmt.Errorf("unknown param field ID %d for API %s", fieldID, req.API)
	}
	meta := &d.meta[paramIndex]
	if req.paramPresent(paramIndex) {
		return fmt.Errorf("duplicate param field ID %d for API %s", fieldID, req.API)
	}
	if meta.Nullable {
		present, consumed := codec.ReadNullable(d.buf, d.off)
		if consumed == 0 {
			return fmt.Errorf("param %s: invalid nullable marker", meta.Name)
		}
		d.off += consumed
		if !present {
			req.markParamNull(paramIndex)
			return nil
		}
	}
	consumed, err := d.readParam(req, paramIndex, meta)
	d.off += consumed
	return err
}

func (r *APIRegistry) decodeFieldMask(apiName string, mask []byte) ([]*selection.Field, error) {
	return decodeFieldMask(mask, r.fieldMaskModel(apiName), r.schema, 0)
}

func (r *APIRegistry) fieldMaskModel(apiName string) *schema.Model {
	apiMeta := r.apiDefinition(apiName)
	if apiMeta == nil || apiMeta.ReturnType == "" {
		return nil
	}
	return r.schema.SelectionModel(apiMeta.ReturnType)
}

func (r *APIRegistry) prepareBinaryFieldMask(apiName string, mask []byte, expanded *bool, compact bool) ([]*selection.Field, []byte, error) {
	// Even scalar or untyped responses must reject invalid or over-deep masks.
	bitmap, children, valid := codec.SplitSelectionMask(mask)
	if !valid {
		return nil, nil, fmt.Errorf("invalid recursive field mask")
	}
	model := r.fieldMaskModel(apiName)
	if model == nil {
		return nil, mask, nil
	}
	var bare bool
	fields, err := decodeSelectionParts(bitmap, children, model, r.schema, 0, &bare)
	if err != nil || !bare {
		return fields, mask, err
	}
	if compact {
		mask, err = r.schema.PrepareBoundedRequestFieldMask(fields, model, rpcmask.ExpandedLimit)
	} else {
		mask, err = r.schema.PrepareRequestFieldMask(fields, model)
	}
	*expanded = err == nil
	return fields, mask, err
}

// decodeFieldMask converts a recursive binary selection mask to a selection tree.
func decodeFieldMask(mask []byte, model *schema.Model, schemas *schema.Schema, depth int) ([]*selection.Field, error) {
	return decodeSelection(mask, model, schemas, depth, nil)
}

func decodeSelection(mask []byte, model *schema.Model, schemas *schema.Schema, depth int, bare *bool) ([]*selection.Field, error) {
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
	return decodeSelectionParts(fieldMask, children, model, schemas, depth, bare)
}

// Both slices must come from the same successful SplitSelectionMask call.
func decodeSelectionParts(fieldMask, children []byte, model *schema.Model, schemas *schema.Schema, depth int, bare *bool) ([]*selection.Field, error) {
	count := countFieldMaskBits(fieldMask)
	if count > len(model.Fields) {
		return nil, fmt.Errorf("field mask for %s contains an unknown field ID", model.Name)
	}
	if count == 1 && len(children) == 0 {
		// A validated canonical bitmap ends in a nonzero byte.
		last := len(fieldMask) - 1
		id := last*8 + bits.TrailingZeros8(fieldMask[last]) + 1
		return allocateSingleSelectedField(model, id, schemas, bare)
	}
	// Only nested selections need an ID index; scalar-only masks never use it.
	var selectedByID map[int]*selection.Field
	if len(children) > 0 {
		selectedByID = make(map[int]*selection.Field)
	}
	trackBare := bare != nil
	fields, bareCount, err := allocateSelectedFields(fieldMask, count, model, selectedByID, schemas, trackBare)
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
		nestedFields, err := decodeSelection(children[off:end], nested, schemas, depth+1, bare)
		if err != nil {
			return nil, err
		}
		selected.Children = nestedFields
		if trackBare && field.Relation && field.Type == schema.FieldModel {
			bareCount--
		}
		off = end
	}
	if bareCount > 0 && schemas != nil && schemas.Models[model.Name] == model {
		*bare = true
	}
	return fields, nil
}

func allocateSelectedFields(mask []byte, count int, model *schema.Model, relations map[int]*selection.Field, schemas *schema.Schema, trackBare bool) ([]*selection.Field, int, error) {
	// Each request owns one contiguous node block and its pointer view. Neither
	// the registered schema nor another decoded tree shares mutable nodes.
	nodes := make([]selection.Field, count)
	fields := make([]*selection.Field, count)
	matched, bareCount := 0, 0
	modelFields := model.Fields
	for i := range modelFields {
		field := &modelFields[i]
		if !codec.FieldMaskHas(mask, field.ID) {
			continue
		}
		if matched == count {
			return nil, 0, fmt.Errorf("field mask for %s matches duplicate schema field IDs", model.Name)
		}
		selected := &nodes[matched]
		selected.Name = field.Name
		fields[matched] = selected
		matched++
		if field.Relation || field.Type == schema.FieldSealed {
			if binaryImplicitChild(model, field, schemas) {
				selected.Children = []*selection.Field{}
			}
			if relations != nil {
				relations[field.ID] = selected
			}
			if trackBare && field.Relation && field.Type == schema.FieldModel {
				bareCount++
			}
		}
	}
	if matched != count {
		return nil, 0, fmt.Errorf("field mask for %s contains an unknown field ID", model.Name)
	}
	return fields, bareCount, nil
}

func singleSelectedField(model *schema.Model, id int) (*schema.Field, error) {
	// Registered models already validate uniqueness and index sparse IDs.
	// Direct decoding also accepts raw models without a prepared index.
	if field := model.FieldByID(id); field != nil {
		return field, nil
	}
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
	return match, nil
}

func allocateSingleSelectedField(model *schema.Model, id int, schemas *schema.Schema, bare *bool) ([]*selection.Field, error) {
	match, err := singleSelectedField(model, id)
	if err != nil {
		return nil, err
	}
	// Keep the leaf and its one-element slice backing array in the same
	// allocation. Both remain owned by this tree when the request is reused.
	leaf := new(struct {
		field selection.Field
		view  [1]*selection.Field
	})
	field := &leaf.field
	field.Name = match.Name
	if (match.Relation || match.Type == schema.FieldSealed) && binaryImplicitChild(model, match, schemas) {
		field.Children = []*selection.Field{}
		if bare != nil && match.Relation && match.Type == schema.FieldModel && schemas != nil && schemas.Models[model.Name] == model {
			*bare = true
		}
	}
	leaf.view[0] = field
	return leaf.view[:], nil
}

// A bare object in a DTO or a variant payload selects the entire value.
// Stored relations and the sealed tag directory keep their non-leaf marker.
func binaryImplicitChild(model *schema.Model, field *schema.Field, schemas *schema.Schema) bool {
	if field.Type != schema.FieldModel || schemas == nil {
		return true
	}
	if schemas.Types[model.Name] != nil && schemas.Models[model.Name] != model {
		return false
	}
	return len(schemas.Sealeds) == 0 || schemas.Models[model.Name] != nil ||
		schemas.Sealeds[model.Name] != nil || schemas.SelectionModel(model.Name) != model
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
		return binaryIntFromFloat(v)
	}
	return 0, false
}

func binaryIntFromFloat(v float64) (int64, bool) {
	if !(v >= -0x1p63 && v < 0x1p63) {
		return 0, false
	}
	converted := int64(v)
	return converted, v == float64(converted)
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
		return binaryDecimalText(v)
	}
	return "", false
}

func binaryDecimalText(text string) (string, bool) {
	if _, err := lux.ParseDecimal(text); err != nil {
		return "", false
	}
	return text, true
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
		switch documents := value.(type) {
		case []json.RawMessage:
			return encodeJSONDocuments(enc, meta, documents)
		case json.RawMessage:
			return encodeRawJSONArray(enc, meta, documents)
		}
	}
	if meta.Type == "Model" || meta.Type == "Sealed" {
		messages, ok := value.(BinaryMessages)
		if !ok {
			return fmt.Errorf("param %s: expected list of %s, got %T", meta.Name, meta.TypeName, value)
		}
		return encodeTypedBytesList(enc, messages)
	}
	switch values := value.(type) {
	case []any:
		return encodeBinaryDynamicList(enc, meta, values)
	case []int:
		return encodeTypedIntegerList(enc, meta, values)
	case []int64:
		if meta.Type == "DateTime" {
			return encodeTypedDateTimeList(enc, meta, values, binaryDateTimeFromSeconds)
		}
		return encodeTypedIntegerList(enc, meta, values)
	case []float64:
		return encodeTypedFloatList(enc, meta, values)
	case []string:
		return encodeTypedStringList(enc, meta, values)
	case []bool:
		if meta.Type == "Boolean" {
			return encodeTypedBoolList(enc, values)
		}
		return rejectTypedList(enc, meta, values)
	case [][]byte:
		if meta.Type == "Bytes" {
			return encodeTypedBytesList(enc, values)
		}
		return rejectTypedList(enc, meta, values)
	case []time.Time:
		if meta.Type == "DateTime" {
			return encodeTypedDateTimeList(enc, meta, values, checkedBinaryDateTime)
		}
		return rejectTypedList(enc, meta, values)
	case []time.Duration:
		if meta.Type == "Duration" {
			return encodeSignedList(enc, values)
		}
		return rejectTypedList(enc, meta, values)
	case []uuid.UUID:
		return encodeTypedUUIDList(enc, meta, values)
	case [][16]byte:
		return encodeTypedUUIDList(enc, meta, values)
	case []decimal.Decimal:
		if meta.Type == "Decimal" {
			return encodeTypedTextList(enc, meta, values, formatBinaryDecimal)
		}
		return rejectTypedList(enc, meta, values)
	}
	return fmt.Errorf("param %s: expected list of %s, got %T", meta.Name, meta.Type, value)
}

func encodeBinaryDynamicList(enc *codec.Encoder, meta ParamMeta, values []any) error {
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
		return encodeBinaryDateTimeList(enc, meta, values, binaryDateTime)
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

func encodeTypedBoolList(enc *codec.Encoder, flags []bool) error {
	buf := enc.Bytes()
	// A single-byte count and one byte per value, plus the request terminator.
	if len(flags) < 1<<7 && cap(buf)-len(buf) >= len(flags)+2 {
		buf = append(buf, byte(len(flags)))
	} else {
		if err := writeFixedListHeader(enc, len(flags), 1); err != nil {
			return err
		}
		buf = enc.Bytes()
	}
	for _, flag := range flags {
		buf = codec.AppendBool(buf, flag)
	}
	*enc = codec.NewEncoder(buf)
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

func encodeBinaryDateTimeList[T any](enc *codec.Encoder, meta ParamMeta, values []T, parse func(T) (time.Time, bool)) error {
	for i, value := range values {
		parsed, valid := parse(value)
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
		return checkedBinaryDateTime(tv)
	case int64:
		return binaryDateTimeFromSeconds(tv)
	case float64:
		return binaryDateTimeFromFloat(tv)
	case string:
		return binaryDateTimeFromText(tv)
	}
	return time.Time{}, false
}

func checkedBinaryDateTime(v time.Time) (time.Time, bool) {
	return v, datetime.ValidSeconds(v.Unix())
}

func binaryDateTimeFromSeconds(seconds int64) (time.Time, bool) {
	return time.Unix(seconds, 0).UTC(), datetime.ValidSeconds(seconds)
}

func binaryDateTimeFromFloat(v float64) (time.Time, bool) {
	seconds, integral := binaryIntFromFloat(v)
	return time.Unix(seconds, 0).UTC(), integral && datetime.ValidSeconds(seconds)
}

func binaryDateTimeFromText(text string) (time.Time, bool) {
	t, err := datetime.ParseRFC3339(text)
	return t, err == nil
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
		return binaryUUIDFromText(tv)
	case uuid.UUID:
		return [16]byte(tv), true
	case [16]byte:
		return tv, true
	}
	return [16]byte{}, false
}

func binaryUUIDFromText(text string) ([16]byte, bool) {
	parsed, err := uuid.Parse(text)
	return parsed, err == nil
}

// Decode once into the request. The wire buffer remains intact for forwarding.
func (d *binaryParamDecoder) readParam(req *Request, index int, meta *ParamMeta) (int, error) {
	if meta.IsList {
		if d.forward {
			n, err := validateForwardList(d.buf, d.off, *meta)
			if err == nil {
				req.setNative(index, paramForwarded, 0)
			}
			return n, err
		}
		slot, n, err := readBinaryList(d.buf, d.off, *meta)
		if err == nil {
			req.storeNative(index, slot)
		}
		return n, err
	}
	buf, off := d.buf, d.off
	switch meta.Type {
	case "Int", "Duration":
		v, n := codec.ReadSvarint(buf, off)
		if n <= 0 {
			if meta.Type == "Int" {
				return 0, fmt.Errorf("param %s: truncated int", meta.Name)
			}
			return 0, fmt.Errorf("param %s: truncated duration", meta.Name)
		}
		kind := paramInt
		if meta.Type == "Duration" {
			kind = paramDuration
		}
		req.setNative(index, kind, uint64(v))
		return n, nil
	case "Float":
		v, n := codec.ReadFixed64(buf, off)
		if n == 0 {
			return 0, fmt.Errorf("param %s: truncated float", meta.Name)
		}
		req.setNative(index, paramFloat, math.Float64bits(v))
		return n, nil
	case "Boolean":
		v, n := codec.ReadBool(buf, off)
		if n == 0 {
			return 0, fmt.Errorf("param %s: truncated bool", meta.Name)
		}
		var word uint64
		if v {
			word = 1
		}
		req.setNative(index, paramBool, word)
		return n, nil
	case "DateTime":
		v, n := codec.ReadDateTime(buf, off)
		if n <= 0 {
			return 0, fmt.Errorf("param %s: invalid datetime", meta.Name)
		}
		req.setTime(index, v)
		return n, nil
	case "UUID":
		_, n := codec.ReadUUID(buf, off)
		if n == 0 {
			return 0, fmt.Errorf("param %s: truncated uuid", meta.Name)
		}
		req.setNative(index, paramUUID, uint64(off))
		return n, nil
	case "String", "Enum", "Decimal":
		return d.readText(req, index, meta)
	case "Bytes", "JSON", "Model", "Sealed":
		return d.readData(req, index, meta)
	default:
		return 0, fmt.Errorf("param %s: unknown type %s", meta.Name, meta.Type)
	}
}

func (d *binaryParamDecoder) readText(req *Request, index int, meta *ParamMeta) (int, error) {
	if d.forward {
		n, err := validateForwardText(d.buf[d.off:], meta)
		if err == nil {
			req.setNative(index, paramForwarded, 0)
		}
		return n, err
	}
	v, n := codec.ReadString(d.buf, d.off)
	if meta.Type != "Decimal" {
		if n == 0 {
			return 0, fmt.Errorf("param %s: truncated string", meta.Name)
		}
		req.storeText(index, v)
		return n, nil
	}
	if n == 0 {
		return 0, fmt.Errorf("param %s: truncated decimal", meta.Name)
	}
	parsed, err := lux.ParseDecimal(v)
	if err != nil {
		return 0, fmt.Errorf("param %s: invalid decimal", meta.Name)
	}
	d.storeDecimal(req, index, parsed)
	return n, nil
}

func (d *binaryParamDecoder) readData(req *Request, index int, meta *ParamMeta) (int, error) {
	value, n := codec.ReadBytes(d.buf, d.off)
	var kind column[byte]
	switch meta.Type {
	case "JSON":
		if n == 0 {
			return 0, fmt.Errorf("param %s: truncated JSON", meta.Name)
		}
		if !jsonutil.ValidUTF8JSON(value) {
			return 0, fmt.Errorf("param %s: invalid JSON", meta.Name)
		}
		if isJSONNull(value) {
			if !meta.Nullable {
				return 0, fmt.Errorf("param %s: expected a non-null JSON value", meta.Name)
			}
			req.markParamNull(index)
			return n, nil
		}
		kind = jsonView
	case "Bytes":
		if n == 0 {
			return 0, fmt.Errorf("param %s: truncated bytes", meta.Name)
		}
		kind = byteView
	default:
		if n == 0 {
			return 0, fmt.Errorf("param %s: truncated %s message", meta.Name, meta.TypeName)
		}
		kind = messageView
	}
	req.storeNative(index, kind.bind(value))
	return n, nil
}

func binaryListHeader(buf []byte, off int, meta *ParamMeta) (int, int, error) {
	count, n := codec.ReadArrayHeader(buf, off)
	if n == 0 {
		return 0, 0, fmt.Errorf("param %s: invalid array header (limit %d)", meta.Name, codec.MaxArrayElements)
	}
	off += n
	if count != 0 && count*binaryMinBytes(meta.Type) > len(buf)-off {
		return 0, 0, fmt.Errorf("param %s: insufficient element bytes for %d %s values", meta.Name, count, meta.Type)
	}
	return count, off, nil
}

func readBinaryList(buf []byte, off int, meta ParamMeta) (binarySlot, int, error) {
	start := off
	count, off, err := binaryListHeader(buf, off, &meta)
	if err != nil {
		return binarySlot{}, 0, err
	}
	var slot binarySlot
	var end int
	switch meta.Type {
	case "Int":
		slot, end, err = intsColumn.store(readBinarySignedArray[int64](buf, off, count, meta.Name, "int"))
	case "Duration":
		slot, end, err = durationsColumn.store(readBinarySignedArray[time.Duration](buf, off, count, meta.Name, "duration"))
	case "Float":
		slot, end, err = floatsColumn.store(readBinaryFloatArray(buf, off, count, meta))
	case "DateTime":
		slot, end, err = timesColumn.store(readBinaryDateTimeArray(buf, off, count, meta))
	case "String", "Enum":
		slot, end, err = textsColumn.store(readBinaryTextArray(buf, off, count, meta))
	case "Decimal":
		slot, end, err = decimalsColumn.store(readBinaryDecimalArray(buf, off, count, meta))
	case "Boolean":
		slot, end, err = flagsColumn.store(readBinaryBoolArray(buf, off, count, meta))
	case "UUID":
		slot, end, err = uuidsColumn.store(readBinaryUUIDArray(buf, off, count))
	case "Bytes":
		slot, end, err = blobsColumn.store(readBinaryBlobArray(buf, off, count, meta))
	case "JSON":
		slot, end, err = documentsColumn.store(readBinaryJSONArray(buf, off, count, meta))
	case "Model", "Sealed":
		slot, end, err = messagesColumn.store(readBinaryMessageArray(buf, off, count, meta))
	default:
		return binarySlot{}, 0, fmt.Errorf("param %s: unknown list type %s", meta.Name, meta.Type)
	}
	if err != nil {
		return binarySlot{}, 0, err
	}
	return slot, end - start, nil
}

// ReadArrayHeader caps count at 1,000,000, so count*16 fits even on
// 32-bit hosts. Element readers still check the full variable-length value.
func binaryMinBytes(kind string) int {
	switch kind {
	case "DateTime":
		return 2
	case "Float":
		return 8
	case "UUID":
		return 16
	default:
		return 1
	}
}

func readBinaryMessageArray(buf []byte, off, count int, meta ParamMeta) (BinaryMessages, int, error) {
	values := make(BinaryMessages, count)
	for i := range values {
		value, consumed := codec.ReadBytes(buf, off)
		if consumed == 0 {
			return nil, 0, fmt.Errorf("param %s: truncated %s message array", meta.Name, meta.TypeName)
		}
		values[i], off = value[:len(value):len(value)], off+consumed
	}
	return values, off, nil
}

func readBinarySignedArray[T ~int64](buf []byte, off, count int, name, label string) ([]T, int, error) {
	switch count {
	case 0:
		return []T{}, off, nil
	case 1:
		if v, n := codec.ReadSvarint(buf, off); n > 0 {
			return []T{T(v)}, off + n, nil
		}
	default:
		values := make([]T, count)
		end, n := codec.ReadSignedValues(buf, off, values)
		if n == count {
			return values, end, nil
		}
	}
	return nil, 0, fmt.Errorf("param %s: truncated %s array", name, label)
}

func readBinaryFloatArray(buf []byte, off, count int, meta ParamMeta) ([]float64, int, error) {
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

func readBinaryDateTimeArray(buf []byte, off, count int, meta ParamMeta) ([]time.Time, int, error) {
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

func readBinaryTextArray(buf []byte, off, count int, meta ParamMeta) ([]string, int, error) {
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

func readBinaryDecimalArray(buf []byte, off, count int, meta ParamMeta) ([]decimal.Decimal, int, error) {
	values := make([]decimal.Decimal, count)
	for i := range values {
		text, consumed := codec.ReadBytes(buf, off)
		coefficient, exponent, ok := decimaltext.ShortParts(text)
		if ok {
			values[i] = decimal.New(coefficient, exponent)
			off += consumed
			continue
		}
		if consumed == 0 || !utf8.Valid(text) {
			return nil, 0, fmt.Errorf("param %s: truncated decimal array", meta.Name)
		}
		parsed, err := lux.ParseDecimal(string(text))
		if err != nil {
			return nil, 0, fmt.Errorf("param %s[%d]: invalid decimal", meta.Name, i)
		}
		values[i], off = parsed, off+consumed
	}
	return values, off, nil
}

func readBinaryBoolArray(buf []byte, off, count int, meta ParamMeta) ([]bool, int, error) {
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

func readBinaryUUIDArray(buf []byte, off, count int) ([]uuid.UUID, int, error) {
	values := make([]uuid.UUID, count)
	for i := range values {
		copy(values[i][:], buf[off:off+16])
		off += 16
	}
	return values, off, nil
}

func readBinaryBlobArray(buf []byte, off, count int, meta ParamMeta) ([][]byte, int, error) {
	values := make([][]byte, count)
	for i := range values {
		value, consumed := codec.ReadBytes(buf, off)
		if consumed == 0 {
			return nil, 0, fmt.Errorf("param %s: truncated bytes array", meta.Name)
		}
		values[i], off = value[:len(value):len(value)], off+consumed
	}
	return values, off, nil
}

func readBinaryJSONArray(buf []byte, off, count int, meta ParamMeta) ([]json.RawMessage, int, error) {
	values := make([]json.RawMessage, count)
	for i := range values {
		value, consumed := codec.ReadBytes(buf, off)
		if consumed == 0 {
			return nil, 0, fmt.Errorf("param %s: truncated JSON array", meta.Name)
		}
		if !jsonutil.ValidUTF8JSON(value) {
			return nil, 0, fmt.Errorf("param %s[%d]: invalid JSON", meta.Name, i)
		}
		values[i], off = json.RawMessage(value[:len(value):len(value)]), off+consumed
	}
	return values, off, nil
}
