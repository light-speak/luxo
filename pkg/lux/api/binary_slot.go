package api

import (
	"encoding/json"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/light-speak/luxo/pkg/lux/datetime"
)

const (
	inlineParams  = 16
	inlineObjects = 1
	// Retain at most 256 overflow slots (6 KiB on 64-bit hosts).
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
	paramExtraObject
)

// The upper bit leaves five bits for the high part of an exact timestamp.
// Ordinary tags stay small and can be compared directly without masking.
const paramTimeFlag paramKind = 1 << 7

// Separate arrays in Request avoid per-slot padding.
type binarySlot struct {
	word uint64
	kind paramKind
	ref  payloadRef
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
	spare, owned := r.paramOverflow, r.ownedOverflow
	*r = Request{}
	if !owned && cap(spare) > 0 && cap(spare) <= maxRetainedSlots {
		clear(spare)
		r.paramOverflow = spare[:0]
	}
}

// Scalar decoding always starts with an empty slot. Mutating an existing
// value must also replace its GC reference via storeNative.
func (r *Request) setNative(index int, kind paramKind, word uint64) {
	if index < inlineParams {
		r.paramWords[index] = word
		r.paramKinds[index] = kind
		return
	}
	slot := &r.paramOverflow[index-inlineParams]
	slot.word, slot.kind = word, kind
}

func (r *Request) storeNative(index int, slot binarySlot) {
	if index < inlineParams {
		r.paramWords[index] = slot.word
		r.paramKinds[index] = slot.kind
		r.paramRefs[index] = slot.ref
		return
	}
	r.paramOverflow[index-inlineParams] = slot
}

// Name lookup returns -1 for a missing name. Its value is an empty slot,
// just like a declared but omitted argument.
func (r *Request) native(index int) binarySlot {
	if uint(index) < inlineParams {
		return binarySlot{word: r.paramWords[index], kind: r.paramKinds[index], ref: r.paramRefs[index]}
	}
	if index < 0 {
		return binarySlot{}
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
	if r.kindAt(index) == paramObject {
		r.paramSlots[0] = nil
	}
	r.storeNative(index, binarySlot{kind: paramNull})
}

// Only explicit calls to the heterogeneous Go setter use object slots.
// Decoding both scalar and structured Binary values uses typed descriptors.
func (r *Request) storeObject(index int, value any) {
	if value == nil {
		r.markParamNull(index)
		return
	}
	if index < inlineParams && (r.paramSlots[0] == nil || r.kindAt(index) == paramObject) {
		r.paramSlots[0] = value
		r.storeNative(index, binarySlot{kind: paramObject})
		return
	}
	r.storeNative(index, extraObject(value))
}

func (r *Request) objectAt(index int) any {
	return r.native(index).object(r)
}

func (r *Request) nameIndex(name string) int {
	if len(r.paramNames) > inlineParams && r.binaryPlan != nil {
		// One-based indices leave the zero value for absent keys.
		return r.binaryPlan.byName[name] - 1
	}
	// A direct scan keeps the small-name lookup inline with typed reads.
	for i, key := range r.paramNames {
		if key == name {
			return i
		}
	}
	return -1
}

func (r *Request) namedSlot(name string) binarySlot {
	return r.native(r.nameIndex(name))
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

// Years 0000..9999 span 39 bits of seconds. Keep the low 34 and all
// 30 nanosecond bits in one word and the upper five in the timestamp tag.
func (r *Request) setTime(index int, v time.Time) {
	seconds := uint64(v.Unix() - datetime.MinSeconds)
	r.setNative(index, paramTimeFlag|paramKind(seconds>>34), seconds<<30|uint64(v.Nanosecond()))
}

func (slot binarySlot) timestamp() time.Time {
	seconds := uint64(slot.kind&^paramTimeFlag)<<34 | slot.word>>30
	return time.Unix(int64(seconds)+datetime.MinSeconds, int64(slot.word&(1<<30-1))).UTC()
}

// Only callers requesting a heterogeneous result (e.g. a handwritten
// stream handler) materialize native slots as interface values.
func (r *Request) paramValue(index int) any {
	// An inline manual value already has the representation the caller needs.
	if uint(index) < inlineParams && r.paramKinds[index] == paramObject {
		return r.paramSlots[0]
	}
	return r.nativeValue(index)
}

func (r *Request) nativeValue(index int) any {
	slot := r.native(index)
	switch slot.kind {
	case paramText:
		return slot.textValue()
	case paramInt:
		return int64(slot.word)
	case paramDuration:
		return time.Duration(slot.word)
	case paramFloat:
		return math.Float64frombits(slot.word)
	case paramBool:
		return slot.word != 0
	case paramBytes:
		return byteView.get(slot)
	case paramJSON:
		return json.RawMessage(jsonView.get(slot))
	case paramMessage:
		return BinaryMessage(messageView.get(slot))
	case paramUUID:
		return uuid.UUID(r.BinaryParams()[slot.word:])
	case paramExtraObject:
		return slot.object(r)
	default:
		if slot.kind&paramTimeFlag != 0 {
			return slot.timestamp()
		}
		return slot.collectionValue(r)
	}
}

func (r *Request) textAt(index int) (string, bool) {
	slot := r.native(index)
	if slot.kind == paramText {
		return slot.textValue(), true
	}
	v, ok := slot.object(r).(string)
	return v, ok
}

func (r *Request) uuidAt(index int) (uuid.UUID, bool) {
	slot := r.native(index)
	if slot.kind == paramUUID {
		return uuid.UUID(r.BinaryParams()[slot.word:]), true
	}
	v, ok := slot.object(r).(uuid.UUID)
	return v, ok
}
