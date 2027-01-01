package luvia

import (
	"encoding/binary"
	"math/bits"
	"slices"

	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

// Merge combines a primary binary response with extend field responses.
//
// The primary response is a standard WriteLuxo output:
//
//	[arenaHeader varint][fieldID][value]...[0x00 end]
//
// Each extend response is a canonical field value (presence marker when
// nullable, then a length-prefixed object or columnar sub-message).
//
// Strategy: strip the primary's end marker, append extend fields (each
// prefixed with its field ID), then write a new end marker.
// This preserves field-ID-based decoding — the client reads fields by ID,
// not by position, so ordering doesn't matter.
//
// Returns the merged binary response.
func Merge(primary []byte, extends []ExtendResult) []byte {
	if len(extends) == 0 {
		return primary
	}
	return AppendMerged(nil, primary, extends)
}

// AppendMerged appends already validated messages with a one-byte end marker
// to caller-owned storage.
// Source buffers must not overlap dst's backing array and remain unchanged.
// With sufficient capacity, no intermediate merged message is allocated.
func AppendMerged(dst, primary []byte, extends []ExtendResult) []byte {
	if len(extends) == 0 {
		return append(dst, primary...)
	}

	primaryEnd := len(primary)
	if primaryEnd > 0 && primary[primaryEnd-1] == 0 {
		primaryEnd--
	}
	// A single extension with a one-byte field ID has a fixed framing size.
	if len(extends) == 1 {
		ext := extends[0]
		if len(ext.Data) != 0 && uint64(ext.FieldID) < 1<<7 {
			result := append(slices.Grow(dst, primaryEnd+len(ext.Data)+2), primary[:primaryEnd]...)
			result = append(result, byte(ext.FieldID))
			result = append(result, ext.Data...)
			return append(result, 0)
		}
	}
	return appendResolved(dst, primary[:primaryEnd], extends, nil)
}

func appendResolved(dst, primary []byte, extends []ExtendResult, trailer []byte) []byte {
	totalSize := len(primary) + 1 + len(trailer) // includes the new end marker
	for _, ext := range extends {
		if len(ext.Data) > 0 {
			totalSize += max(1, (bits.Len64(uint64(ext.FieldID))+6)/7) + len(ext.Data) // fieldID varint + value bytes
		}
	}
	result := append(slices.Grow(dst, totalSize), primary...)

	// Append each extend field: [fieldID varint][value data]
	for _, ext := range extends {
		if len(ext.Data) == 0 {
			continue
		}
		result = codec.AppendVarint(result, uint64(ext.FieldID))
		result = append(result, ext.Data...)
	}

	return append(append(result, 0), trailer...)
}

// ExtendResult holds the resolved data for one extend field.
type ExtendResult struct {
	FieldID int    // field ID in the parent model
	Data    []byte // canonical value or consecutive values for the entire column
}

// BinaryKeys stores primary-key values exactly as encoded on the wire. The
// gateway can forward them as a list parameter without decoding, reflection,
// or per-key allocation.
type BinaryKeys struct {
	count      int
	values     []byte // When non-nil, its capacity stops before the validated terminator.
	fieldStart int
	fieldEnd   int
}

func (k BinaryKeys) bodyEnd() int {
	return k.fieldEnd - len(k.values) + cap(k.values)
}

// Len returns the number of encoded keys.
func (k BinaryKeys) Len() int {
	return k.count
}

// EncodeParam wraps the raw values as a list parameter message.
func (k BinaryKeys) EncodeParam(fieldID int) []byte {
	result := make([]byte, 0, len(k.values)+22)
	result = codec.AppendVarint(result, uint64(fieldID))
	result = codec.AppendVarint(result, uint64(k.count))
	result = append(result, k.values...)
	return append(result, 0)
}

// EncodeResolveParams uses registered parameter IDs without re-encoding keys.
// The caller validates the parameter IDs and shape against resolver metadata.
func (k BinaryKeys) EncodeResolveParams(shape, keysID, shapeID int) []byte {
	result := k.EncodeParam(keysID)
	result = codec.AppendVarint(result[:len(result)-1], uint64(shapeID))
	result = codec.AppendSvarint(result, int64(shape))
	return append(result, 0)
}

// ExtractPrimaryKeys extracts one primary key while preserving its wire
// representation. This is the single-record federation path.
func ExtractPrimaryKeys(primary []byte, keyField *schema.Field, model *schema.Model, registry *schema.Schema) (BinaryKeys, bool) {
	if len(primary) == 0 || keyField == nil || model == nil || registry == nil || !isFederationKeyType(keyField.Type) || keyField.Nullable || keyField.IsList {
		return BinaryKeys{}, false
	}
	dec := codec.NewDecoder(primary)
	dec.ReadArenaSize()
	var keyFieldStart, keyValueStart, keyFieldEnd int
	for {
		fieldStart := dec.Offset()
		if !dec.NextField() {
			if dec.Finish() != nil || keyFieldEnd == 0 {
				return BinaryKeys{}, false
			}
			return BinaryKeys{
				count:      1,
				values:     primary[keyValueStart:keyFieldEnd:fieldStart],
				fieldStart: keyFieldStart,
				fieldEnd:   keyFieldEnd,
			}, true
		}
		fieldID := dec.FieldID()
		field := model.FieldByID(fieldID)
		if field == nil {
			return BinaryKeys{}, false
		}
		start := dec.Offset()
		if !skipResponseField(dec, field, registry, false, 0) {
			return BinaryKeys{}, false
		}
		if fieldID == keyField.ID {
			if keyFieldEnd != 0 {
				return BinaryKeys{}, false
			}
			keyFieldStart, keyValueStart, keyFieldEnd = fieldStart, start, dec.Offset()
		}
	}
}

// ExtractID reads the id field from a primary binary response using schema type info.
// Handles any field ordering by skipping fields of known types.
// Returns (id, true) only after the complete parent boundary is validated.
func ExtractID(primary []byte, idFieldID int, fieldTypes map[int]codec.FieldSkipType) (int64, bool) {
	if len(primary) == 0 {
		return 0, false
	}
	dec := codec.NewDecoder(primary)
	dec.SkipArenaHeader()
	var id int64
	found := false
	for dec.NextField() {
		fid := dec.FieldID()
		if fid == idFieldID {
			if found {
				return 0, false
			}
			id, found = dec.ReadInt(), true
		} else {
			// Skip this field based on its known type.
			st, ok := fieldTypes[fid]
			if !ok {
				return 0, false
			}
			skipField(dec, st)
		}
		if dec.Err() != nil {
			return 0, false
		}
	}
	if !found || dec.Finish() != nil {
		return 0, false
	}
	return id, true
}

// skipField advances the decoder past one field value of the given type.
// skipField advances the decoder past one field value. Zero allocation.
func skipField(dec *codec.Decoder, st codec.FieldSkipType) {
	dec.SkipValue(st)
}

// --- Columnar (list) federation ---

// ExtractIDColumn reads the ID column values from columnar-encoded data.
// Uses the model schema to skip non-ID columns (need type info to advance past column data).
// Returns nil for an invalid parent or a key that is not a non-null scalar Int.
func ExtractIDColumn(data []byte, idFieldID int, model *schema.Model) []int64 {
	if model == nil {
		return nil
	}
	field := model.FieldByID(idFieldID)
	if field == nil || field.Type != schema.FieldInt || field.Nullable || field.IsList {
		return nil
	}
	r := codec.NewColumnarReader(data)
	if r.Err() != nil || r.Count() == 0 {
		return nil
	}
	var ids []int64
	for {
		columnStart := r.Offset()
		if !r.NextColumn() {
			end, size := codec.ReadVarint(data, columnStart)
			if r.Err() != nil || size <= 0 || end != 0 || columnStart+size != len(data) {
				return nil
			}
			return ids
		}
		column := model.FieldByID(r.FieldID())
		if column == nil {
			return nil
		}
		if column.ID == idFieldID {
			if ids != nil {
				return nil
			}
			ids = r.ReadColumnInt()
		} else {
			skipColumnarColumn(r, column)
		}
		if r.Err() != nil {
			return nil
		}
	}
}

// ExtractPrimaryKeyColumn extracts a complete primary-key column while
// preserving its wire representation. The returned bytes reference data.
func ExtractPrimaryKeyColumn(data []byte, keyField *schema.Field, model *schema.Model) (BinaryKeys, bool) {
	keys, _, ok := extractPrimaryKeyColumn(data, keyField, model, false)
	return keys, ok
}

// ExtractPrimaryKeyPage validates a columnar page and its three metadata values.
// The returned offset separates columns (including their terminator) from metadata.
// Both slices may then be merged without copying or re-encoding pagination values.
func ExtractPrimaryKeyPage(data []byte, keyField *schema.Field, model *schema.Model) (BinaryKeys, int, bool) {
	keys, end, ok := extractPrimaryKeyColumn(data, keyField, model, true)
	if !ok {
		return BinaryKeys{}, 0, false
	}
	tail := codec.NewDecoder(data[end:])
	tail.ReadInt()
	tail.ReadInt()
	tail.ReadInt()
	if tail.Finish() != nil {
		return BinaryKeys{}, 0, false
	}
	return keys, end, true
}

// MergeColumnar appends extend field columns to a columnar-encoded response.
// Each ExtendColumnResult represents one extend field with per-record blob data.
//
// Format of extend column: [fieldID varint][blob0][blob1]...[blobN]
// Each blob already includes its optional presence marker and length prefix.
// The body is WriteColumnar output for a list or WriteLuxo for an object.
//
// Strategy: strip the end marker (0x00), append extend columns, new end marker.
func MergeColumnar(primary []byte, extends []ExtendColumnResult) []byte {
	if len(extends) == 0 {
		return primary
	}
	return AppendMergedColumnar(nil, primary, extends)
}

// AppendMergedColumnar appends validated columns with a one-byte end marker
// directly to owned output.
// A row uses the same field layout with exactly one blob per extend field.
// Source buffers must not overlap dst's backing array and remain unchanged.
func AppendMergedColumnar(dst, primary []byte, extends []ExtendColumnResult) []byte {
	return appendMergedColumnar(dst, nil, primary, extends, len(primary))
}

// AppendMergedSelected omits a federation-only primary key while appending
// validated fields. keys must come from the same unchanged primary message.
// It copies each retained byte once, without decoding or an intermediate buffer.
func AppendMergedSelected(dst, primary []byte, extends []ExtendColumnResult, keys BinaryKeys, includeKey bool) []byte {
	if keys.count == 0 {
		return AppendMergedColumnar(dst, primary, extends)
	}
	var prefix []byte
	start := 0
	if !includeKey {
		prefix, start = primary[:keys.fieldStart], keys.fieldEnd
	}
	// Keep the verified field boundary. A preceding payload byte can also
	// have its high bit set.
	return appendMergedColumnar(dst, prefix, primary[start:], extends, keys.bodyEnd()-start)
}

func appendMergedColumnar(dst, prefix, primary []byte, extends []ExtendColumnResult, primaryEnd int) []byte {
	if len(extends) == 0 {
		return append(append(dst, prefix...), primary...)
	}

	// A validated boundary precedes the complete marker. With no boundary,
	// the ordinary caller passes len(primary) for the one-byte marker check.
	if primaryEnd == len(primary) && primaryEnd > 0 && primary[primaryEnd-1] == 0 {
		primaryEnd--
	}
	totalSize := len(prefix) + primaryEnd + 1 // includes the new end marker
	if len(extends) == 1 {
		ext := &extends[0]
		if fieldID := uint64(ext.FieldID); len(ext.Blobs) == 1 && fieldID > 0 && fieldID < 0x80 {
			// One blob with a one-byte field ID needs no sizing or output loop.
			blob := ext.Blobs[0]
			result := slices.Grow(dst, totalSize+1+len(blob))
			result = append(result, prefix...)
			result = append(result, primary[:primaryEnd]...)
			result = append(result, byte(fieldID))
			result = append(result, blob...)
			return append(result, 0)
		}
	}
	for _, ext := range extends {
		if len(ext.Blobs) == 0 {
			continue
		}
		totalSize += max(1, (bits.Len64(uint64(ext.FieldID))+6)/7) // fieldID varint overhead
		for _, blob := range ext.Blobs {
			totalSize += len(blob) // Each blob already contains its varint length.
		}
	}
	result := slices.Grow(dst, totalSize)
	result = append(result, prefix...)
	result = append(result, primary[:primaryEnd]...)

	// Append extend columns
	for _, ext := range extends {
		if len(ext.Blobs) == 0 {
			continue
		}
		result = codec.AppendVarint(result, uint64(ext.FieldID))
		for _, blob := range ext.Blobs {
			result = append(result, blob...)
		}
	}

	// New end marker
	result = append(result, 0x00)
	return result
}

// ExtendColumnResult holds per-record blob data for one extend field.
type ExtendColumnResult struct {
	FieldID int      // field ID in the parent model
	Blobs   [][]byte // canonical field values, one per record (index = record index)
}

// ParseGroupedResponse indexes canonical relation values in request key order.
// Each value is [present?][length][sub-message], exactly as embedded in a row
// or column. A null is a one-byte value, never an omitted field. The returned
// slices borrow resp; callers must keep it alive until merging completes.
func ParseGroupedResponse(resp []byte, nullable bool) [][]byte {
	keyCount, n := codec.ReadVarint(resp, 0)
	if n <= 0 || keyCount > codec.MaxArrayElements || keyCount > uint64(len(resp)-n) {
		return nil
	}
	off := n
	blobs := make([][]byte, int(keyCount))
	for i := range blobs {
		start := off
		if nullable {
			if off >= len(resp) || resp[off] > 1 {
				return nil
			}
			off++
			if resp[start] == 0 {
				blobs[i] = resp[start:off]
				continue
			}
		}
		body, consumed := codec.ReadBytes(resp, off)
		if consumed <= 0 || len(body) == 0 {
			return nil
		}
		off += consumed
		blobs[i] = resp[start:off]
	}
	if off != len(resp) {
		return nil
	}
	return blobs
}

// ValidateResolvedFields checks child boundaries without decoding models or
// converting row/column formats. Missing required values and malformed children
// fail the entire group before the gateway publishes any bytes.
func ValidateResolvedFields(blobs [][]byte, step ExtendStep, registry *schema.Schema) bool {
	if registry == nil {
		return false
	}
	fields, ok := nestedResponseFields(registry, step.ModelName)
	if !ok {
		return false
	}
	for _, blob := range blobs {
		dec := codec.NewDecoder(blob)
		if step.Nullable && !dec.ReadBool() {
			if dec.Finish() != nil {
				return false
			}
			continue
		}
		body := dec.ReadBytes()
		if dec.Finish() != nil || !skipModelResponse(body, fields, registry, step.IsList, 0) {
			return false
		}
	}
	return true
}

// ReadResolvedColumn validates a grouped relation and borrows its complete
// field payload. The count belongs to the RPC envelope, only the values are
// part of the parent column. No output is published before full validation.
// The caller must retain the response without mutation until merging finishes.
func ReadResolvedColumn(response []byte, expected int, step ExtendStep, registry *schema.Schema) ([]byte, bool) {
	count, n := codec.ReadVarint(response, 0)
	if n <= 0 || count != uint64(expected) || count > codec.MaxArrayElements || expected > len(response)-n || registry == nil {
		return nil, false
	}
	fields, ok := nestedResponseFields(registry, step.ModelName)
	if !ok {
		return nil, false
	}
	offset := n
	for range expected {
		if step.Nullable {
			present, size := codec.ReadBool(response, offset)
			if size == 0 {
				return nil, false
			}
			offset += size
			if !present {
				continue
			}
		}
		body, consumed := codec.ReadBytes(response, offset)
		if consumed == 0 || len(body) == 0 || !skipModelResponse(body, fields, registry, step.IsList, 0) {
			return nil, false
		}
		offset += consumed
	}
	if offset != len(response) {
		return nil, false
	}
	return response[n:offset:offset], true
}

// MergeResolved merges validated relation columns into an exclusively owned
// response. The keys must come from frame[start:end] and all readers must
// have finished. Field data must not overlap frame's backing array.
// The prefix before start and the validated page metadata after end are retained.
func MergeResolved(frame []byte, start, end int, extends []ExtendResult, keys BinaryKeys, includeKey bool) []byte {
	if keys.count == 0 {
		return frame
	}
	if len(extends) == 0 {
		if includeKey {
			return frame
		}
		return append(frame[:start+keys.fieldStart], frame[start+keys.fieldEnd:]...)
	}

	dst := compactResolvedPrimary(frame, start, keys, includeKey)
	if end == len(frame) {
		return AppendMerged(dst, nil, extends)
	}

	// ExtractPrimaryKeyPage validates three varints. Save the exact bytes
	// before appending fields can overwrite them.
	var saved [3 * binary.MaxVarintLen64]byte
	trailer := append(saved[:0], frame[end:]...)
	return appendResolved(dst, nil, extends, trailer)
}

func compactResolvedPrimary(frame []byte, start int, keys BinaryKeys, includeKey bool) []byte {
	primary := frame[:start+keys.bodyEnd()]
	if includeKey {
		return primary
	}
	return append(primary[:start+keys.fieldStart], primary[start+keys.fieldEnd:]...)
}

// MergeResolvedField receives a single resolver response into an unpublished,
// exclusively owned frame. The keys must come from frame[start:end] and the
// resolver parameters must already be independent of it. As with MergeResolved,
// a validated page trailer may follow end.
// read appends one resolver response and returns the full slice and its validated
// field payload suffix. On error only the unpublished part of frame may change.
func MergeResolvedField(frame []byte, start, end int, keys BinaryKeys, includeKey bool, fieldID int, read func([]byte) ([]byte, []byte, error)) ([]byte, error) {
	var metadata [3 * binary.MaxVarintLen64]byte
	trailer := append(metadata[:0], frame[end:]...)
	dst := compactResolvedPrimary(frame, start, keys, includeKey)
	fieldStart := len(dst)
	columnStart := fieldStart + encodedVarintWidth(uint64(fieldID))
	// For a canonical count, the column bytes land in their final location.
	responseStart := max(start, columnStart-encodedVarintWidth(uint64(keys.count)))
	var primaryTail [binary.MaxVarintLen64]byte
	var saved []byte
	if responseStart < fieldStart {
		saved = append(primaryTail[:0], dst[responseStart:]...)
	} else {
		dst = slices.Grow(dst, responseStart-fieldStart)
	}

	reply, column, err := read(dst[:responseStart])
	if err != nil {
		return nil, err
	}
	columnEnd := columnStart + len(column)
	if columnEnd != len(reply) {
		// An overlong count borrowed extra space. Move the validated suffix left.
		copy(reply[columnStart:], column)
	}
	copy(reply[responseStart:], saved)
	reply = codec.AppendVarint(reply[:fieldStart], uint64(fieldID))
	return append(append(reply[:columnEnd], 0), trailer...), nil
}

func encodedVarintWidth(value uint64) int {
	return (bits.Len64(value|1) + 6) / 7
}
