package api

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"time"

	"github.com/light-speak/luxo/pkg/lux"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/shopspring/decimal"
)

const minSignedListReservation = 32

// Keep the legacy empty-list and error ordering for recognized Go slice
// types whose elements cannot be encoded as the requested wire type.
func rejectTypedList[T any](enc *codec.Encoder, meta ParamMeta, values []T) error {
	if err := enc.WriteArrayHeader(len(values)); err != nil {
		return err
	}
	switch meta.Type {
	case "Int", "Duration", "Float", "String", "Enum", "Decimal", "Boolean", "DateTime", "UUID", "Bytes", "JSON":
		if len(values) != 0 {
			return binaryListElementError(meta, 0, values[0])
		}
		return nil
	}
	return fmt.Errorf("param %s: unknown type %s", meta.Name, meta.Type)
}

func encodeTypedIntegerList[T int | int64](enc *codec.Encoder, meta ParamMeta, values []T) error {
	switch meta.Type {
	case "Int", "Duration":
		return encodeSignedList(enc, values)
	case "Float":
		return encodeFloats(enc, meta, values)
	default:
		return rejectTypedList(enc, meta, values)
	}
}

func encodeSignedList[T int | int64 | time.Duration](enc *codec.Encoder, values []T) error {
	count := len(values)
	if count >= minSignedListReservation && count <= codec.MaxArrayElements {
		buf := enc.Bytes()
		overhead := listOverhead(count)
		available := cap(buf) - len(buf)
		if available < overhead+count*binary.MaxVarintLen64 {
			if need := overhead + signedListSize(values); need > available {
				*enc = codec.NewEncoder(growListBuffer(buf, need))
			}
		}
	}
	if err := enc.WriteArrayHeader(count); err != nil {
		return err
	}
	buf := enc.Bytes()
	for _, value := range values {
		buf = codec.AppendSvarint(buf, int64(value))
	}
	*enc = codec.NewEncoder(buf)
	return nil
}

// Both callers have already checked that the list cannot fit. Copy just
// the live prefix. Appending a temporary slice to buf[:cap(buf)] also
// copies unused bytes and materializes the temporary in race builds.
func growListBuffer(buf []byte, additional int) []byte {
	// Keep growth geometric across multiple list parameters, even when
	// the next field only misses the current capacity by a few bytes.
	growth := cap(buf) / 4
	if cap(buf) < 256 {
		growth = cap(buf)
	}
	dst := make([]byte, len(buf), max(len(buf)+additional, cap(buf)+growth))
	copy(dst, buf)
	return dst
}

func listOverhead(count int) int {
	// The array count and one byte for the request terminator.
	return 1 + (bits.Len(uint(count)|1)+6)/7
}

// Only fixed-width values with no per-item validation may eagerly reserve
// the entire payload. Leave oversized counts for the codec to reject.
func writeFixedListHeader(enc *codec.Encoder, count, width int) error {
	if count <= codec.MaxArrayElements {
		buf := enc.Bytes()
		if need := listOverhead(count) + count*width; need > cap(buf)-len(buf) {
			*enc = codec.NewEncoder(growListBuffer(buf, need))
		}
	}
	return enc.WriteArrayHeader(count)
}

func signedListSize[T int | int64 | time.Duration](values []T) (size int) {
	for _, value := range values {
		v := int64(value)
		// ZigZag adds a low sign bit to v for nonnegative values, or to ^v for negative ones.
		size += 1 + bits.Len64(uint64(v^(v>>63)))/7
	}
	return size
}

func encodeTypedFloatList(enc *codec.Encoder, meta ParamMeta, values []float64) error {
	switch meta.Type {
	case "Float":
		return encodeFloats(enc, meta, values)
	case "Int":
		return encodeIntegralFloats(enc, meta, values)
	case "DateTime":
		return encodeTypedDateTimeList(enc, meta, values, binaryDateTimeFromFloat)
	default:
		return rejectTypedList(enc, meta, values)
	}
}

func encodeFloats[T int | int64 | float64](enc *codec.Encoder, meta ParamMeta, values []T) error {
	if err := enc.WriteArrayHeader(len(values)); err != nil {
		return err
	}
	for i, value := range values {
		if err := enc.WriteFloat(float64(value)); err != nil {
			return binaryListElementError(meta, i, value)
		}
	}
	return nil
}

func encodeIntegralFloats(enc *codec.Encoder, meta ParamMeta, values []float64) error {
	if err := enc.WriteArrayHeader(len(values)); err != nil {
		return err
	}
	for i, value := range values {
		converted, ok := binaryIntFromFloat(value)
		if !ok {
			return binaryListElementError(meta, i, value)
		}
		enc.WriteInt(converted)
	}
	return nil
}

func encodeTypedStringList(enc *codec.Encoder, meta ParamMeta, values []string) error {
	switch meta.Type {
	case "String", "Enum":
		return encodeTypedTextList(enc, meta, values, unchangedBinaryText)
	case "Decimal":
		return encodeTypedTextList(enc, meta, values, binaryDecimalText)
	case "DateTime":
		return encodeTypedDateTimeList(enc, meta, values, binaryDateTimeFromText)
	case "UUID":
		return encodeUUIDTextList(enc, meta, values)
	default:
		return rejectTypedList(enc, meta, values)
	}
}

func unchangedBinaryText(text string) (string, bool) {
	return text, true
}

func formatBinaryDecimal(value decimal.Decimal) (string, bool) {
	return lux.FormatDecimal(value), true
}

func encodeTypedTextList[T string | decimal.Decimal](enc *codec.Encoder, meta ParamMeta, values []T, format func(T) (string, bool)) error {
	if err := enc.WriteArrayHeader(len(values)); err != nil {
		return err
	}
	for i, value := range values {
		text, valid := format(value)
		if !valid || enc.WriteString(text) != nil {
			return binaryListElementError(meta, i, value)
		}
	}
	return nil
}

func encodeTypedDateTimeList[T time.Time | int64 | float64 | string](enc *codec.Encoder, meta ParamMeta, values []T, parse func(T) (time.Time, bool)) error {
	if err := enc.WriteArrayHeader(len(values)); err != nil {
		return err
	}
	return encodeBinaryDateTimeList(enc, meta, values, parse)
}

func encodeTypedUUIDList[T ~[16]byte](enc *codec.Encoder, meta ParamMeta, values []T) error {
	if meta.Type != "UUID" {
		return rejectTypedList(enc, meta, values)
	}
	if err := writeFixedListHeader(enc, len(values), 16); err != nil {
		return err
	}
	for _, value := range values {
		enc.WriteUUID(value)
	}
	return nil
}

func encodeUUIDTextList(enc *codec.Encoder, meta ParamMeta, values []string) error {
	if err := enc.WriteArrayHeader(len(values)); err != nil {
		return err
	}
	for i, value := range values {
		parsed, valid := binaryUUIDFromText(value)
		if !valid {
			return binaryListElementError(meta, i, value)
		}
		enc.WriteUUID(parsed)
	}
	return nil
}

func encodeTypedBytesList(enc *codec.Encoder, values [][]byte) error {
	if err := enc.WriteArrayHeader(len(values)); err != nil {
		return err
	}
	for _, value := range values {
		enc.WriteBytes(value)
	}
	return nil
}
