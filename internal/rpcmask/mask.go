// Package rpcmask preserves exact sparse batch projections within the LRPC
// request budget. A canonical selection mask never starts with a zero byte.
package rpcmask

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math/bits"
)

const (
	WireLimit     = 10 * 1024
	ExpandedLimit = 64 * 1024
	marker        = 0
)

var (
	ErrInvalid  = errors.New("invalid compact batch field mask")
	ErrTooLarge = errors.New("compact batch field mask exceeds its size limit")
)

// Encode preserves the normal representation below the wire limit. Larger
// masks use a zero marker, an expanded byte length and a sequence of nonzero
// literals or zero-prefixed run lengths. Lengths are canonical unsigned varints.
func Encode(mask []byte) ([]byte, error) {
	if len(mask) <= WireLimit {
		return mask, nil
	}
	if len(mask) > ExpandedLimit {
		return nil, ErrTooLarge
	}
	size := 1 + lengthBytes(len(mask))
	for rest := mask; len(rest) > 0; {
		plain, zeros := nextRun(rest)
		size += plain
		if zeros != 0 {
			size += 1 + lengthBytes(zeros)
		}
		if size > WireLimit {
			return nil, ErrTooLarge
		}
		rest = rest[plain+zeros:]
	}
	encoded := make([]byte, 1, size)
	encoded = binary.AppendUvarint(encoded, uint64(len(mask)))
	for len(mask) > 0 {
		plain, zeros := nextRun(mask)
		encoded = append(encoded, mask[:plain]...)
		if zeros != 0 {
			encoded = binary.AppendUvarint(append(encoded, marker), uint64(zeros))
		}
		mask = mask[plain+zeros:]
	}
	return encoded, nil
}

func nextRun(mask []byte) (plain, zeros int) {
	plain = bytes.IndexByte(mask, marker)
	if plain < 0 {
		return len(mask), 0
	}
	end := plain + 1
	for end < len(mask) && mask[end] == marker {
		end++
	}
	return plain, end - plain
}

func lengthBytes(size int) int {
	return (bits.Len(uint(size)) + 6) / 7
}

// IsEncoded reports whether the input starts with the compact-format marker.
func IsEncoded(mask []byte) bool {
	return len(mask) != 0 && mask[0] == marker
}

// Decode validates the complete representation before allocating its output.
// The caller still validates the ordinary selection structure and schema.
func Decode(mask []byte) ([]byte, error) {
	if len(mask) > WireLimit || !IsEncoded(mask) {
		return nil, ErrInvalid
	}
	size, header := boundedLength(mask[1:], ExpandedLimit)
	if header == 0 || size <= WireLimit || !readRuns(mask[1+header:], nil, size) {
		return nil, ErrInvalid
	}
	result := make([]byte, size)
	readRuns(mask[1+header:], result, size)
	return result, nil
}

func boundedLength(src []byte, maximum int) (value, width int) {
	n, used := binary.Uvarint(src)
	if used <= 0 || n == 0 || n > uint64(maximum) || used != lengthBytes(int(n)) {
		return 0, 0
	}
	return int(n), used
}

func readRuns(src, out []byte, size int) bool {
	offset := 0
	for len(src) > 0 {
		plain := bytes.IndexByte(src, marker)
		if plain < 0 {
			plain = len(src)
		}
		if plain > size-offset {
			return false
		}
		if out != nil {
			copy(out[offset:], src[:plain])
		}
		offset += plain
		src = src[plain:]
		if len(src) == 0 {
			break
		}
		zeros, width := boundedLength(src[1:], size-offset)
		if width == 0 {
			return false
		}
		src = src[1+width:]
		if len(src) > 0 && src[0] == marker {
			return false // A continuous zero run has one length.
		}
		offset += zeros
	}
	return offset == size
}
