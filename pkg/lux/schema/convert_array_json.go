package schema

import (
	"bytes"

	"github.com/light-speak/luxo/pkg/lux/jsonutil"
)

// Keep short inputs on the direct path to the strict validator.
const minSingletonArrayBytes = 64

// Bound the work spent checking a possible chain before using the general path.
const maxSingletonArrayBytes = 2*jsonutil.MaxJSONDepth + 64
const singletonArrayPrefix = "[[[[[[[[[[[[[[[["

func appendNestedArrayColumnJSON(dst, raw []byte) ([]byte, error) {
	if bytes.HasPrefix(raw, []byte(singletonArrayPrefix)) {
		depth := len(singletonArrayPrefix)
		for depth < len(raw) && raw[depth] == '[' {
			if depth == jsonutil.MaxJSONDepth {
				return dst, errInvalidJSONPayload
			}
			depth++
		}
		if scalar := singletonArrayScalar(raw, depth); scalar != nil {
			if !jsonutil.ValidUTF8JSON(scalar) {
				return dst, errInvalidJSONPayload
			}
			return append(dst, raw...), nil
		}
	}
	return appendRawJSON(dst, raw)
}

// singletonArrayScalar returns the bytes to validate when equal runs of
// brackets surround a scalar start and there is no possible sibling separator.
// In that shape the full input is valid exactly when the scalar is valid.
func singletonArrayScalar(raw []byte, depth int) []byte {
	end := len(raw) - depth
	if end <= depth || bytes.Count(raw[end:], []byte{']'}) != depth {
		return nil
	}
	scalar := raw[depth:end]
	switch scalar[0] {
	case '"', '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9', 'n', 't', 'f':
		if bytes.IndexByte(scalar, ',') < 0 {
			return scalar
		}
	}
	return nil
}
