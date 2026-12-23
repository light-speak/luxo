package jsonutil

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
)

var errNilObjectVisitor = errors.New("JSON object visitor is required")

// CaptureScalar retains a borrowed token from VisitObject. Only the last
// value is decoded, but a discarded token still has its own depth budget.
func CaptureScalar(slot *[]byte, value []byte) error {
	previous := *slot
	*slot = value
	if len(previous) < minOverDepthJSONSize {
		return nil
	}
	return checkLargeJSONDepth(previous)
}

// VisitObject validates one complete object and visits fields in input order.
// Names are unescaped and valid only during visit. Values borrow raw, never the
// pooled reader; raw must stay immutable while the caller uses those slices.
// Duplicate names are visited again, allowing generated fixed slots to retain
// the last value before performing type checks. All values, even overwritten
// ones, must pass strict JSON/Unicode validation. A failure may follow earlier
// visits: callers must discard collected slots on error, not publish partial data.
func VisitObject(raw []byte, visit func(name, value []byte) error) error {
	return visitObject(raw, visit, true)
}

// VisitUniqueObject rejects duplicate names, including in nested objects. This
// is intended for security metadata where last-wins fields are ambiguous.
func VisitUniqueObject(raw []byte, visit func(name, value []byte) error) error {
	return visitObject(raw, visit, false)
}

// VisitValidatedObject borrows member spans from a value that has already
// passed strict syntax and Unicode validation. It preserves member order and
// duplicate keys, and names remain valid only during the callback.
func VisitValidatedObject(raw []byte, visit func(name, value []byte) error) error {
	if visit == nil {
		return errNilObjectVisitor
	}
	const whitespace = " \t\r\n"
	raw = bytes.Trim(raw, whitespace)
	if len(raw) < 2 || raw[0] != '{' || raw[len(raw)-1] != '}' {
		return errExpectedObject
	}
	raw = bytes.TrimLeft(raw[1:len(raw)-1], whitespace)
	var scratch []byte
	for len(raw) > 0 {
		if raw[0] != '"' {
			return errExpectedObject
		}
		end := jsonStringEnd(raw, 0) + 1
		if end >= len(raw) {
			return errExpectedObject
		}
		key := raw[:end]
		name := key[1 : len(key)-1]
		if bytes.IndexByte(name, '\\') >= 0 {
			var err error
			scratch, err = jsontext.AppendUnquote(scratch[:0], key)
			if err != nil {
				return err
			}
			name = scratch
		}
		value := bytes.TrimLeft(raw[end:], whitespace)
		if len(value) == 0 || value[0] != ':' {
			return errExpectedObject
		}
		value = bytes.TrimLeft(value[1:], whitespace)
		n, ok := validatedValueLength(value)
		if !ok {
			return errExpectedObject
		}
		if err := visit(name, value[:n]); err != nil {
			return err
		}
		raw = bytes.TrimLeft(value[n:], whitespace)
		if len(raw) > 0 {
			if raw[0] != ',' {
				return errTrailingObject
			}
			raw = bytes.TrimLeft(raw[1:], whitespace)
			if len(raw) == 0 {
				return errExpectedObject
			}
		}
	}
	return nil
}

func validatedValueLength(raw []byte) (int, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	switch raw[0] {
	case '"':
		end := jsonStringEnd(raw, 0)
		return end + 1, end < len(raw)
	case '{', '[':
		depth := 1
		for pos := 1; pos < len(raw); pos++ {
			switch raw[pos] {
			case '"':
				pos = jsonStringEnd(raw, pos)
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return pos + 1, true
				}
			}
		}
		return 0, false
	default:
		end := bytes.IndexAny(raw, ", \t\r\n")
		if end < 0 {
			return len(raw), true
		}
		return end, end > 0
	}
}

func visitObject(raw []byte, visit func(name, value []byte) error, duplicates bool) error {
	if visit == nil {
		return errNilObjectVisitor
	}
	reader := BorrowReader(raw, jsontext.AllowDuplicateNames(duplicates))
	defer reader.Release()
	start, err := reader.ReadToken()
	if err != nil {
		return err
	}
	if start.Kind() != '{' {
		return errExpectedObject
	}
	var scratch []byte
	for reader.PeekKind() != '}' {
		name, err := readObjectFieldName(reader, raw, &scratch)
		if err != nil {
			return err
		}
		value, err := reader.ReadValue()
		if err != nil {
			return err
		}
		end := int(reader.InputOffset())
		if err := visit(name, raw[end-len(value):end]); err != nil {
			return err
		}
	}
	if !bytes.Equal(bytes.Trim(raw[reader.InputOffset():], " \t\r\n"), []byte("}")) {
		return errTrailingObject
	}
	return nil
}

// ReadValue guarantees a valid object key. Borrow from the original document
// because reading its value may invalidate the decoder's returned key buffer.
func readObjectFieldName(reader *Reader, raw []byte, scratch *[]byte) ([]byte, error) {
	value, err := reader.ReadValue()
	if err != nil {
		return nil, err
	}
	end := int(reader.InputOffset())
	name := raw[end-len(value) : end]
	if bytes.IndexByte(name, '\\') < 0 {
		return name[1 : len(name)-1], nil
	}
	*scratch, err = jsontext.AppendUnquote((*scratch)[:0], name)
	return *scratch, err
}
