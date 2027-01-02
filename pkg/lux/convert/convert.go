// Package convert provides type conversion utility functions for the Luxo runtime.
package convert

import (
	"errors"
	"fmt"
	gomath "math"
	"strconv"
	"strings"
)

// ToString converts any value to its string representation.
func ToString(v any) string {
	return fmt.Sprint(v)
}

// ListToString formats a scalar list using the compiler-selected element formatter.
func ListToString[T any](values []T, format func(T) string) string {
	return formatList(values, func(out *strings.Builder, value T) {
		out.WriteString(format(value))
	})
}

// IntegerListToString writes the decimal values directly into one output buffer.
func IntegerListToString[T byte | int64](values []T) string {
	if len(values) == 0 {
		return "[]"
	}
	// Two brackets and one space between adjacent values.
	size := len(values) + 1
	for _, value := range values {
		size += integerWidth(int64(value))
	}
	var text strings.Builder
	text.Grow(size)
	// Keep room for the next separator and a signed int64.
	var block [256]byte
	buf := block[:0]
	sep := byte('[')
	for _, value := range values {
		if cap(buf)-len(buf) < 21 {
			text.Write(buf)
			buf = block[:0]
		}
		buf = append(buf, sep)
		buf = appendInteger(buf, int64(value))
		sep = ' '
	}
	text.Write(buf)
	text.WriteByte(']')
	return text.String()
}

func integerWidth(value int64) int {
	width := 1
	if value < 0 {
		width++
	}
	// Dividing the signed value also handles MinInt64 without negation.
	for value <= -10 || value >= 10 {
		value /= 10
		width++
	}
	return width
}

func appendInteger(dst []byte, value int64) []byte {
	n := uint64(value)
	switch {
	case n < 10:
		return append(dst, '0'+byte(n))
	case n < 100:
		return append(dst, '0'+byte(n/10), '0'+byte(n%10))
	case n < 1000:
		return append(dst, '0'+byte(n/100), '0'+byte(n/10%10), '0'+byte(n%10))
	default:
		return strconv.AppendInt(dst, value, 10)
	}
}

// FloatListToString uses the same precision and exponent rules as ToString.
func FloatListToString(values []float64) string {
	return formatList(values, func(out *strings.Builder, value float64) {
		var digits [32]byte
		out.Write(strconv.AppendFloat(digits[:0], value, 'g', -1, 64))
	})
}

func formatList[T any](values []T, write func(*strings.Builder, T)) string {
	if len(values) == 0 {
		return "[]"
	}
	var text strings.Builder
	// Start with a short scalar and a separator for each value.
	text.Grow(len(values)*4 + 1)
	text.WriteByte('[')
	for i, value := range values {
		if i > 0 {
			text.WriteByte(' ')
		}
		write(&text, value)
	}
	text.WriteByte(']')
	return text.String()
}

// ToInt converts a value to int64.
func ToInt(v any) (int64, error) {
	switch val := v.(type) {
	case int64:
		return val, nil
	case int:
		return int64(val), nil
	case float64:
		return FloatToInt(val)
	case float32:
		return FloatToInt(float64(val))
	case string:
		return strconv.ParseInt(val, 10, 64)
	case bool:
		return BoolToInt(val), nil
	case uint64:
		if val > gomath.MaxInt64 {
			return 0, fmt.Errorf("convert: uint64 %d overflows int64", val)
		}
		return int64(val), nil
	default:
		return toIntReflect(v)
	}
}

// FloatToInt converts a float64 to int64 with NaN/Inf/overflow guards.
func FloatToInt(f float64) (int64, error) {
	// MaxInt64 rounds up to 2^63 in float64; that endpoint is exclusive.
	// Values near either endpoint are integral, so rounding cannot cross it.
	if f >= -0x1p63 && f < 0x1p63 {
		return int64(gomath.Round(f)), nil
	}
	return 0, floatToIntError(f)
}

func floatToIntError(f float64) error {
	if gomath.IsNaN(f) || gomath.IsInf(f, 0) {
		return fmt.Errorf("convert: float %v cannot be converted to int64", f)
	}
	return fmt.Errorf("convert: float %v overflows int64", f)
}

func toIntReflect(v any) (int64, error) {
	switch val := v.(type) {
	case int8:
		return int64(val), nil
	case int16:
		return int64(val), nil
	case int32:
		return int64(val), nil
	case uint:
		if uint64(val) > gomath.MaxInt64 {
			return 0, fmt.Errorf("convert: uint %d overflows int64", val)
		}
		return int64(val), nil
	case uint8:
		return int64(val), nil
	case uint16:
		return int64(val), nil
	case uint32:
		return int64(val), nil
	default:
		return 0, fmt.Errorf("convert: cannot convert %T to int64", v)
	}
}

// ToFloat converts a value to float64.
func ToFloat(v any) (float64, error) {
	switch val := v.(type) {
	case float64:
		return FiniteFloat(val)
	case float32:
		return FiniteFloat(float64(val))
	case int:
		return float64(val), nil
	case int64:
		return float64(val), nil
	case string:
		return StringToFloat(val)
	case bool:
		return float64(BoolToInt(val)), nil
	default:
		return toFloatReflect(v)
	}
}

var errNonFiniteFloat = errors.New("convert: Float must be finite")

// FiniteFloat rejects non-finite Float values at the conversion boundary.
func FiniteFloat(value float64) (float64, error) {
	if gomath.IsNaN(value) || gomath.IsInf(value, 0) {
		return 0, errNonFiniteFloat
	}
	return value, nil
}

// toFloatReflect handles less common numeric types.
func toFloatReflect(v any) (float64, error) {
	switch val := v.(type) {
	case int8:
		return float64(val), nil
	case int16:
		return float64(val), nil
	case int32:
		return float64(val), nil
	case uint:
		return float64(val), nil
	case uint8:
		return float64(val), nil
	case uint16:
		return float64(val), nil
	case uint32:
		return float64(val), nil
	case uint64:
		return float64(val), nil
	default:
		return 0, fmt.Errorf("convert: cannot convert %T to float64", v)
	}
}

// ToBool converts a value to bool.
func ToBool(v any) (bool, error) {
	switch val := v.(type) {
	case bool:
		return val, nil
	case string:
		return strconv.ParseBool(val)
	case int:
		return val != 0, nil
	case int64:
		return val != 0, nil
	case float64:
		return val != 0, nil
	default:
		return false, fmt.Errorf("convert: cannot convert %T to bool", v)
	}
}

// IntToString converts an int64 to decimal string.
func IntToString(v int64) string { return strconv.FormatInt(v, 10) }

// FloatToString converts a float64 to string (no trailing zeros).
func FloatToString(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// BoolToString converts a bool to "true" or "false".
func BoolToString(v bool) string { return strconv.FormatBool(v) }

// StringToInt parses a decimal Int64 without substituting a value on failure.
func StringToInt(s string) (int64, error) {
	value, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, err
	}
	return value, nil
}

// StringToFloat accepts only finite double-precision values.
func StringToFloat(s string) (float64, error) {
	value, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, err
	}
	if gomath.IsNaN(value) || gomath.IsInf(value, 0) {
		return 0, &strconv.NumError{Func: "ParseFloat", Num: s, Err: strconv.ErrRange}
	}
	return value, nil
}

// BoolToInt maps true to one and false to zero.
func BoolToInt(value bool) int64 {
	if value {
		return 1
	}
	return 0
}

// Nullable converts a checked scalar to the nullable representation used by try conversions.
func Nullable[T int64 | float64](value T, err error) *T {
	if err != nil {
		return nil
	}
	return &value
}
