package codec

import (
	"errors"
	"testing"
)

func TestSkipColumnIntReaderState(t *testing.T) {
	previous := errors.New("previous reader error")
	for _, tt := range []struct {
		name  string
		input []byte
		off   int
		count int
		want  int
		text  string
	}{
		{"empty column", nil, 0, 0, 0, previous.Error()},
		{"successful skip keeps prior error", []byte{0xff, 0x80, 1, 0}, 1, 1, 3, previous.Error()},
		{"truncated value updates prior error", []byte{42, 0x80}, 0, 2, 1, "codec: truncated int column at record 1"},
		{"offset past end", []byte{42}, 2, 1, 2, "codec: truncated int column at record 0"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := ColumnarReader{buf: tt.input, off: tt.off, count: tt.count, err: previous}
			r.SkipColumnInt()
			if r.Offset() != tt.want || r.Err() == nil || r.Err().Error() != tt.text {
				t.Fatalf("offset=%d error=%v, want offset=%d error=%q", r.Offset(), r.Err(), tt.want, tt.text)
			}
		})
	}
}

func TestSkipColumnIntOneValueAndLongRuns(t *testing.T) {
	// Trailing bytes belong to another column. Neither skip method may
	// consume them, even when a ten-byte lookahead is possible.
	for _, count := range []int{1, 2, 7, 8, 9, 16} {
		for _, b := range []byte{0, 0x7f, 0x80, 0xff} {
			for _, end := range []byte{0, 1, 2, 0x7f, 0x80, 0xff} {
				var input []byte
				for i := 0; i < count; i++ {
					input = append(input, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, b, end)
				}
				for n := 0; n <= 10; n++ {
					checkColumnIntSkip(t, input[:len(input)-n], count)
				}
				input[0] = 0x7f
				checkColumnIntSkip(t, input, count)
			}
		}
	}
}

// Ordinary IDs often take two or three bytes. A short list can end with
// fewer than eight bytes left, or be followed by a complete next column.
func TestSkipColumnIntIntermediateWidths(t *testing.T) {
	for _, count := range []int{1, 2, 3, 6, 7, 8, 9, 16} {
		for _, v := range []int64{64, -65, 8191, 8192, -8193, 1 << 20, 1 << 30, 1 << 34} {
			var input []byte
			for i := 0; i < count; i++ {
				input = AppendSvarint(input, v)
			}
			boundary := len(input)
			input = append(input, 0x80, 0x80, 0x80, 0xff, 0xff, 0x80, 0, 1)
			for end := 0; end <= len(input); end++ {
				checkColumnIntSkip(t, input[:end], count)
			}
			input[boundary-1] |= 0x80
			checkColumnIntSkip(t, input[:boundary], count)
		}
	}
}

// The continuation bits after the first terminator may belong to another
// value or to the next column. Check every eight-byte pattern against
// encoding/binary, with both a valid and an overflowing tenth byte.
func TestSkipColumnIntAdjacentTerminators(t *testing.T) {
	for mask := range 256 {
		var data [10]byte
		for i := range 8 {
			data[i] = byte(0x7f | (mask>>i&1)<<7)
		}
		data[8] = 0x80
		for _, count := range []int{1, 2, 7, 8} {
			for end := 4; end < len(data); end++ {
				checkColumnIntSkip(t, data[:end], count)
			}
			for _, last := range []byte{1, 2} {
				data[9] = last
				checkColumnIntSkip(t, data[:], count)
			}
		}
	}
}

// Seven rows take the scalar path in the gateway. The single-byte and
// ten-byte fixtures alone cannot detect regressions in ordinary IDs.
func BenchmarkSkipColumnIntIntermediateWidths(b *testing.B) {
	const rows = 7
	for _, tc := range []struct {
		name  string
		first int64
	}{
		{"2B", 4096},
		{"3B", 100000},
		{"4B", 1 << 22},
		{"5B", 1 << 30},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var data []byte
			for i := range rows {
				data = AppendSvarint(data, tc.first+int64(i))
			}
			b.ReportAllocs()
			for b.Loop() {
				r := ColumnarReader{buf: data, count: rows}
				r.SkipColumnInt()
				if r.off != len(data) || r.err != nil {
					b.Fatal("did not consume the complete column")
				}
			}
		})
	}
}
