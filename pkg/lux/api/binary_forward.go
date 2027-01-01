package api

import (
	"context"
	"encoding/binary"
	"fmt"
	"math/bits"
	"slices"
	"unicode/utf8"

	"github.com/light-speak/luxo/internal/decimaltext"
	"github.com/light-speak/luxo/pkg/lux"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/jsonutil"
)

// ForwardRequest is the validated input of a unary gateway route. Its slices
// are borrowed for the call. Write the result to Buf without replacing Buf.
type ForwardRequest struct {
	Buf          *ResponseBuf
	Params       []byte
	Mask         []byte
	ExpandedMask []byte // only present when a bare relation was expanded
}

// ForwardHandlerFunc forwards a call without consuming typed business values.
type ForwardHandlerFunc func(context.Context, ForwardRequest) error

// Handle adapts a forwarding handler to ordinary, fully decoded requests.
func (f ForwardHandlerFunc) Handle(ctx context.Context, req *Request) error {
	input := ForwardRequest{Buf: req.Buf, Params: slices.Clip(req.BinaryParams()), Mask: slices.Clip(req.WireFieldMask())}
	if req.HasSeparateWireMask() {
		input.ExpandedMask = slices.Clip(req.FieldMask)
	}
	return f(ctx, input)
}

// HandleForward opts a unary gateway route into validation without building
// arrays for the local handler. Internal RPC and stream decoders stay typed.
func (rt *Router) HandleForward(name string, f ForwardHandlerFunc) {
	var handler HandlerFunc
	if f != nil {
		handler = f.Handle
	}
	rt.Handle(name, handler)
	route := rt.handlers[name]
	route.forward = true
	rt.handlers[name] = route
}

func (rt *Router) parseUnaryBinary(body []byte, req *Request) error {
	var routes map[*binaryAPIPlan]handlerRoute
	if rt.hasForward {
		routes = rt.binaryRoutes
	}
	return rt.Registry.parseBinaryRequestInto(body, req, false, routes)
}

func skipForwardText(data []byte, count int) int {
	decoder := codec.NewDecoder(data)
	for range count {
		decoder.SkipString()
		if decoder.Err() != nil {
			return -1
		}
	}
	return decoder.Offset()
}

func validateForwardText(data []byte, meta *ParamMeta) (int, error) {
	if meta.Type == "Decimal" {
		return validateForwardDecimal(data, meta.Name, -1)
	}
	n := skipForwardText(data, 1)
	if n < 0 {
		return 0, fmt.Errorf("param %s: truncated string", meta.Name)
	}
	return n, nil
}

func validateForwardDecimal(data []byte, name string, index int) (int, error) {
	raw, n := codec.ReadBytes(data, 0)
	if _, _, ok := decimaltext.ShortParts(raw); ok {
		return n, nil
	}
	if n == 0 || !utf8.Valid(raw) {
		if index < 0 {
			return 0, fmt.Errorf("param %s: truncated decimal", name)
		}
		return 0, fmt.Errorf("param %s: truncated decimal array", name)
	}
	// Preserve the full grammar and exponent limits for non-compact values.
	if _, err := lux.ParseDecimal(string(raw)); err != nil {
		if index < 0 {
			return 0, fmt.Errorf("param %s: invalid decimal", name)
		}
		return 0, fmt.Errorf("param %s[%d]: invalid decimal", name, index)
	}
	return n, nil
}

func validateForwardDocuments(buf []byte, off, count int, meta ParamMeta) (int, error) {
	for i := range count {
		if meta.Type == "Decimal" {
			n, err := validateForwardDecimal(buf[off:], meta.Name, i)
			if err != nil {
				return 0, err
			}
			off += n
			continue
		}
		raw, n := codec.ReadBytes(buf, off)
		if n == 0 {
			return 0, fmt.Errorf("param %s: truncated JSON array", meta.Name)
		}
		if !jsonutil.ValidUTF8JSON(raw) {
			return 0, fmt.Errorf("param %s[%d]: invalid JSON", meta.Name, i)
		}
		off += n
	}
	return off, nil
}

// Dispatch once per list. The same header and element readers validate
// both paths. A UUID has no invalid bit pattern, so its bounds suffice.
func validateForwardList(buf []byte, off int, meta ParamMeta) (int, error) {
	start := off
	count, off, err := binaryListHeader(buf, off, &meta)
	if err != nil {
		return 0, err
	}
	switch meta.Type {
	case "JSON", "Decimal":
		off, err = validateForwardDocuments(buf, off, count, meta)
		if err != nil {
			return 0, err
		}
	case "UUID":
		off += 16 * count
	case "Int", "Duration":
		off = skipForwardIntegers(buf, off, count)
		if off < 0 {
			if meta.Type == "Duration" {
				return 0, fmt.Errorf("param %s: truncated duration array", meta.Name)
			}
			return 0, fmt.Errorf("param %s: truncated int array", meta.Name)
		}
	case "Boolean":
		if !validBooleanRun(buf[off : off+count]) {
			return 0, fmt.Errorf("param %s: truncated bool array", meta.Name)
		}
		off += count
	case "Float":
		for range count {
			_, n := codec.ReadFixed64(buf, off)
			if n == 0 {
				return 0, fmt.Errorf("param %s: truncated float array", meta.Name)
			}
			off += n
		}
	case "DateTime":
		for range count {
			_, n := codec.ReadDateTime(buf, off)
			if n <= 0 {
				return 0, fmt.Errorf("param %s: invalid datetime array", meta.Name)
			}
			off += n
		}
	case "String", "Enum":
		n := skipForwardText(buf[off:], count)
		if n < 0 {
			return 0, fmt.Errorf("param %s: truncated string array", meta.Name)
		}
		off += n
	case "Bytes", "Model", "Sealed":
		for range count {
			_, n := codec.ReadBytes(buf, off)
			if n == 0 {
				if meta.Type == "Bytes" {
					return 0, fmt.Errorf("param %s: truncated bytes array", meta.Name)
				}
				return 0, fmt.Errorf("param %s: truncated %s message array", meta.Name, meta.TypeName)
			}
			off += n
		}
	default:
		return 0, fmt.Errorf("param %s: unknown list type %s", meta.Name, meta.Type)
	}
	return off - start, nil
}

func validBooleanRun(data []byte) bool {
	for len(data) >= 8 {
		if binary.LittleEndian.Uint64(data)&0xfefefefefefefefe != 0 {
			return false
		}
		data = data[8:]
	}
	for _, v := range data {
		if v > 1 {
			return false
		}
	}
	return true
}

func skipForwardIntegers(buf []byte, off, count int) int {
	const varintHighBits = 0x8080808080808080
	for count > 0 {
		if count >= 8 && len(buf)-off >= 8 {
			// A clear high bit terminates a varint. Complete values inside
			// this word use at most eight bytes, so none can overflow. Resume
			// at the last boundary, never in the middle of the next integer.
			ends := ^binary.LittleEndian.Uint64(buf[off:]) & varintHighBits
			if ends == varintHighBits {
				count -= 8
				off += 8
				continue
			}
			if ends != 0 {
				count -= bits.OnesCount64(ends)
				off += bits.Len64(ends) / 8
				continue
			}
			// Eight continuation bytes carry 56 bits. The remainder must
			// fit in eight bits and end by byte ten, even with padding.
			suffix, n := codec.ReadVarint(buf, off+8)
			if n <= 0 || n > 2 || suffix > 255 {
				return -1
			}
			off += 8 + n
			count--
			continue
		}
		// The final partial word cannot consume the following field.
		_, n := codec.ReadVarint(buf, off)
		if n <= 0 {
			return -1
		}
		off += n
		count--
	}
	return off
}
