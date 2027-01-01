package codec

import (
	"encoding/binary"
	"fmt"
	"time"
)

// ReadDurationArray decodes a count-prefixed array of signed nanoseconds.
func (d *Decoder) ReadDurationArray() []time.Duration {
	count := d.ReadArrayLength()
	if !d.CheckElementBytes(count, 1) {
		return nil
	}
	return readSignedArray[time.Duration](d, count)
}

// Keep header decoding in the concrete methods. Inlining a bare wrapper
// across packages loses escape information for the private generic call.
func readSignedArray[T ~int64](d *Decoder, count int) []T {
	if count == 0 {
		return []T{}
	}
	if count == 1 {
		value := d.ReadInt()
		if d.err != nil {
			return nil
		}
		return []T{T(value)}
	}
	result := make([]T, count)
	var n int
	d.off, n = ReadSignedValues(d.buf, d.off, result)
	if n != count {
		d.err = fmt.Errorf("codec: invalid svarint at offset %d", d.off)
		return nil
	}
	return result
}

// ReadSignedValues fills values from consecutive ZigZag varints without a
// count prefix. It returns the next offset and number of complete values.
// On failure the offset points at the invalid element and the remaining
// destination elements are unchanged.
func ReadSignedValues[T ~int64](buf []byte, off int, values []T) (int, int) {
	if uint(off) > uint(len(buf)) {
		return off, 0
	}
	i := 0
	if len(values) >= 8 {
		off, i = readSignedRun(buf, off, values)
	}
	for ; i < len(values); i++ {
		v, n := ReadSvarint(buf, off)
		if n == 0 {
			return off, i
		}
		values[i] = T(v)
		off += n
	}
	return off, i
}

// A word can contain eight one-byte, four two-byte, or two three/four-byte
// values. Only consume complete groups whose continuation bits match. A
// mixed group, a short tail or a larger value uses the scalar reader.
func readSignedRun[T ~int64](buf []byte, off int, values []T) (int, int) {
	const highBits = 0x8080808080808080
	i := 0
	for len(values)-i >= 8 && len(buf)-off >= 8 {
		word := binary.LittleEndian.Uint64(buf[off:])
		block := values[i : i+8]
		switch markers := word & highBits; {
		case markers == 0:
			// Each low bit expands to a sign mask in just its own byte.
			signs := (word & 0x0101010101010101) * 0xff
			lane := (word >> 1 & 0x3f3f3f3f3f3f3f3f) ^ signs
			block[0], block[1] = T(int8(lane)), T(int8(lane>>8))
			block[2], block[3] = T(int8(lane>>16)), T(int8(lane>>24))
			block[4], block[5] = T(int8(lane>>32)), T(int8(lane>>40))
			block[6], block[7] = T(int8(lane>>48)), T(int8(lane>>56))
			i += 8
			off += 8
		case markers == 0x0080008000800080:
			// Strip the continuation bits in four independent 16-bit lanes.
			raw := (word & 0x007f007f007f007f) | (word >> 1 & 0x3f803f803f803f80)
			signs := (raw & 0x0001000100010001) * 0xffff
			lane := (raw >> 1 & 0x1fff1fff1fff1fff) ^ signs
			block[0], block[1] = T(int16(lane)), T(int16(lane>>16))
			block[2], block[3] = T(int16(lane>>32)), T(int16(lane>>48))
			i += 4
			off += 8
		case markers&0xffffffffffff == 0x008080008080:
			block[0], block[1] = T(unzigzag(low21(word))), T(unzigzag(low21(word>>24)))
			i += 2
			off += 6
		case markers == 0x0080808000808080:
			block[0], block[1] = T(unzigzag(low28(word))), T(unzigzag(low28(word>>32)))
			i += 2
			off += 8
		default:
			return off, i
		}
	}
	return off, i
}

// Collect seven data bits per byte after the group width has been proved.
func low21(word uint64) uint64 { return word&0x7f | word>>1&0x3f80 | word>>2&0x1fc000 }
func low28(word uint64) uint64 { return low21(word) | word>>3&0xfe00000 }
func unzigzag(v uint64) int64  { return int64(v>>1) ^ -int64(v&1) }
