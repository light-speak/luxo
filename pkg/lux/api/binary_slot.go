package api

import (
	"encoding/json"
	"math"
	"slices"
	"time"

	"github.com/google/uuid"
)

const (
	inlineParams  = 16
	inlineObjects = 1
	// Cap recycled pointer-free slots at 4 KiB per request.
	maxRetainedSlots = 256
)

type paramKind uint8

const (
	paramEmpty paramKind = iota
	paramNull
	paramObject
	paramText
	paramInt
	paramDuration
	paramFloat
	paramBool
	paramDateTime
	paramBytes
	paramJSON
	paramMessage
	paramUUID
	paramInts
	paramDurations
	paramFloats
	paramTimes
	paramStrings
	paramDecimals
	paramBools
	paramUUIDs
	paramBlobs
	paramDocuments
	paramMessages
	paramDecimal
	paramForwarded
)

// Separate arrays in Request avoid per-slot padding. The second word is
// nanoseconds for DateTime or the start of a validated byte range.
type binarySlot struct {
	word  uint64
	extra uint32
	kind  paramKind
}

func (r *Request) allocateParamOverflow(count int) {
	if count <= inlineParams {
		return
	}
	n := count - inlineParams
	if cap(r.paramOverflow) < n {
		r.paramOverflow = make([]binarySlot, n)
		return
	}
	r.paramOverflow = r.paramOverflow[:n]
	clear(r.paramOverflow)
}

func (r *Request) resetBinary() {
	if r.paramOverflow == nil && r.collections == nil {
		*r = Request{}
		return
	}
	r.resetWithScratch()
}

func (r *Request) resetWithScratch() {
	spare, collections := r.paramOverflow, r.collections
	*r = Request{}
	if collections != nil {
		collections.reset()
		r.collections = collections
	}
	if cap(spare) > 0 && cap(spare) <= maxRetainedSlots {
		r.paramOverflow = spare[:0]
	}
}

func (r *Request) setNative(index int, kind paramKind, word uint64, extra uint32) {
	if index < inlineParams {
		r.paramWords[index] = word
		r.paramExtra[index] = extra
		r.paramKinds[index] = kind
		return
	}
	slot := &r.paramOverflow[index-inlineParams]
	slot.word, slot.extra, slot.kind = word, extra, kind
}

func (r *Request) native(index int) binarySlot {
	if index < inlineParams {
		return binarySlot{word: r.paramWords[index], extra: r.paramExtra[index], kind: r.paramKinds[index]}
	}
	return r.paramOverflow[index-inlineParams]
}

func (r *Request) kindAt(index int) paramKind {
	if index < inlineParams {
		return r.paramKinds[index]
	}
	return r.paramOverflow[index-inlineParams].kind
}

func (r *Request) paramPresent(index int) bool {
	return r.kindAt(index) != paramEmpty
}

func (r *Request) paramIsNull(index int) bool {
	return r.kindAt(index) == paramNull
}

func (r *Request) markParamPresent(index int) { r.paramKinds[index] = paramObject }

func (r *Request) markParamNull(index int) {
	// Retain spilled positions so alternating null and value cannot grow the table.
	// Another field can immediately reuse the inline entry.
	slot := r.native(index)
	switch slot.kind {
	case paramNull:
		return
	case paramObject:
		*r.objectRef(slot.word) = nil
	default:
		slot.word = 0
	}
	r.setNative(index, paramNull, slot.word, 0)
}

// Additional heterogeneous inputs are never needed by native Binary calls.
// The first spill needs one object, with room for more descriptor entries.
type manualValues struct {
	first any
	rest  []any
}

// Only manual setters and the JSON adapter supply dynamic values. Keep the
// first one inline regardless of parameter order.
func (r *Request) storeObject(index int, value any) {
	if value == nil {
		r.markParamNull(index)
		return
	}
	if slot := r.native(index); slot.kind == paramObject || (slot.kind == paramNull && slot.word != 0) {
		*r.objectRef(slot.word) = value
		r.setNative(index, paramObject, slot.word, 0)
		return
	}
	var position uint64
	if r.paramSlots[0] == nil {
		r.paramSlots[0] = value
	} else if r.paramObjects == nil {
		r.paramObjects = &manualValues{first: value}
		position = 1
	} else {
		r.paramObjects.rest = append(r.paramObjects.rest, value)
		position = 1 + uint64(len(r.paramObjects.rest))
	}
	r.setNative(index, paramObject, position, 0)
}

func (r *Request) objectRef(position uint64) *any {
	if position == 0 {
		return &r.paramSlots[0]
	}
	if position == 1 {
		return &r.paramObjects.first
	}
	return &r.paramObjects.rest[position-2]
}

func (slot binarySlot) object(r *Request) any {
	if slot.kind == paramObject {
		return *r.objectRef(slot.word)
	}
	return nil
}

func (r *Request) objectAt(index int) any {
	return r.native(index).object(r)
}

func (r *Request) nameIndex(name string) int {
	if len(r.paramNames) > inlineParams && r.binaryPlan != nil {
		// One-based indices leave the zero value for absent keys.
		return r.binaryPlan.byName[name] - 1
	}
	return slices.Index(r.paramNames, name)
}

func (r *Request) paramIndex(name string) int {
	if i := r.nameIndex(name); i >= 0 && r.paramPresent(i) {
		return i
	}
	return -1
}

func (r *Request) intAt(index int) (int64, bool) {
	if index < inlineParams && r.paramKinds[index] == paramInt {
		return int64(r.paramWords[index]), true
	}
	return r.intFallback(index)
}

func (r *Request) intFallback(index int) (int64, bool) {
	slot := r.native(index)
	if slot.kind == paramInt {
		return int64(slot.word), true
	}
	v, ok := slot.object(r).(int64)
	return v, ok
}

func (r *Request) setRange(index int, kind paramKind, start uint64, value []byte) {
	if start < math.MaxUint32 {
		r.setNative(index, kind, uint64(len(value)), uint32(start))
		return
	}
	// Direct Go callers may provide a buffer beyond transport limits.
	// Preserve the full offset instead of narrowing it to an inline index.
	wide := ensureColumn(&r.collectionStorage().wide)
	r.setNative(index, kind, wide.add(value[:len(value):len(value)]), math.MaxUint32)
}

func (slot binarySlot) byteRange(r *Request) []byte {
	if slot.extra == math.MaxUint32 {
		return r.collections.wide.get(slot.word)
	}
	start := int(slot.extra)
	end := start + int(slot.word)
	return r.binaryParams[start:end:end]
}

func (slot binarySlot) timestamp() time.Time {
	return time.Unix(int64(slot.word), int64(slot.extra)).UTC()
}

// Only callers requesting a heterogeneous result (e.g. a handwritten
// stream handler) materialize native slots as interface values.
func (r *Request) paramValue(index int) any {
	slot := r.native(index)
	switch slot.kind {
	case paramText:
		return r.textValue(slot.word)
	case paramInt:
		return int64(slot.word)
	case paramDuration:
		return time.Duration(slot.word)
	case paramFloat:
		return math.Float64frombits(slot.word)
	case paramBool:
		return slot.word != 0
	case paramDateTime:
		return slot.timestamp()
	case paramBytes:
		return slot.byteRange(r)
	case paramJSON:
		return json.RawMessage(slot.byteRange(r))
	case paramMessage:
		return BinaryMessage(slot.byteRange(r))
	case paramUUID:
		return uuid.UUID(r.binaryParams[slot.word:])
	case paramObject:
		return slot.object(r)
	default:
		return r.collections.value(slot)
	}
}

// The first owned string keeps its descriptor inline. Only multiple text parameters
// need a separate table, with one descriptor per additional string.
func (d *binaryParamDecoder) storeText(req *Request, index int, text string) {
	if !d.textSet {
		d.textSet = true
		req.paramText = text
		req.setNative(index, paramText, 0, 0)
		return
	}
	if req.paramStrings == nil {
		req.paramStrings = make([]string, 0, d.lookup.textCount-1)
	}
	req.paramStrings = append(req.paramStrings, text)
	req.setNative(index, paramText, uint64(len(req.paramStrings)), 0)
}

func (r *Request) textValue(i uint64) string {
	if i == 0 {
		return r.paramText
	}
	return r.paramStrings[i-1]
}

func (r *Request) textAt(index int) (string, bool) {
	slot := r.native(index)
	if slot.kind == paramText {
		return r.textValue(slot.word), true
	}
	v, ok := slot.object(r).(string)
	return v, ok
}

func (r *Request) uuidAt(index int) (uuid.UUID, bool) {
	slot := r.native(index)
	if slot.kind == paramUUID {
		return uuid.UUID(r.binaryParams[slot.word:]), true
	}
	v, ok := slot.object(r).(uuid.UUID)
	return v, ok
}
