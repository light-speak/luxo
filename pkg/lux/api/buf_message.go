package api

import (
	"encoding/binary"

	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/errors"
)

// BeginMessage reserves a canonical length prefix for a nested message.
// Generated writers append directly to this buffer, preserving its identity.
func (r *ResponseBuf) BeginMessage() int {
	mark := len(r.B)
	r.B = append(r.B, 0)
	return mark
}

// EndMessage completes the most recent unfinished BeginMessage. Marks must be
// closed inside-out and must not outlive Reset. Small messages need no move;
// larger messages grow the reserved prefix without a temporary payload buffer.
func (r *ResponseBuf) EndMessage(mark int) {
	size := len(r.B) - mark - 1
	r.endPrefix(mark, size)
}

// BeginArenaHeader reserves the string-byte count for a columnar message.
// Counting while writing avoids evaluating transforms or masks twice.
func (r *ResponseBuf) BeginArenaHeader() int {
	return r.BeginMessage()
}

// EndArenaHeader patches the arena count after all selected columns are written.
func (r *ResponseBuf) EndArenaHeader(mark, stringBytes int) {
	r.endPrefix(mark, stringBytes)
}

// BeginColumns writes the count for a nonempty list and reserves the arena size.
func (r *ResponseBuf) BeginColumns(rows int) int {
	r.WriteLuxoVarint(uint64(rows))
	return r.BeginArenaHeader()
}

// EndColumns terminates the fields written after BeginColumns. An empty
// projection returns false. String writers then patch the arena size with
// EndArenaHeader using the same mark on successful writes.
func (r *ResponseBuf) EndColumns(mark int) bool {
	if len(r.B) == mark+1 {
		return false
	}
	r.B = append(r.B, 0)
	return true
}

// EmptyColumnarProjectionError reports when visibility denied every selected column.
// Unmatched bits and malformed masks retain the codec error.
func EmptyColumnarProjectionError(mask []byte, deniedColumns int) error {
	if deniedColumns <= 0 {
		return codec.ErrEmptyColumnarProjection
	}
	return deniedColumnarProjectionError(mask, deniedColumns)
}

func deniedColumnarProjectionError(mask []byte, deniedColumns int) error {
	if len(mask) == 0 || deniedColumns == countFieldMaskBits(codec.SelectionMaskFields(mask)) {
		return errors.Forbidden.WithCause(codec.ErrEmptyColumnarProjection)
	}
	return codec.ErrEmptyColumnarProjection
}

func (r *ResponseBuf) endPrefix(mark, size int) {
	if size < 128 {
		r.B[mark] = byte(size)
		return
	}
	var prefix [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(prefix[:], uint64(size))
	end := len(r.B)
	r.B = append(r.B, prefix[1:n]...)
	copy(r.B[mark+n:], r.B[mark+1:end])
	copy(r.B[mark:mark+n], prefix[:n])
}
