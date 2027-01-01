package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/light-speak/luxo/pkg/lux"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/errors"
	"github.com/light-speak/luxo/pkg/lux/jsonutil"
	"github.com/shopspring/decimal"
)

// Preparation can be retried on the same Request. Never expose a previous
// canonical body or partially prepared messages after a failed attempt.
func (r *Request) clearPreparedJSON() {
	if r.paramNames != nil || r.paramKinds != [inlineParams]paramKind{} {
		r.paramSlots[0] = nil
		clear(r.paramKinds[:])
		clear(r.paramWords[:])
		r.ownedOverflow = false
		r.paramRefs = [inlineParams]payloadRef{}
		r.decimal = decimal.Decimal{}
		r.paramOverflow = nil
		r.paramNames = nil
	}
	r.binaryPlan = nil
	r.binaryRequest = nil
	r.paramOffset = 0
	r.maskExpanded = false
}

// ParamDuration reads signed nanoseconds without a float64 intermediate.
func (r *Request) ParamDuration(name string) (time.Duration, error) {
	if r.Params == nil {
		slot := r.namedSlot(name)
		if slot.kind == paramDuration {
			return time.Duration(slot.word), nil
		}
		return readParamObject[time.Duration](slot.manual(r), slot.kind, name)
	}
	return readJSONParamValue(r.Params, name, parseDurationParam)
}

// ParamUUID reads a UUID from JSON text or its native binary slot.
func (r *Request) ParamUUID(name string) (uuid.UUID, error) {
	if r.Params == nil {
		slot := r.namedSlot(name)
		if slot.kind == paramUUID {
			return uuid.UUID(r.BinaryParams()[slot.word:]), nil
		}
		return readParamObject[uuid.UUID](slot.manual(r), slot.kind, name)
	}
	var reader jsonUUIDArrayReader
	return readJSONParamValue(r.Params, name, func(raw []byte) (uuid.UUID, error) {
		if !jsonutil.ValidUTF8JSON(raw) {
			return uuid.Nil, fmt.Errorf("invalid JSON UUID")
		}
		return reader.parse(bytes.Trim(raw, " \t\r\n"))
	})
}

// ParamDecimal reads decimal text without rounding through float64.
func (r *Request) ParamDecimal(name string) (decimal.Decimal, error) {
	if r.Params == nil {
		slot := r.namedSlot(name)
		if slot.kind == paramDecimal {
			return slot.decimalValue(r), nil
		}
		return readParamObject[decimal.Decimal](slot.manual(r), slot.kind, name)
	}
	return readJSONParamValue(r.Params, name, parseDecimalParam)
}

// ParamBytes reads Base64 JSON text or bytes borrowed from a binary request.
func (r *Request) ParamBytes(name string) ([]byte, error) {
	if r.Params == nil {
		slot := r.namedSlot(name)
		if slot.kind == paramBytes {
			return byteView.get(slot), nil
		}
		return readParamObject[[]byte](slot.manual(r), slot.kind, name)
	}
	return readJSONParamValue(r.Params, name, jsonutil.ParseBase64)
}

// ParamRawJSON returns a validated document borrowed from the request. Numeric
// tokens retain their exact spelling; no arbitrary Go destination is accepted.
func (r *Request) ParamRawJSON(name string) (json.RawMessage, error) {
	if r.Params == nil {
		slot := r.namedSlot(name)
		if slot.kind == paramJSON {
			return json.RawMessage(jsonView.get(slot)), nil
		}
		return readParamObject[json.RawMessage](slot.manual(r), slot.kind, name)
	}
	return readJSONParamValue(r.Params, name, func(raw []byte) (json.RawMessage, error) {
		if !jsonutil.ValidUTF8JSON(raw) || isJSONNull(raw) {
			return nil, fmt.Errorf("expected a non-null JSON value")
		}
		return raw, nil
	})
}

// ParamFloatArray reads finite Float values without accepting null elements.
func (r *Request) ParamFloatArray(name string) ([]float64, error) {
	if r.Params == nil {
		return floatsColumn.read(r, r.namedSlot(name)).checked(name)
	}
	return readJSONParamValue(r.Params, name, func(raw []byte) ([]float64, error) {
		return jsonutil.ParseFloat64ArrayLimit(raw, codec.MaxArrayElements)
	})
}

// ParamBoolArray reads Boolean values without coercion.
func (r *Request) ParamBoolArray(name string) ([]bool, error) {
	if r.Params == nil {
		return flagsColumn.read(r, r.namedSlot(name)).checked(name)
	}
	return readJSONParamValue(r.Params, name, parseBoolArrayParam)
}

func parseBoolArrayParam(raw []byte) ([]bool, error) {
	return jsonutil.ParseBoolArrayLimit(raw, codec.MaxArrayElements)
}

// ParamDateTimeArray retains seconds and nanoseconds at the protocol boundary.
func (r *Request) ParamDateTimeArray(name string) ([]time.Time, error) {
	if r.Params == nil {
		return timesColumn.read(r, r.namedSlot(name)).checked(name)
	}
	return readJSONParamArray(r.Params, name, jsonutil.ParseDateTime)
}

// ParamDurationArray reads signed nanosecond values.
func (r *Request) ParamDurationArray(name string) ([]time.Duration, error) {
	if r.Params == nil {
		return durationsColumn.read(r, r.namedSlot(name)).checked(name)
	}
	return readJSONParamArray(r.Params, name, parseDurationParam)
}

// ParamDecimalArray reads exact decimal strings.
func (r *Request) ParamDecimalArray(name string) ([]decimal.Decimal, error) {
	if r.Params == nil {
		return decimalsColumn.read(r, r.namedSlot(name)).checked(name)
	}
	return readJSONParamArray(r.Params, name, parseDecimalArrayValue)
}

// ParamBytesArray reads Base64 strings or borrows native binary byte slices.
func (r *Request) ParamBytesArray(name string) ([][]byte, error) {
	if r.Params == nil {
		return blobsColumn.read(r, r.namedSlot(name)).checked(name)
	}
	return readJSONParamValue(r.Params, name, func(raw []byte) ([][]byte, error) {
		return jsonutil.ParseBase64Array(raw, codec.MaxArrayElements)
	})
}

// ParamRawJSONArray borrows exact JSON documents from the request. JSON null
// elements are valid documents; a null outer list is not an array.
func (r *Request) ParamRawJSONArray(name string) ([]json.RawMessage, error) {
	if r.Params == nil {
		return documentsColumn.read(r, r.namedSlot(name)).checked(name)
	}
	return readJSONParamValue(r.Params, name, func(raw []byte) ([]json.RawMessage, error) {
		return jsonutil.ParseRawArray(raw, codec.MaxArrayElements)
	})
}

// ParamEnumArray reads a named string slice without reflection or an intermediate
// JSON slice. Generated handlers check declared enum members before using it.
func ParamEnumArray[T ~string](r *Request, name string) ([]T, error) {
	if r.Params != nil {
		raw, ok := r.Params[name]
		if !ok {
			return nil, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "missing"})
		}
		values, err := jsonutil.ParseStringValuesLimit[T](raw, codec.MaxArrayElements)
		if err != nil {
			return nil, InvalidParam(name, err)
		}
		return values, nil
	}
	text, err := r.ParamStringArray(name)
	if err != nil {
		return nil, err
	}
	values := make([]T, len(text))
	for index, value := range text {
		values[index] = T(value)
	}
	return values, nil
}

// Only the Go setter supplies manual objects. Preserve typed nils as valid
// values while distinguishing a missing slot from an explicit null.
func readParamObject[T any](obj manualObject, kind paramKind, name string) (T, error) {
	value, ok := obj.value.(T)
	if ok {
		return value, nil
	}
	return value, binaryValueError(name, kind)
}

func binaryValueError(name string, kind paramKind) error {
	detail := "invalid binary parameter type"
	if kind == paramEmpty {
		detail = "missing"
	}
	return errors.BadRequest.WithData(errors.ParamError{Param: name, Error: detail})
}

func readJSONParamValue[T any](params map[string]json.RawMessage, name string, parse func([]byte) (T, error)) (T, error) {
	var zero T
	raw, present := params[name]
	if !present {
		return zero, errors.BadRequest.WithData(errors.ParamError{Param: name, Error: "missing"})
	}
	value, err := parse(raw)
	if err != nil {
		return zero, InvalidParam(name, err)
	}
	return value, nil
}

func readJSONParamArray[T any](params map[string]json.RawMessage, name string, parse func([]byte) (T, error)) ([]T, error) {
	return readJSONParamValue(params, name, func(raw []byte) ([]T, error) {
		return parseParamArray(raw, codec.MaxArrayElements, parse)
	})
}

func parseParamArray[T any](raw []byte, limit int, parse func([]byte) (T, error)) ([]T, error) {
	count := 0
	return jsonutil.ParseArray(raw, func(raw []byte) (T, error) {
		if count >= limit {
			var zero T
			return zero, fmt.Errorf("array size exceeds limit %d", limit)
		}
		count++
		return parse(raw)
	})
}

func parseDurationParam(raw []byte) (time.Duration, error) {
	value, err := jsonutil.ParseInt64(raw)
	return time.Duration(value), err
}

func parseDecimalParam(raw []byte) (decimal.Decimal, error) {
	value, err := jsonutil.ParseString(raw)
	if err != nil {
		return decimal.Decimal{}, err
	}
	return lux.ParseDecimal(value)
}

// The strict array reader has already checked the complete value and Unicode.
// Plain quoted decimal text does not need another JSON syntax scan.
func parseDecimalArrayValue(raw []byte) (decimal.Decimal, error) {
	if len(raw) >= 2 && raw[0] == '"' && bytes.IndexByte(raw, '\\') < 0 {
		return lux.ParseDecimal(string(raw[1 : len(raw)-1]))
	}
	return parseDecimalParam(raw)
}
