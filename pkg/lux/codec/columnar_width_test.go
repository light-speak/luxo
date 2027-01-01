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
