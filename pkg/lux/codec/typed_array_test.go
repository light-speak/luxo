package codec

import (
	"bytes"
	"fmt"
	"math"
	"slices"
	"testing"
	"time"
)

func TestReadSignedValuesMatchesScalarBoundaries(t *testing.T) {
	edges := []int64{0, -1, 63, -64, 64, -65, 255, 256, 8191, -8192, 8192, -8193, 1000000, 1 << 20, -1 << 22, 1 << 29, math.MaxInt64, math.MinInt64}
	for _, value := range edges {
		values := make([]int64, 35)
		for i := range values {
			values[i] = value
			if i%2 == 1 {
				values[i] = ^value
			}
		}
		body := []byte{3}
		for _, v := range values {
			body = AppendSvarint(body, v)
		}
		body = append(body, 0xff, 0x80)
		for end := 1; end <= len(body); end++ {
			checkSignedValues(t, body[:end], 1, len(values))
		}
	}
	for _, extra := range []byte{0, 1, 2, 0xff} {
		checkSignedValues(t, append(bytes.Repeat([]byte{0x80}, 9), extra), 0, 1)
	}
	for _, off := range []int{-1, 1, math.MaxInt, math.MinInt} {
		checkSignedValues(t, nil, off, 8)
	}
}

func TestReadSignedValuesMixedGroups(t *testing.T) {
	// Each block uses different payloads and signs in adjacent lanes.
	body := []byte{0x81, 0}
	values := []int64{
		0, -1, 1, -64, 7, -9, 63, -31,
		-65, 384, 8191, -8192,
		-8193, 1048575, 1048576, -134217728,
		1, 2, 3, 4, 5, 6, 7, -8,
		math.MinInt64, math.MaxInt64, 256, -256,
	}
	for _, v := range values {
		body = AppendSvarint(body, v)
	}
	for start := 0; start <= len(body); start++ {
		for n := 0; n <= len(values)+1; n++ {
			checkSignedValues(t, body, start, n)
		}
	}
	// As with ReadSvarint, non-minimal encodings are accepted if in range.
	for width := 2; width <= 4; width++ {
		item := append(bytes.Repeat([]byte{0x80}, width-1), 0)
		checkSignedValues(t, bytes.Repeat(item, 16), 0, 16)
	}
}

func checkSignedValues(t *testing.T, data []byte, off, count int) {
	t.Helper()
	expected := make([]int64, 0, count)
	end := off
	for range count {
		v, n := ReadSvarint(data, end)
		if n == 0 {
			break
		}
		expected = append(expected, v)
		end += n
	}
	got := make([]int64, count)
	for i := range got {
		got[i] = 123456
	}
	next, n := ReadSignedValues(data, off, got)
	if next != end || n != len(expected) || !slices.Equal(expected, got[:n]) {
		t.Fatalf("off=%d count=%d data=%x got %d/%d %v, want %d/%d %v", off, count, data, next, n, got, end, len(expected), expected)
	}
	for _, v := range got[n:] {
		if v != 123456 {
			t.Fatal("overwrote unparsed suffix")
		}
	}
}

func TestDurationArrayOwnershipAndErrors(t *testing.T) {
	values := []time.Duration{-1, 0, 100, time.Hour, math.MinInt64, math.MaxInt64}
	data, err := AppendArrayHeader(nil, len(values))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range values {
		data = AppendSvarint(data, int64(v))
	}
	dec := NewDecoder(data)
	got := dec.ReadDurationArray()
	if err := dec.Finish(); err != nil || !slices.Equal(got, values) {
		t.Fatal(got, err)
	}
	if n := testing.AllocsPerRun(100, func() {
		if len(NewDecoder(data).ReadDurationArray()) != len(values) {
			t.Fatal("lost values")
		}
	}); n != 1 {
		t.Fatalf("want one owned duration allocation, got %g", n)
	}
	clear(data)
	if !slices.Equal(got, values) {
		t.Fatal("aliased input")
	}
	if empty := NewDecoder([]byte{0}).ReadDurationArray(); empty == nil || len(empty) != 0 {
		t.Fatal("zero count must remain present")
	}
	for _, bad := range [][]byte{nil, {2, 1}, {2, 0, 0x80}, {1, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 2}} {
		dec := NewDecoder(bad)
		if v := dec.ReadDurationArray(); v != nil || dec.Err() == nil {
			t.Fatal("accepted", bad)
		}
	}
}

func TestSignedArrayTruncationPosition(t *testing.T) {
	body := append([]byte{9}, make([]byte, 8)...)
	body = append(body, 0x80)
	dec := NewDecoder(body)
	if dec.ReadIntArray() != nil || dec.Offset() != 9 || fmt.Sprint(dec.Err()) != "codec: invalid svarint at offset 9" {
		t.Fatal(dec.Err(), dec.Offset())
	}
	column := &ColumnarReader{buf: body, off: 1, count: 9}
	if column.ReadColumnInt() != nil || column.Offset() != 9 || fmt.Sprint(column.Err()) != "codec: truncated int column at record 8" {
		t.Fatal(column.Err(), column.Offset())
	}
}

func TestNamedUUIDArrayOwnsOneResult(t *testing.T) {
	type key [16]byte
	want := []key{{0: 1, 15: 2}, {7: 0xff, 10: 42}}
	buf := append(append([]byte{2}, want[0][:]...), want[1][:]...)
	var got []key
	if n := testing.AllocsPerRun(100, func() {
		dec := NewDecoder(buf)
		got = ReadUUIDArrayAs[key](dec)
		if err := dec.Finish(); err != nil {
			t.Fatal(err)
		}
	}); n != 1 {
		t.Fatalf("named UUID result allocated %g times", n)
	}
	clear(buf)
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("decoded UUIDs = %v", got)
	}
	if empty := ReadUUIDArrayAs[key](NewDecoder([]byte{0})); empty == nil || len(empty) != 0 {
		t.Fatal("lost empty UUID list")
	}
	bad := NewDecoder([]byte{1, 0})
	if ReadUUIDArrayAs[key](bad) != nil || bad.Err() == nil {
		t.Fatal("truncated UUID list")
	}
}

// Empty fields remain present. A failed header or an earlier decode error
// must never be mistaken for that fast path.
func TestArrayEmptyAndFailedHeaders(t *testing.T) {
	for _, tc := range []struct {
		name string
		read func(*Decoder) bool
	}{
		{"Int", func(d *Decoder) bool { return d.ReadIntArray() != nil }},
		{"Duration", func(d *Decoder) bool { return d.ReadDurationArray() != nil }},
		{"UUID", func(d *Decoder) bool { return d.ReadUUIDArray() != nil }},
		{"NamedUUID", func(d *Decoder) bool { type id [16]byte; return ReadUUIDArrayAs[id](d) != nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := NewDecoder([]byte{0, 1, 2})
			if !tc.read(d) || d.Offset() != 1 || d.Err() != nil {
				t.Fatalf("empty header consumed next field: %+v", d)
			}
			if got := d.ReadInt(); got != -1 {
				t.Fatalf("trailing field=%d", got)
			}
			for _, raw := range [][]byte{{0x80}, {1}, {0x80, 0x80, 1}} {
				d = NewDecoder(raw)
				if tc.read(d) || d.Err() == nil {
					t.Fatalf("failed header accepted: %x", raw)
				}
			}
			d = NewDecoder([]byte{0})
			d.err = ErrInsufficientElementBytes
			if tc.read(d) || d.Err() != ErrInsufficientElementBytes {
				t.Fatal("lost decoder error")
			}
		})
	}
	r := ColumnarReader{}
	if vals := r.ReadColumnInt(); vals == nil || r.Err() != nil {
		t.Fatal("empty column missing")
	}
	r.err = ErrInsufficientElementBytes
	if vals := r.ReadColumnInt(); vals != nil || r.Err() != ErrInsufficientElementBytes {
		t.Fatal("failed column accepted")
	}
}

func TestColumnIntSingleton(t *testing.T) {
	for _, v := range []int64{0, 1, -255, 256, 1 << 20, math.MaxInt64, math.MinInt64} {
		buf := append(AppendSvarint([]byte{77}, v), 0x81)
		r := ColumnarReader{buf: buf, off: 1, count: 1}
		values := r.ReadColumnInt()
		if len(values) != 1 || values[0] != v || r.Err() != nil || r.Offset() != len(buf)-1 {
			t.Fatalf("singleton %d: values=%v at %d, err=%v", v, values, r.Offset(), r.Err())
		}
		buf[1] ^= 1
		if values[0] != v {
			t.Fatal("column retained the input buffer")
		}
	}
	for _, payload := range [][]byte{{0x81}, bytes.Repeat([]byte{0xff}, 10)} {
		r := ColumnarReader{buf: append([]byte{77}, payload...), off: 1, count: 1}
		if values := r.ReadColumnInt(); values != nil || r.Offset() != 1 || fmt.Sprint(r.Err()) != "codec: truncated int column at record 0" {
			t.Fatalf("bad singleton: values=%v at %d, err=%v", values, r.Offset(), r.Err())
		}
	}
}
