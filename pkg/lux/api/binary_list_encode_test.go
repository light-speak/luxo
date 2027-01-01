package api

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/datetime"
	"github.com/shopspring/decimal"
)

func TestTypedBinaryListWire(t *testing.T) {
	id := uuid.MustParse("550e8400-e29b-41d4-a716-446655440000")
	stamp := time.Unix(datetime.MaxSeconds, 999999999).UTC()
	amount := decimal.New(123456789012345678, -19)
	textTime := "1970-01-01T00:00:01.123456789Z"
	cases := []struct {
		name, kind string
		typed      any
		dynamic    []any
	}{
		{"ints", "Int", []int{-17, 1717}, []any{-17, 1717}},
		{"large int64", "Int", []int64{math.MinInt64, math.MaxInt64}, []any{int64(math.MinInt64), int64(math.MaxInt64)}},
		{"integral floats", "Int", []float64{-4, 8}, []any{float64(-4), float64(8)}},
		{"duration", "Duration", []time.Duration{time.Second, -time.Nanosecond}, []any{time.Second, -time.Nanosecond}},
		{"int durations", "Duration", []int{1, 2048}, []any{1, 2048}},
		{"int64 durations", "Duration", []int64{-300, 99999}, []any{int64(-300), int64(99999)}},
		{"float", "Float", []float64{math.Copysign(0, -1), 3.25}, []any{math.Copysign(0, -1), 3.25}},
		{"int floats", "Float", []int{1, -3}, []any{1, -3}},
		{"int64 floats", "Float", []int64{9007199254740993, -3}, []any{int64(9007199254740993), int64(-3)}},
		{"string", "String", []string{"東京", ""}, []any{"東京", ""}},
		{"enum", "Enum", []string{"OPEN", "CLOSED"}, []any{"OPEN", "CLOSED"}},
		{"decimal", "Decimal", []decimal.Decimal{amount}, []any{amount}},
		{"decimal text", "Decimal", []string{"+001.2300", "1e2147483647"}, []any{"+001.2300", "1e2147483647"}},
		{"booleans", "Boolean", []bool{false, true}, []any{false, true}},
		{"datetime", "DateTime", []time.Time{stamp}, []any{stamp}},
		{"int64 timestamp", "DateTime", []int64{datetime.MinSeconds, datetime.MaxSeconds}, []any{datetime.MinSeconds, datetime.MaxSeconds}},
		{"float timestamp", "DateTime", []float64{-1, 40}, []any{float64(-1), float64(40)}},
		{"timestamp text", "DateTime", []string{textTime}, []any{textTime}},
		{"uuid", "UUID", []uuid.UUID{id}, []any{id}},
		{"fixed uuid", "UUID", [][16]byte{[16]byte(id)}, []any{[16]byte(id)}},
		{"uuid text", "UUID", []string{id.String()}, []any{id.String()}},
		{"bytes", "Bytes", [][]byte{nil, {0, 0xff}}, []any{[]byte(nil), []byte{0, 0xff}}},
		{"JSON documents", "JSON", []json.RawMessage{json.RawMessage("null"), json.RawMessage("900719925474099999999")}, []any{json.RawMessage("null"), json.RawMessage("900719925474099999999")}},
		{"JSON array text", "JSON", json.RawMessage("[null,900719925474099999999]"), []any{json.RawMessage("null"), json.RawMessage("900719925474099999999")}},
		{"empty wrong element type", "String", []int(nil), []any(nil)},
		{"empty bytes as JSON", "JSON", [][]byte{}, []any{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, nullable := range []bool{false, true} {
				meta := []ParamMeta{{Name: "values", Type: c.kind, FieldID: 2, IsList: true, Nullable: nullable}}
				want, err := EncodeBinaryRequest(1, nil, map[string]any{"values": c.dynamic}, meta)
				if err != nil {
					t.Fatal(err)
				}
				got, err := EncodeBinaryRequest(1, nil, map[string]any{"values": c.typed}, meta)
				if err != nil || !bytes.Equal(got, want) {
					t.Fatalf("typed %x, dynamic %x, error %v", got, want, err)
				}
			}
		})
	}
	for _, kind := range []string{"Bytes", "Model", "Sealed"} {
		var values any = BinaryMessages{nil, {0, 0xff}}
		if kind == "Bytes" {
			values = [][]byte{nil, {0, 0xff}}
		}
		meta := []ParamMeta{{Name: "values", Type: kind, TypeName: "Item", FieldID: 2, IsList: true, Nullable: true}}
		got, err := EncodeBinaryRequest(1, nil, map[string]any{"values": values}, meta)
		want := []byte{1, 0, 2, 1, 2, 0, 2, 0, 0xff, 0}
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s encoded %x, want %x, error %v", kind, got, want, err)
		}
	}
}

func TestTypedBinaryListErrors(t *testing.T) {
	cases := []struct {
		name, kind, want string
		values           any
	}{
		{"fractional integer", "Int", "param values[1]: expected Int, got float64", []float64{1, 2.5}},
		{"int overflow", "Int", "param values[1]: expected Int, got float64", []float64{3, math.Exp2(63)}},
		{"invalid float", "Float", "param values[1]: expected Float, got float64", []float64{1, math.Inf(1)}},
		{"invalid dynamic float", "Float", "param values[1]: expected Float, got float64", []any{float64(1), math.Inf(1)}},
		{"invalid UTF-8", "String", "param values[1]: expected String, got string", []string{"ok", "\xff"}},
		{"invalid dynamic UTF-8", "String", "param values[1]: expected String, got string", []any{"ok", "\xff"}},
		{"invalid enum text", "Enum", "param values[1]: expected Enum, got string", []string{"ok", "\xff"}},
		{"invalid decimal text", "Decimal", "param values[1]: expected Decimal, got string", []string{"1", "bad"}},
		{"invalid timestamp text", "DateTime", "param values[1]: expected DateTime, got string", []string{"2000-01-01T00:00:00Z", "bad"}},
		{"timestamp out of range", "DateTime", "param values[1]: expected DateTime, got time.Time", []time.Time{time.Unix(0, 0), time.Unix(datetime.MaxSeconds+1, 0)}},
		{"int64 time out of range", "DateTime", "param values[1]: expected DateTime, got int64", []int64{0, datetime.MaxSeconds + 1}},
		{"invalid float timestamp", "DateTime", "param values[1]: expected DateTime, got float64", []float64{0, 0.25}},
		{"invalid UUID text", "UUID", "param values[1]: expected UUID, got string", []string{"550e8400-e29b-41d4-a716-446655440000", "bad"}},
		{"invalid JSON document", "JSON", "param values[1]: invalid JSON", []json.RawMessage{json.RawMessage("null"), json.RawMessage("{")}},
		{"bytes as JSON", "JSON", "param values[0]: expected JSON, got []uint8", [][]byte{[]byte("null")}},
		{"bool as float", "Float", "param values[0]: expected Float, got bool", []bool{true}},
		{"float as bool", "Boolean", "param values[0]: expected Boolean, got float64", []float64{1}},
		{"string as bool", "Boolean", "param values[0]: expected Boolean, got string", []string{"true"}},
		{"duration as int", "Int", "param values[0]: expected Int, got time.Duration", []time.Duration{1}},
		{"timestamp as int", "Int", "param values[0]: expected Int, got time.Time", []time.Time{time.Unix(0, 0)}},
		{"decimal as int", "Int", "param values[0]: expected Int, got decimal.Decimal", []decimal.Decimal{decimal.NewFromInt(1)}},
		{"uuid as int", "Int", "param values[0]: expected Int, got uuid.UUID", []uuid.UUID{{}}},
		{"int timestamp", "DateTime", "param values[0]: expected DateTime, got int", []int{1}},
		{"wrong empty model slice", "Model", "param values: expected list of Item, got [][]uint8", [][]byte{}},
		{"unrecognized slice", "Float", "param values: expected list of Float, got []float32", []float32{1}},
		{"unrecognized empty JSON slice", "Int", fmt.Sprintf("param values: expected list of Int, got %T", []json.RawMessage{}), []json.RawMessage{}},
		{"unknown kind", "Unrecognized", "param values: unknown type Unrecognized", []int{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			meta := []ParamMeta{{Name: "values", Type: c.kind, TypeName: "Item", FieldID: 2, IsList: true}}
			got, err := EncodeBinaryRequest(1, nil, map[string]any{"values": c.values}, meta)
			if got != nil || err == nil || err.Error() != c.want {
				t.Fatalf("encoded %x, error %v, want %s", got, err, c.want)
			}
		})
	}
}

func TestBinaryDateTimeListPropagatesWriterError(t *testing.T) {
	value := time.Unix(datetime.MaxSeconds+1, 0)
	var enc codec.Encoder
	err := encodeBinaryDateTimeList(&enc, ParamMeta{Name: "values"}, []time.Time{value}, func(value time.Time) (time.Time, bool) {
		return value, true
	})
	if err != codec.ErrInvalidDateTime || len(enc.Bytes()) != 0 {
		t.Fatalf("failed timestamp wrote %x, error %v", enc.Bytes(), err)
	}
}

func TestBinaryFloatIntBounds(t *testing.T) {
	for _, c := range []struct {
		name  string
		value float64
		want  int64
		valid bool
	}{
		{"minimum", -0x1p63, math.MinInt64, true},
		{"above minimum", math.Nextafter(-0x1p63, 0), math.MinInt64 + 1024, true},
		{"below minimum", math.Nextafter(-0x1p63, math.Inf(-1)), 0, false},
		{"below maximum", math.Nextafter(0x1p63, 0), math.MaxInt64 - 1023, true},
		{"maximum", 0x1p63, 0, false},
		{"above maximum", math.Nextafter(0x1p63, math.Inf(1)), 0, false},
		{"nan", math.NaN(), 0, false},
		{"positive infinity", math.Inf(1), 0, false},
		{"negative infinity", math.Inf(-1), 0, false},
		{"fractional", -4.25, 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, input := range []struct {
				values any
				exact  any
				list   bool
			}{
				{c.value, c.want, false},
				{[]any{c.value}, []any{c.want}, true},
				{[]float64{c.value}, []int64{c.want}, true},
			} {
				meta := []ParamMeta{{Name: "values", Type: "Int", FieldID: 2, IsList: input.list}}
				got, err := EncodeBinaryRequest(1, nil, map[string]any{"values": input.values}, meta)
				if !c.valid {
					if got != nil || err == nil {
						t.Fatalf("out-of-range %T encoded %x, error %v", input.values, got, err)
					}
					continue
				}
				want, exactErr := EncodeBinaryRequest(1, nil, map[string]any{"values": input.exact}, meta)
				if err != nil || exactErr != nil || !bytes.Equal(got, want) {
					t.Fatalf("%T encoded %x, want %x, errors %v / %v", input.values, got, want, err, exactErr)
				}
			}
		})
	}
}

func TestTypedBinaryListAvoidsIntermediateAllocations(t *testing.T) {
	id := uuid.MustParse("550e8400-e29b-41d4-a716-446655440000")
	tests := []struct {
		kind   string
		values any
	}{
		{"Int", []int{1 << 29, -(1 << 29)}},
		{"Int", []int64{math.MaxInt64, math.MinInt64, 9007199254740993}},
		{"Int", []float64{9007199254740992, -9007199254740992}},
		{"Duration", []time.Duration{time.Second, -time.Hour}},
		{"Float", []float64{1.25, -90.01}},
		{"String", []string{"large constant text", "東京"}},
		{"Boolean", []bool{true, false}},
		{"Bytes", [][]byte{{1, 2, 3}, {4, 5}}},
		{"DateTime", []time.Time{time.Unix(1234, 567)}},
		{"UUID", []uuid.UUID{id}},
		{"UUID", [][16]byte{[16]byte(id)}},
	}
	for _, test := range tests {
		meta := ParamMeta{Name: "values", Type: test.kind, FieldID: 2, IsList: true}
		enc := codec.NewEncoder(make([]byte, 0, 512))
		var err error
		n := testing.AllocsPerRun(100, func() {
			enc.Reset()
			err = encodeBinaryParam(&enc, meta, test.values)
		})
		if n != 0 || err != nil || len(enc.Bytes()) <= 2 {
			t.Errorf("%s %T: %v allocations, %x, %v", test.kind, test.values, n, enc.Bytes(), err)
		}
	}
}

func TestTypedBinaryDecimalListOnlyAllocatesForFormatting(t *testing.T) {
	amount := decimal.New(123456789012345678, -19)
	amounts := []decimal.Decimal{amount, amount.Neg()}
	meta := ParamMeta{Name: "values", Type: "Decimal", FieldID: 2, IsList: true}
	enc := codec.NewEncoder(make([]byte, 0, 512))
	allocations := func(values any) float64 {
		return testing.AllocsPerRun(100, func() {
			enc.Reset()
			if err := encodeBinaryParam(&enc, meta, values); err != nil {
				t.Fatal(err)
			}
		})
	}
	typed := allocations(amounts)
	preboxed := allocations([]any{amounts[0], amounts[1]})
	if typed > preboxed {
		t.Fatalf("typed list needs %v allocations, preboxed list needs %v", typed, preboxed)
	}
}

func TestTypedBinaryListChecksLimitsBeforeEncoding(t *testing.T) {
	count := codec.MaxArrayElements + 1
	ints := make([]int64, count)
	floats := make([]float64, count)
	text := make([]string, count)
	for _, c := range []struct {
		kind   string
		values any
	}{
		{"Int", ints},
		{"DateTime", ints},
		{"Float", floats},
		{"Int", floats},
		{"Boolean", floats},
		{"Boolean", make([]bool, count)},
		{"String", text},
		{"UUID", text},
		{"UUID", make([][16]byte, count)},
	} {
		enc := codec.NewEncoder(make([]byte, 0, 8))
		meta := ParamMeta{Name: "values", Type: c.kind, FieldID: 2, IsList: true}
		var err error
		n := testing.AllocsPerRun(1, func() {
			enc.Reset()
			err = encodeBinaryListValue(&enc, meta, c.values)
		})
		if n != 0 || err != codec.ErrInvalidArrayCount || len(enc.Bytes()) != 0 {
			t.Errorf("%s %T: oversized list wrote %x with %v allocations, error %v", c.kind, c.values, enc.Bytes(), n, err)
		}
	}
}

func signedListReservationFixture() (values []int64, wire []byte) {
	values = append(values, 0, -1, math.MinInt64, math.MaxInt64)
	for shift := 6; shift < 63; shift += 7 {
		boundary := int64(1) << shift
		values = append(values, boundary-1, boundary, -boundary, -boundary-1)
	}
	for len(values) < 1024 {
		values = append(values, values[:min(len(values), 1024-len(values))]...)
	}
	wire = binary.AppendUvarint(nil, uint64(len(values)))
	for _, value := range values {
		wire = binary.AppendVarint(wire, value)
	}
	return values, append(wire, 0)
}

func TestBinarySignedListCapacity(t *testing.T) {
	values, want := signedListReservationFixture()
	for _, c := range []struct {
		name       string
		initialCap int
		allocs     float64
	}{
		{"empty", 0, 1},
		{"below count width", 1, 1},
		{"below minimum", len(values) + 2, 1},
		{"half capacity", len(want) / 2, 1},
		{"one below actual", len(want) - 1, 1},
		{"exact fit", len(want), 0},
		{"above worst case", 1 + binary.MaxVarintLen64*(len(values)+1), 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			initial := make([]byte, 0, c.initialCap)
			var enc codec.Encoder
			allocs := testing.AllocsPerRun(30, func() {
				enc = codec.NewEncoder(initial)
				if err := encodeSignedList(&enc, values); err != nil {
					t.Fatal(err)
				}
				enc.WriteEnd()
			})
			if !bytes.Equal(enc.Bytes(), want) || allocs != c.allocs {
				t.Fatalf("len=%d, equal=%t, allocations=%v, want %v", len(enc.Bytes()), bytes.Equal(enc.Bytes(), want), allocs, c.allocs)
			}
			allocs = testing.AllocsPerRun(30, func() {
				enc.Reset()
				if err := encodeSignedList(&enc, values); err != nil {
					t.Fatal(err)
				}
				enc.WriteEnd()
			})
			if !bytes.Equal(enc.Bytes(), want) || allocs != 0 {
				t.Fatalf("reused encoder allocated %v or changed wire bytes", allocs)
			}
		})
	}
}

func TestEncodeBinaryRequestLargeSignedListAllocations(t *testing.T) {
	const count = 1024
	values := make([]int64, count)
	want := binary.AppendUvarint([]byte{1, 0, 2}, count)
	for i := range values {
		values[i] = 9007199254740993 + int64(i)
		want = binary.AppendVarint(want, values[i])
	}
	want = append(want, 0)
	params := map[string]any{"ids": values}
	meta := []ParamMeta{{Name: "ids", Type: "Int", FieldID: 2, IsList: true}}
	var got []byte
	allocs := testing.AllocsPerRun(30, func() {
		var err error
		got, err = EncodeBinaryRequest(1, nil, params, meta)
		if err != nil {
			t.Fatal(err)
		}
	})
	if !bytes.Equal(got, want) || allocs > 2 {
		t.Fatalf("len=%d, equal=%t, allocations=%v, want at most 2", len(got), bytes.Equal(got, want), allocs)
	}
}

func BenchmarkBinarySignedListCapacity(b *testing.B) {
	values, want := signedListReservationFixture()
	for _, c := range []struct {
		name       string
		initialCap int
		reuse      bool
	}{
		{"cold", 0, false},
		{"insufficient", len(values) + 2, false},
		{"partial", len(want) / 2, false},
		{"exact", len(want), true},
		{"ample", binary.MaxVarintLen64*(len(values)+1) + 1, true},
	} {
		b.Run(c.name, func(b *testing.B) {
			initial := make([]byte, 0, c.initialCap)
			enc := codec.NewEncoder(initial)
			b.ReportAllocs()
			for b.Loop() {
				if c.reuse {
					enc.Reset()
				} else {
					enc = codec.NewEncoder(initial)
				}
				if err := encodeSignedList(&enc, values); err != nil {
					b.Fatal(err)
				}
				enc.WriteEnd()
			}
			if !bytes.Equal(enc.Bytes(), want) {
				b.Fatal("changed wire bytes")
			}
		})
	}
}

func BenchmarkEncodeBinaryRequestTypedList(b *testing.B) {
	for _, count := range []int{1, 32, 128, 1024} {
		values := make([]int64, count)
		dynamic := make([]any, count)
		for i := range values {
			values[i] = 9007199254740993 + int64(i)
			dynamic[i] = values[i]
		}
		meta := []ParamMeta{{Name: "ids", Type: "Int", FieldID: 2, IsList: true}}
		for _, c := range []struct {
			name   string
			values any
		}{{"typed", values}, {"dynamic", dynamic}} {
			b.Run(fmt.Sprintf("%s/%d", c.name, count), func(b *testing.B) {
				params := map[string]any{"ids": c.values}
				b.ReportAllocs()
				for b.Loop() {
					if wire, err := EncodeBinaryRequest(1, nil, params, meta); err != nil || len(wire) == 0 {
						b.Fatalf("empty or failed request, error %v", err)
					}
				}
			})
		}
	}
}

func TestBinaryBoolListReusesPrefilledStorage(t *testing.T) {
	for _, count := range []int{0, 1, 2, 63, 126, 127, 128, 129, 16383, 16384} {
		values := make([]bool, count)
		const prefix = "request"
		want := binary.AppendUvarint([]byte(prefix), uint64(count))
		for i := range values {
			values[i] = i%3 == 0
			if values[i] {
				want = append(want, 1)
			} else {
				want = append(want, 0)
			}
		}
		want = append(want, 0)
		for _, capacity := range []int{len(prefix), len(want) - 1, len(want), len(want) + 7} {
			storage := bytes.Repeat([]byte{0xff}, capacity)
			copy(storage, prefix)
			enc := codec.NewEncoder(storage[:len(prefix):capacity])
			if err := encodeTypedBoolList(&enc, values); err != nil {
				t.Fatal(err)
			}
			enc.WriteEnd()
			got := enc.Bytes()
			if !bytes.Equal(got, want) || (capacity >= len(want) && &got[0] != &storage[0]) {
				t.Fatalf("count %d capacity %d: wire or reuse mismatch", count, capacity)
			}
		}
	}
}

func TestBinaryFixedWidthListReservation(t *testing.T) {
	const count = 128
	flags := make([]bool, count)
	ids := make([]uuid.UUID, count)
	wantBool := binary.AppendUvarint([]byte{7}, count)
	wantUUID := binary.AppendUvarint([]byte{7}, count)
	for i := range flags {
		flags[i] = i%2 == 1
		ids[i][i%16] = byte(i)
		wantBool = append(wantBool, byte(i%2))
		wantUUID = append(wantUUID, ids[i][:]...)
	}
	for _, c := range []struct {
		kind   string
		values any
		want   []byte
	}{
		{"Boolean", flags, append(wantBool, 0)},
		{"UUID", ids, append(wantUUID, 0)},
	} {
		meta := ParamMeta{Name: "values", Type: c.kind, FieldID: 7, IsList: true}
		for _, capacity := range []int{1, 8, len(c.want) / 2, len(c.want) - 1, len(c.want)} {
			initial := make([]byte, 1, capacity)
			initial[0] = 7
			var got []byte
			n := testing.AllocsPerRun(20, func() {
				enc := codec.NewEncoder(initial)
				if err := encodeBinaryListValue(&enc, meta, c.values); err != nil {
					t.Fatal(err)
				}
				enc.WriteEnd()
				got = enc.Bytes()
			})
			maxAllocs := 1.0
			if capacity == len(c.want) {
				maxAllocs = 0
			}
			if !bytes.Equal(got, c.want) || n > maxAllocs {
				t.Errorf("%s capacity %d: wire equal=%t, allocations %v, want <= %v", c.kind, capacity, bytes.Equal(got, c.want), n, maxAllocs)
			}
		}
	}
}

func BenchmarkBinaryFixedWidthList(b *testing.B) {
	for _, count := range []int{1, 128, 1024} {
		for _, c := range []struct {
			kind   string
			values any
			width  int
		}{
			{"Boolean", make([]bool, count), 1},
			{"UUID", make([]uuid.UUID, count), 16},
		} {
			meta := ParamMeta{Name: "values", Type: c.kind, FieldID: 7, IsList: true}
			for _, reuse := range []bool{false, true} {
				b.Run(fmt.Sprintf("%s/%d/reuse=%t", c.kind, count, reuse), func(b *testing.B) {
					initial := make([]byte, 0, 8)
					if reuse {
						initial = make([]byte, 0, binary.MaxVarintLen64+count*c.width+1)
					}
					b.ReportAllocs()
					for b.Loop() {
						enc := codec.NewEncoder(initial)
						if err := encodeBinaryListValue(&enc, meta, c.values); err != nil {
							b.Fatal(err)
						}
						enc.WriteEnd()
					}
				})
			}
		}
	}
}

// Growing the encoder may retain the live prefix, never the unrelated
// contents of a previously used backing array.
func TestBinaryListGrowthCopiesOnlyWrittenBytes(t *testing.T) {
	const count = 128
	initial := bytes.Repeat([]byte{0xbd}, 80)
	initial[0] = 7
	enc := codec.NewEncoder(initial[:1])
	if err := writeFixedListHeader(&enc, count, 1); err != nil {
		t.Fatal(err)
	}
	buf := enc.Bytes()
	if !bytes.Equal(buf, binary.AppendUvarint([]byte{7}, count)) || cap(buf) < len(buf)+count+1 {
		t.Fatalf("bad list header or insufficient capacity: %x/%d", buf, cap(buf))
	}
	for _, b := range buf[len(buf):cap(buf)] {
		if b != 0 {
			t.Fatal("reservation copied unused source capacity")
		}
	}
}
