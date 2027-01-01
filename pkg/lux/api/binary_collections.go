package api

import (
	"encoding/json"
	"time"
	"unsafe"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// A native value is a scalar word or an owned Go slice/string descriptor.
// The GC traces data even when this request is the last remaining reference.
// Never store a uintptr, a pointer into a temporary slice header, a wire
// length, or a caller-supplied kind in these descriptors.
type payloadRef struct {
	data unsafe.Pointer
}

type columnElement interface {
	int64 | time.Duration | float64 | time.Time | string | decimal.Decimal |
		bool | uuid.UUID | []byte | json.RawMessage | byte
}

// Each tag binds one Go element type to both sides of a descriptor.
// A decoded list owns its elements. Byte views borrow the request buffer.
// SliceData and Slice operate on exactly the same allocation, element type,
// and Go length. Reading a slot never exposes spare capacity.
type column[T columnElement] paramKind

const (
	intsColumn      = column[int64](paramInts)
	durationsColumn = column[time.Duration](paramDurations)
	floatsColumn    = column[float64](paramFloats)
	timesColumn     = column[time.Time](paramTimes)
	textsColumn     = column[string](paramStrings)
	decimalsColumn  = column[decimal.Decimal](paramDecimals)
	flagsColumn     = column[bool](paramBools)
	uuidsColumn     = column[uuid.UUID](paramUUIDs)
	blobsColumn     = column[[]byte](paramBlobs)
	documentsColumn = column[json.RawMessage](paramDocuments)
	messagesColumn  = column[[]byte](paramMessages)
	byteView        = column[byte](paramBytes)
	jsonView        = column[byte](paramJSON)
	messageView     = column[byte](paramMessage)
)

func (c column[T]) bind(values []T) binarySlot {
	return binarySlot{kind: paramKind(c), word: uint64(len(values)), ref: payloadRef{unsafe.Pointer(unsafe.SliceData(values))}}
}

func (c column[T]) store(values []T, end int, err error) (binarySlot, int, error) {
	if err != nil {
		return binarySlot{}, 0, err
	}
	return c.bind(values), end, nil
}

func (c column[T]) get(slot binarySlot) []T {
	if slot.kind != paramKind(c) {
		return nil
	}
	return c.slice(slot)
}

// slice is called only after the native type has been checked.
func (c column[T]) slice(slot binarySlot) []T {
	return unsafe.Slice((*T)(slot.ref.data), int(slot.word))
}

// A native column always has storage, even for an empty list.
// Only the manual setter can supply a typed nil slice. Keep the success
// flag separate so it cannot be confused with an absent or mistyped slot.
type columnRead[T columnElement] struct {
	value []T
	kind  paramKind
	ok    bool
}

func (c column[T]) read(r *Request, slot binarySlot) columnRead[T] {
	if slot.kind == paramKind(c) && slot.ref.data != nil {
		return columnRead[T]{value: c.slice(slot), ok: true}
	}
	values, ok := slot.manual(r).value.([]T)
	return columnRead[T]{value: values, kind: slot.kind, ok: ok}
}

func (v columnRead[T]) checked(name string) ([]T, error) {
	if !v.ok {
		return nil, binaryValueError(name, v.kind)
	}
	return v.value, nil
}

// StringData is paired only with String. Never hand a text pointer to a
// mutable byte reader. The decoder copies wire text before binding it.
func (r *Request) storeText(index int, text string) {
	r.storeNative(index, binarySlot{kind: paramText, word: uint64(len(text)), ref: payloadRef{unsafe.Pointer(unsafe.StringData(text))}})
}

func (slot binarySlot) textValue() string {
	if slot.kind != paramText {
		return ""
	}
	return unsafe.String((*byte)(slot.ref.data), int(slot.word))
}

func (d *binaryParamDecoder) storeDecimal(r *Request, index int, v decimal.Decimal) {
	if !d.decimalSet {
		d.decimalSet = true
		r.decimal = v
		r.setNative(index, paramDecimal, 0)
		return
	}
	p := new(decimal.Decimal)
	*p = v
	r.storeNative(index, binarySlot{kind: paramDecimal, ref: payloadRef{unsafe.Pointer(p)}})
}

func (slot binarySlot) decimalValue(r *Request) decimal.Decimal {
	if slot.kind != paramDecimal {
		return decimal.Decimal{}
	}
	if slot.ref.data == nil {
		return r.decimal
	}
	return *(*decimal.Decimal)(slot.ref.data)
}

// An extension supplied by a Go caller might be a user-defined type.
// Keep each extra value immutable so copies of the inline slots are independent.
type manualObject struct{ value any }

func extraObject(value any) binarySlot {
	return binarySlot{kind: paramExtraObject, ref: payloadRef{unsafe.Pointer(&manualObject{value})}}
}

func (slot binarySlot) object(r *Request) any {
	return slot.manual(r).value
}

func (slot binarySlot) manual(r *Request) manualObject {
	switch slot.kind {
	case paramObject:
		return manualObject{r.paramSlots[0]}
	case paramExtraObject:
		return *(*manualObject)(slot.ref.data)
	}
	return manualObject{}
}

// Only requested by the dynamic stream adapter.
func (slot binarySlot) collectionValue(r *Request) any {
	switch slot.kind {
	case paramInts:
		return intsColumn.get(slot)
	case paramDurations:
		return durationsColumn.get(slot)
	case paramFloats:
		return floatsColumn.get(slot)
	case paramTimes:
		return timesColumn.get(slot)
	case paramStrings:
		return textsColumn.get(slot)
	case paramDecimals:
		return decimalsColumn.get(slot)
	case paramBools:
		return flagsColumn.get(slot)
	case paramUUIDs:
		return uuidsColumn.get(slot)
	case paramBlobs:
		return blobsColumn.get(slot)
	case paramDocuments:
		return documentsColumn.get(slot)
	case paramDecimal:
		return slot.decimalValue(r)
	case paramMessages:
		return BinaryMessages(messagesColumn.get(slot))
	}
	return nil
}
