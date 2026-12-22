package codec

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"testing"
	"unsafe"

	"github.com/light-speak/luxo/internal/testutil"
)

// --- Wire-level tests ---

func TestWireReadersRejectInvalidOffsets(t *testing.T) {
	readers := map[string]func([]byte, int) int{
		"varint":   func(b []byte, off int) int { _, n := ReadVarint(b, off); return n },
		"signed":   func(b []byte, off int) int { _, n := ReadSvarint(b, off); return n },
		"float":    func(b []byte, off int) int { _, n := ReadFixed64(b, off); return n },
		"bytes":    func(b []byte, off int) int { _, n := ReadBytes(b, off); return n },
		"string":   func(b []byte, off int) int { _, n := ReadString(b, off); return n },
		"bool":     func(b []byte, off int) int { _, n := ReadBool(b, off); return n },
		"array":    func(b []byte, off int) int { _, n := ReadArrayHeader(b, off); return n },
		"nullable": func(b []byte, off int) int { _, n := ReadNullable(b, off); return n },
		"uuid":     func(b []byte, off int) int { _, n := ReadUUID(b, off); return n },
		"datetime": func(b []byte, off int) int { _, n := ReadDateTime(b, off); return n },
	}
	for name, read := range readers {
		t.Run(name, func(t *testing.T) {
			for _, buf := range [][]byte{nil, make([]byte, 16)} {
				for _, off := range []int{-1, math.MinInt, math.MaxInt, math.MaxInt - 7, len(buf), len(buf) + 1} {
					func() {
						defer func() {
							if recovered := recover(); recovered != nil {
								t.Errorf("offset %d panicked: %v", off, recovered)
							}
						}()
						if n := read(buf, off); n != 0 {
							t.Errorf("offset %d consumed %d bytes", off, n)
						}
					}()
				}
			}
		})
	}
}

func TestNullableRootEnvelope(t *testing.T) {
	for _, test := range []struct {
		data        []byte
		null, valid bool
	}{
		{nil, false, false}, {[]byte{0}, true, true}, {[]byte{1}, false, false},
		{[]byte{2}, false, false}, {[]byte{0, 0}, false, false},
		{[]byte{1, 0}, false, true}, {[]byte{1, 84}, false, true},
	} {
		value, null, err := UnwrapNullableRoot(test.data)
		if (err == nil) != test.valid || null != test.null {
			t.Fatalf("%x: %x %v %v", test.data, value, null, err)
		}
		if err != nil && !errors.Is(err, ErrInvalidNullableRoot) {
			t.Fatal(err)
		}
		if test.valid && !bytes.Equal(value, test.data[1:]) {
			t.Fatal("changed payload")
		}
		if test.valid && !null && &value[0] != &test.data[1] {
			t.Fatal("copied payload")
		}
	}
	if allocations := testing.AllocsPerRun(100, func() {
		_, _, _ = UnwrapNullableRoot([]byte{0})
		_, _, _ = UnwrapNullableRoot([]byte{1, 84})
	}); allocations != 0 {
		t.Fatalf("root envelope allocated: %v", allocations)
	}
}

func TestColumnarReaderHeaderDoesNotAllocate(t *testing.T) {
	data := []byte{1, 0, 1, 0, 0}
	allocs := testing.AllocsPerRun(100, func() {
		reader := NewColumnarReader(data)
		if reader.Err() != nil || reader.Count() != 1 || reader.ArenaSize() != 0 {
			t.Fatal("invalid columnar header")
		}
	})
	if allocs != 0 {
		t.Fatalf("columnar header parsing allocated %v times", allocs)
	}
}

func TestVarint(t *testing.T) {
	cases := []uint64{0, 1, 127, 128, 255, 256, 16383, 16384, math.MaxUint64}
	for _, c := range cases {
		buf := AppendVarint(nil, c)
		got, n := ReadVarint(buf, 0)
		if n == 0 {
			t.Fatalf("ReadVarint failed for %d", c)
		}
		if got != c {
			t.Fatalf("varint %d: got %d", c, got)
		}
		if n != len(buf) {
			t.Fatalf("varint %d: consumed %d of %d bytes", c, n, len(buf))
		}
	}
}

func TestSvarint(t *testing.T) {
	cases := []int64{0, 1, -1, 127, -128, 255, -256, math.MaxInt64, math.MinInt64}
	for _, c := range cases {
		buf := AppendSvarint(nil, c)
		got, n := ReadSvarint(buf, 0)
		if n == 0 {
			t.Fatalf("ReadSvarint failed for %d", c)
		}
		if got != c {
			t.Fatalf("svarint %d: got %d", c, got)
		}
	}
}

func TestFixed64(t *testing.T) {
	cases := []float64{0, 1.0, -1.0, 3.14, math.MaxFloat64, math.SmallestNonzeroFloat64}
	for _, c := range cases {
		buf, err := AppendFixed64(nil, c)
		if err != nil {
			t.Fatal(err)
		}
		got, n := ReadFixed64(buf, 0)
		if n != 8 {
			t.Fatalf("fixed64 consumed %d bytes", n)
		}
		if got != c {
			t.Fatalf("fixed64 %f: got %f", c, got)
		}
	}
}

func TestString(t *testing.T) {
	cases := []string{"", "hello", "你好世界", "a string with spaces and special chars: !@#$%"}
	for _, c := range cases {
		buf, err := AppendString(nil, c)
		if err != nil {
			t.Fatal(err)
		}
		got, n := ReadString(buf, 0)
		if n == 0 {
			t.Fatalf("ReadString failed for %q", c)
		}
		if got != c {
			t.Fatalf("string %q: got %q", c, got)
		}
	}
}

func TestBool(t *testing.T) {
	for _, c := range []bool{true, false} {
		buf := AppendBool(nil, c)
		got, n := ReadBool(buf, 0)
		if n == 0 {
			t.Fatal("ReadBool failed")
		}
		if got != c {
			t.Fatalf("bool %v: got %v", c, got)
		}
	}
	if _, n := ReadBool([]byte{2}, 0); n != 0 {
		t.Fatal("non-canonical bool should fail")
	}
	if _, n := ReadBool([]byte{0x81, 0}, 0); n != 0 {
		t.Fatal("overlong bool should fail")
	}
}

func TestNullable(t *testing.T) {
	// null
	buf := AppendNull(nil)
	present, n := ReadNullable(buf, 0)
	if n != 1 || present {
		t.Fatal("expected null")
	}

	// present
	buf = AppendPresent(nil)
	present, n = ReadNullable(buf, 0)
	if n != 1 || !present {
		t.Fatal("expected present")
	}

	if _, n = ReadNullable([]byte{2}, 0); n != 0 {
		t.Fatal("non-canonical nullable marker should fail")
	}
}

// --- Encoder/Decoder round-trip ---

func TestEncoderDecoderRoundTrip(t *testing.T) {
	// Simulate: TaskAssignedEvent { TaskId: 42, AssigneeId: 7 }
	var enc Encoder
	enc.WriteFieldInt(1, 42)
	enc.WriteFieldInt(2, 7)
	enc.WriteEnd()

	data := enc.Bytes()
	t.Logf("encoded %d bytes (JSON would be ~40)", len(data))

	dec := NewDecoder(data)
	var taskId, assigneeId int64
	for dec.NextField() {
		switch dec.FieldID() {
		case 1:
			taskId = dec.ReadInt()
		case 2:
			assigneeId = dec.ReadInt()
		}
	}
	if dec.Err() != nil {
		t.Fatal(dec.Err())
	}
	if taskId != 42 {
		t.Fatalf("taskId: got %d", taskId)
	}
	if assigneeId != 7 {
		t.Fatalf("assigneeId: got %d", assigneeId)
	}
}

func TestEncoderReusesSuppliedBuffer(t *testing.T) {
	buffer := make([]byte, 1, 64)
	buffer[0] = 99
	enc := NewEncoder(buffer)
	enc.WriteFieldInt(1, 42)
	enc.WriteEnd()
	encoded := enc.Bytes()
	if encoded[0] != 99 || &encoded[0] != &buffer[0] {
		t.Fatal("encoder lost prefix or copied supplied storage")
	}
	dec := NewDecoder(encoded[1:])
	if !dec.NextField() || dec.FieldID() != 1 || dec.ReadInt() != 42 || dec.NextField() || dec.Finish() != nil {
		t.Fatal("invalid appended message")
	}
	enc.Reset()
	enc.WriteEnd()
	if len(enc.Bytes()) != 1 || &enc.Bytes()[0] != &buffer[0] {
		t.Fatal("reset did not reuse storage")
	}
}

func TestEncoderValueWritersAndReset(t *testing.T) {
	uuidValue := [16]byte{1, 2, 3}
	var enc Encoder
	enc.WriteFieldHeader(7)
	enc.WriteNull()
	enc.WritePresent()
	enc.WriteInt(-3)
	enc.WriteVarint(4)
	enc.WriteFloat(1.5)
	enc.WriteString("x")
	enc.WriteBool(true)
	enc.WriteBytes([]byte{5, 6})
	enc.WriteUUID(uuidValue)
	enc.WriteArrayHeader(2)

	var want []byte
	want = AppendVarint(want, 7)
	want = AppendNull(want)
	want = AppendPresent(want)
	want = AppendSvarint(want, -3)
	want = AppendVarint(want, 4)
	want = binary.LittleEndian.AppendUint64(want, math.Float64bits(1.5))
	want = AppendBytes(want, []byte("x"))
	want = AppendBool(want, true)
	want = AppendBytes(want, []byte{5, 6})
	want = AppendUUID(want, uuidValue)
	want = AppendVarint(want, uint64(2))
	if !bytes.Equal(enc.Bytes(), want) {
		t.Fatalf("encoded values = %v, want %v", enc.Bytes(), want)
	}
	enc.Reset()
	if len(enc.Bytes()) != 0 {
		t.Fatalf("Reset left %d bytes", len(enc.Bytes()))
	}
}

func TestEncoderDecoderMixed(t *testing.T) {
	// Simulate: UserCreated { Id: 1, Name: "alice", Email: "alice@test.com", Score: 99.5, Active: true }
	var enc Encoder
	enc.WriteFieldInt(1, 1)
	enc.WriteFieldString(2, "alice")
	enc.WriteFieldString(3, "alice@test.com")
	enc.WriteFieldFloat(4, 99.5)
	enc.WriteFieldBool(5, true)
	enc.WriteEnd()

	data := enc.Bytes()
	t.Logf("encoded %d bytes", len(data))

	dec := NewDecoder(data)
	var id int64
	var name, email string
	var score float64
	var active bool

	for dec.NextField() {
		switch dec.FieldID() {
		case 1:
			id = dec.ReadInt()
		case 2:
			name = dec.ReadString()
		case 3:
			email = dec.ReadString()
		case 4:
			score = dec.ReadFloat()
		case 5:
			active = dec.ReadBool()
		}
	}
	if dec.Err() != nil {
		t.Fatal(dec.Err())
	}
	if id != 1 || name != "alice" || email != "alice@test.com" || score != 99.5 || !active {
		t.Fatalf("got: id=%d name=%s email=%s score=%f active=%v", id, name, email, score, active)
	}
}

func TestEncoderDecoderNullable(t *testing.T) {
	val := int64(42)
	var enc Encoder
	enc.WriteFieldIntPtr(1, &val)   // present
	enc.WriteFieldIntPtr(2, nil)    // null
	enc.WriteFieldStringPtr(3, nil) // null string
	s := "hello"
	enc.WriteFieldStringPtr(4, &s) // present string
	enc.WriteEnd()

	dec := NewDecoder(enc.Bytes())
	var f1, f2 *int64
	var f3, f4 *string
	for dec.NextField() {
		switch dec.FieldID() {
		case 1:
			f1 = dec.ReadIntPtr()
		case 2:
			f2 = dec.ReadIntPtr()
		case 3:
			f3 = dec.ReadStringPtr()
		case 4:
			f4 = dec.ReadStringPtr()
		}
	}
	if dec.Err() != nil {
		t.Fatal(dec.Err())
	}
	if f1 == nil || *f1 != 42 {
		t.Fatalf("f1: got %v", f1)
	}
	if f2 != nil {
		t.Fatalf("f2: should be nil, got %v", *f2)
	}
	if f3 != nil {
		t.Fatalf("f3: should be nil")
	}
	if f4 == nil || *f4 != "hello" {
		t.Fatalf("f4: got %v", f4)
	}
}

func TestEncoderReset(t *testing.T) {
	var enc Encoder
	enc.WriteFieldInt(1, 100)
	enc.WriteEnd()
	first := len(enc.Bytes())

	enc.Reset()
	enc.WriteFieldInt(1, 200)
	enc.WriteEnd()
	second := len(enc.Bytes())

	if first != second {
		t.Fatalf("sizes should match: %d vs %d", first, second)
	}

	dec := NewDecoder(enc.Bytes())
	dec.NextField()
	if dec.ReadInt() != 200 {
		t.Fatal("should read reset value")
	}
}

func TestDecoderEmpty(t *testing.T) {
	dec := NewDecoder([]byte{0x00}) // just end marker
	if dec.NextField() {
		t.Fatal("empty message should have no fields")
	}
	if dec.Err() != nil {
		t.Fatal(dec.Err())
	}
}

func TestDecoderInvalidData(t *testing.T) {
	dec := NewDecoder([]byte{})
	if dec.NextField() {
		t.Fatal("should not read from empty buf")
	}
	if dec.Err() == nil {
		t.Fatal("message without end marker should be rejected")
	}
}

func TestDecoderFailPreservesFirstError(t *testing.T) {
	dec := NewDecoder(nil)
	first := errors.New("invalid decimal")
	dec.Fail(first)
	dec.Fail(errors.New("later error"))
	if !errors.Is(dec.Err(), first) {
		t.Fatalf("Err() = %v, want first error", dec.Err())
	}
	if dec.NextField() {
		t.Fatal("NextField should stop after Fail")
	}
}

func TestDecoderRejectsMissingEndMarker(t *testing.T) {
	var enc Encoder
	enc.WriteFieldInt(1, 42)
	dec := NewDecoder(enc.Bytes())
	if !dec.NextField() || dec.ReadInt() != 42 {
		t.Fatal("expected the complete field before the truncated tail")
	}
	if dec.NextField() {
		t.Fatal("truncated message should not expose another field")
	}
	if dec.Err() == nil {
		t.Fatal("message without end marker should be rejected")
	}
}

func TestDecoderReadArrayLength(t *testing.T) {
	data := AppendVarint(nil, uint64(3))
	dec := NewDecoder(data)
	if got := dec.ReadArrayLength(); got != 3 || dec.Err() != nil {
		t.Fatalf("ReadArrayLength() = %d, err %v", got, dec.Err())
	}
}

func TestDecoderFinish(t *testing.T) {
	for _, data := range [][]byte{{2}, {2, 42}, {0xff}} {
		dec := NewDecoder(data)
		dec.ReadInt()
		previous := dec.Err()
		err := dec.Finish()
		if len(data) == 1 && data[0] == 2 {
			if err != nil {
				t.Fatal(err)
			}
		} else if err == nil {
			t.Fatalf("accepted invalid boundary: %x", data)
		}
		if previous != nil && err != previous {
			t.Fatal("replaced original error")
		}
		if dec.Finish() != err {
			t.Fatal("Finish changed its result")
		}
	}
}

func TestDecoderReadArrayLengthRejectsOversize(t *testing.T) {
	data := AppendVarint(nil, uint64(MaxArrayElements+1))
	dec := NewDecoder(data)
	if got := dec.ReadArrayLength(); got != 0 || dec.Err() == nil {
		t.Fatalf("ReadArrayLength() = %d, err %v", got, dec.Err())
	}
}

func TestVarintEdgeCases(t *testing.T) {
	// Read from empty
	_, n := ReadVarint(nil, 0)
	if n != 0 {
		t.Fatal("should fail on nil")
	}
	// Read from offset beyond buf
	_, n = ReadVarint([]byte{1}, 5)
	if n != 0 {
		t.Fatal("should fail on out of bounds")
	}
}

func TestFixed64Short(t *testing.T) {
	_, n := ReadFixed64([]byte{1, 2, 3}, 0)
	if n != 0 {
		t.Fatal("should fail on short buf")
	}
}

func TestNullableOutOfBounds(t *testing.T) {
	_, n := ReadNullable([]byte{}, 0)
	if n != 0 {
		t.Fatal("should fail on empty buf")
	}
}

// --- Benchmarks ---

func BenchmarkEncodeEvent(b *testing.B) {
	var enc Encoder
	b.ReportAllocs()
	for b.Loop() {
		enc.Reset()
		enc.WriteFieldInt(1, 42)
		enc.WriteFieldInt(2, 7)
		enc.WriteFieldString(3, "task_assigned")
		enc.WriteEnd()
		_ = enc.Bytes()
	}
}

func BenchmarkDecodeEvent(b *testing.B) {
	var enc Encoder
	enc.WriteFieldInt(1, 42)
	enc.WriteFieldInt(2, 7)
	enc.WriteFieldString(3, "task_assigned")
	enc.WriteEnd()
	data := append([]byte{}, enc.Bytes()...)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		dec := NewDecoder(data)
		for dec.NextField() {
			switch dec.FieldID() {
			case 1:
				_ = dec.ReadInt()
			case 2:
				_ = dec.ReadInt()
			case 3:
				_ = dec.ReadString()
			}
		}
	}
}

// --- Field Mask ---

func TestFieldMaskHas(t *testing.T) {
	mask := testutil.Bytes(t)(FieldMaskSet(nil, 1))
	mask = testutil.Bytes(t)(FieldMaskSet(mask, 3))
	mask = testutil.Bytes(t)(FieldMaskSet(mask, 9))

	if !FieldMaskHas(mask, 1) {
		t.Error("should have field 1")
	}
	if FieldMaskHas(mask, 2) {
		t.Error("should not have field 2")
	}
	if !FieldMaskHas(mask, 3) {
		t.Error("should have field 3")
	}
	if !FieldMaskHas(mask, 9) {
		t.Error("should have field 9")
	}
}

func TestFieldMaskNilIsAll(t *testing.T) {
	if !FieldMaskHas(nil, 1) || !FieldMaskHas(nil, 999) {
		t.Error("nil mask should include all fields")
	}
}

func TestFieldMaskAll(t *testing.T) {
	mask := testutil.Bytes(t)(FieldMaskAll(12))
	for i := 1; i <= 12; i++ {
		if !FieldMaskHas(mask, i) {
			t.Errorf("FieldMaskAll(12) should have field %d", i)
		}
	}
}

// --- Array encoding ---

func TestIntArrayRoundTrip(t *testing.T) {
	var enc Encoder
	enc.WriteFieldIntArray(1, []int64{10, 20, 30, -1, 0})
	enc.WriteEnd()

	dec := NewDecoder(enc.Bytes())
	dec.NextField()
	if dec.FieldID() != 1 {
		t.Fatalf("field = %d", dec.FieldID())
	}
	got := dec.ReadIntArray()
	if dec.Err() != nil {
		t.Fatal(dec.Err())
	}
	if len(got) != 5 || got[0] != 10 || got[3] != -1 {
		t.Fatalf("got %v", got)
	}
}

func TestStringArrayRoundTrip(t *testing.T) {
	var enc Encoder
	enc.WriteFieldStringArray(1, []string{"hello", "world", ""})
	enc.WriteEnd()

	dec := NewDecoder(enc.Bytes())
	dec.NextField()
	got := dec.ReadStringArray()
	if len(got) != 3 || got[0] != "hello" || got[2] != "" {
		t.Fatalf("got %v", got)
	}
}

func TestFloatArrayRoundTrip(t *testing.T) {
	var enc Encoder
	enc.WriteFieldFloatArray(1, []float64{1.1, 2.2, 3.3})
	enc.WriteEnd()

	dec := NewDecoder(enc.Bytes())
	dec.NextField()
	got := dec.ReadFloatArray()
	if len(got) != 3 || got[0] != 1.1 {
		t.Fatalf("got %v", got)
	}
}

func TestEmptyArray(t *testing.T) {
	var enc Encoder
	enc.WriteFieldIntArray(1, []int64{})
	enc.WriteEnd()

	dec := NewDecoder(enc.Bytes())
	dec.NextField()
	got := dec.ReadIntArray()
	if len(got) != 0 {
		t.Fatalf("empty array should have 0 elements, got %d", len(got))
	}
}

func TestBoolArrayRoundTrip(t *testing.T) {
	var enc Encoder
	enc.WriteFieldBoolArray(1, []bool{true, false, true, true})
	enc.WriteEnd()

	dec := NewDecoder(enc.Bytes())
	dec.NextField()
	if dec.FieldID() != 1 {
		t.Fatalf("field = %d", dec.FieldID())
	}
	got := dec.ReadBoolArray()
	if dec.Err() != nil {
		t.Fatal(dec.Err())
	}
	if len(got) != 4 || got[0] != true || got[1] != false || got[3] != true {
		t.Fatalf("got %v", got)
	}
}

func TestBytesArrayRoundTrip(t *testing.T) {
	var enc Encoder
	enc.WriteFieldBytesArray(1, [][]byte{[]byte("alpha"), {}, []byte("\x00\x01\x02")})
	enc.WriteEnd()

	dec := NewDecoder(enc.Bytes())
	dec.NextField()
	got := dec.ReadBytesArray()
	if dec.Err() != nil {
		t.Fatal(dec.Err())
	}
	if len(got) != 3 || string(got[0]) != "alpha" || len(got[1]) != 0 || got[2][2] != 0x02 {
		t.Fatalf("got %v", got)
	}
}

func TestBoolArrayEmpty(t *testing.T) {
	var enc Encoder
	enc.WriteFieldBoolArray(1, nil)
	enc.WriteEnd()

	dec := NewDecoder(enc.Bytes())
	dec.NextField()
	if got := dec.ReadBoolArray(); len(got) != 0 {
		t.Fatalf("empty bool array should be 0, got %d", len(got))
	}
}

func TestBytesArrayEmpty(t *testing.T) {
	var enc Encoder
	enc.WriteFieldBytesArray(1, nil)
	enc.WriteEnd()

	dec := NewDecoder(enc.Bytes())
	dec.NextField()
	if got := dec.ReadBytesArray(); len(got) != 0 {
		t.Fatalf("empty bytes array should be 0, got %d", len(got))
	}
}

// --- Columnar encoding ---

func TestColumnarSingleRecord(t *testing.T) {
	var w ColumnarWriter
	w.SetCount(1)
	w.WriteColumnInt(1, []int64{42})
	w.WriteColumnString(2, []string{"alice"})
	w.WriteColumnBool(3, []bool{true})
	data := testutil.Bytes(t)(w.Bytes())

	t.Logf("single record columnar: %d bytes", len(data))

	r := NewColumnarReader(data)
	if r.Count() != 1 {
		t.Fatalf("count = %d", r.Count())
	}

	r.NextColumn()
	if r.FieldID() != 1 {
		t.Fatalf("field = %d", r.FieldID())
	}
	ids := r.ReadColumnInt()
	if len(ids) != 1 || ids[0] != 42 {
		t.Fatalf("ids = %v", ids)
	}

	r.NextColumn()
	names := r.ReadColumnString()
	if len(names) != 1 || names[0] != "alice" {
		t.Fatalf("names = %v", names)
	}

	r.NextColumn()
	bools := r.ReadColumnBool()
	if len(bools) != 1 || !bools[0] {
		t.Fatalf("bools = %v", bools)
	}

	if r.Err() != nil {
		t.Fatal(r.Err())
	}
}

func TestColumnarList(t *testing.T) {
	var w ColumnarWriter
	w.SetCount(3)
	w.WriteColumnInt(1, []int64{1, 2, 3})
	w.WriteColumnString(2, []string{"alice", "bob", "carol"})
	w.WriteColumnFloat(3, []float64{10.5, 20.5, 30.5})
	data := testutil.Bytes(t)(w.Bytes())

	t.Logf("3 records columnar: %d bytes", len(data))

	r := NewColumnarReader(data)
	if r.Count() != 3 {
		t.Fatalf("count = %d", r.Count())
	}

	r.NextColumn()
	ids := r.ReadColumnInt()
	if len(ids) != 3 || ids[2] != 3 {
		t.Fatalf("ids = %v", ids)
	}

	r.NextColumn()
	names := r.ReadColumnString()
	if len(names) != 3 || names[1] != "bob" {
		t.Fatalf("names = %v", names)
	}

	r.NextColumn()
	scores := r.ReadColumnFloat()
	if len(scores) != 3 || scores[0] != 10.5 {
		t.Fatalf("scores = %v", scores)
	}
}

func TestColumnarNullable(t *testing.T) {
	v1 := int64(10)
	v3 := int64(30)
	var w ColumnarWriter
	w.SetCount(3)
	w.WriteColumnIntPtr(1, []*int64{&v1, nil, &v3})
	data := testutil.Bytes(t)(w.Bytes())

	r := NewColumnarReader(data)
	r.NextColumn()
	vals := r.ReadColumnIntPtr()
	if len(vals) != 3 {
		t.Fatalf("len = %d", len(vals))
	}
	if vals[0] == nil || *vals[0] != 10 {
		t.Fatal("vals[0] should be 10")
	}
	if vals[1] != nil {
		t.Fatal("vals[1] should be nil")
	}
	if vals[2] == nil || *vals[2] != 30 {
		t.Fatal("vals[2] should be 30")
	}
}

func TestColumnarVsRow(t *testing.T) {
	// Compare sizes: 10 users with 3 fields each
	type user struct {
		id    int64
		name  string
		score float64
	}
	users := []user{
		{1, "alice", 10.5}, {2, "bob", 20.5}, {3, "carol", 30.5},
		{4, "dave", 40.5}, {5, "eve", 50.5}, {6, "frank", 60.5},
		{7, "grace", 70.5}, {8, "hank", 80.5}, {9, "ivy", 90.5},
		{10, "jack", 100.5},
	}

	// Row encoding
	var rowBuf []byte
	rowBuf = AppendVarint(rowBuf, uint64(len(users))) // count
	for _, u := range users {
		var enc Encoder
		enc.WriteFieldInt(1, u.id)
		enc.WriteFieldString(2, u.name)
		enc.WriteFieldFloat(3, u.score)
		enc.WriteEnd()
		rowBuf = append(rowBuf, enc.Bytes()...)
	}

	// Columnar encoding
	var col ColumnarWriter
	col.SetCount(len(users))
	ids := make([]int64, len(users))
	names := make([]string, len(users))
	scores := make([]float64, len(users))
	for i, u := range users {
		ids[i] = u.id
		names[i] = u.name
		scores[i] = u.score
	}
	col.WriteColumnInt(1, ids)
	col.WriteColumnString(2, names)
	col.WriteColumnFloat(3, scores)
	colBuf := testutil.Bytes(t)(col.Bytes())

	t.Logf("10 users row: %d bytes, columnar: %d bytes, saving: %d%%",
		len(rowBuf), len(colBuf), (len(rowBuf)-len(colBuf))*100/len(rowBuf))
}

func BenchmarkColumnarWrite10(b *testing.B) {
	ids := []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	names := []string{"alice", "bob", "carol", "dave", "eve", "frank", "grace", "hank", "ivy", "jack"}
	scores := []float64{10.5, 20.5, 30.5, 40.5, 50.5, 60.5, 70.5, 80.5, 90.5, 100.5}

	var w ColumnarWriter
	b.ReportAllocs()
	for b.Loop() {
		w.Reset()
		w.SetCount(10)
		w.WriteColumnInt(1, ids)
		w.WriteColumnString(2, names)
		w.WriteColumnFloat(3, scores)
		if _, err := w.Bytes(); err != nil {
			b.Fatal(err)
		}
	}
}

// --- Additional coverage tests ---

func TestAppendBytesAndReadBytes(t *testing.T) {
	cases := [][]byte{
		nil,
		{},
		{1, 2, 3},
		[]byte("hello world"),
	}
	for _, c := range cases {
		buf := AppendBytes(nil, c)
		got, n := ReadBytes(buf, 0)
		if n == 0 && len(c) > 0 {
			t.Fatalf("ReadBytes failed for %v", c)
		}
		if len(got) != len(c) {
			t.Fatalf("ReadBytes %v: got len %d", c, len(got))
		}
	}
}

func TestReadBytesShortBuf(t *testing.T) {
	// length says 100 but buf only has a few bytes
	buf := AppendVarint(nil, 100)
	buf = append(buf, 1, 2, 3)
	got, n := ReadBytes(buf, 0)
	if n != 0 || got != nil {
		t.Fatal("should fail on short buf")
	}
}

func TestReadBytesInvalidVarint(t *testing.T) {
	got, n := ReadBytes(nil, 0)
	if n != 0 || got != nil {
		t.Fatal("should fail on empty buf")
	}
}

func TestVarintOverflow(t *testing.T) {
	// Build a varint with >10 continuation bytes to trigger overflow
	buf := make([]byte, 12)
	for i := range buf {
		buf[i] = 0x80 // all continuation
	}
	_, n := ReadVarint(buf, 0)
	if n != -1 {
		t.Fatalf("expected overflow (n=-1), got n=%d", n)
	}
}

func TestReadSvarintOverflow(t *testing.T) {
	// Trigger overflow branch in ReadSvarint via varint overflow
	buf := make([]byte, 12)
	for i := range buf {
		buf[i] = 0x80
	}
	v, n := ReadSvarint(buf, 0)
	if n != 0 || v != 0 {
		t.Fatalf("expected (0,0) for overflow, got (%d,%d)", v, n)
	}
}

func TestReadBoolShort(t *testing.T) {
	_, n := ReadBool(nil, 0)
	if n != 0 {
		t.Fatal("should fail on nil buf")
	}
}

func TestEncoderWriteFieldBytes(t *testing.T) {
	var enc Encoder
	enc.WriteFieldBytes(1, []byte{0xDE, 0xAD, 0xBE, 0xEF})
	enc.WriteEnd()

	dec := NewDecoder(enc.Bytes())
	dec.NextField()
	if dec.FieldID() != 1 {
		t.Fatalf("field = %d", dec.FieldID())
	}
	got := dec.ReadBytes()
	if dec.Err() != nil {
		t.Fatal(dec.Err())
	}
	if len(got) != 4 || got[0] != 0xDE || got[3] != 0xEF {
		t.Fatalf("got %v", got)
	}
}

func TestEncoderWriteFieldFloatPtr(t *testing.T) {
	f := 3.14
	var enc Encoder
	enc.WriteFieldFloatPtr(1, &f)
	enc.WriteFieldFloatPtr(2, nil)
	enc.WriteEnd()

	dec := NewDecoder(enc.Bytes())
	var f1, f2 *float64
	for dec.NextField() {
		switch dec.FieldID() {
		case 1:
			f1 = dec.ReadFloatPtr()
		case 2:
			f2 = dec.ReadFloatPtr()
		}
	}
	if dec.Err() != nil {
		t.Fatal(dec.Err())
	}
	if f1 == nil || *f1 != 3.14 {
		t.Fatalf("f1 = %v", f1)
	}
	if f2 != nil {
		t.Fatalf("f2 should be nil, got %v", *f2)
	}
}

func TestEncoderWriteFieldBoolPtr(t *testing.T) {
	b := true
	var enc Encoder
	enc.WriteFieldBoolPtr(1, &b)
	enc.WriteFieldBoolPtr(2, nil)
	enc.WriteEnd()

	dec := NewDecoder(enc.Bytes())
	var b1, b2 *bool
	for dec.NextField() {
		switch dec.FieldID() {
		case 1:
			b1 = dec.ReadBoolPtr()
		case 2:
			b2 = dec.ReadBoolPtr()
		}
	}
	if dec.Err() != nil {
		t.Fatal(dec.Err())
	}
	if b1 == nil || !*b1 {
		t.Fatalf("b1 = %v", b1)
	}
	if b2 != nil {
		t.Fatalf("b2 should be nil, got %v", *b2)
	}
}

func TestDecoderReadBytesError(t *testing.T) {
	// Decoder at end of buffer trying to read bytes
	dec := NewDecoder([]byte{0x01}) // field 1
	dec.NextField()
	got := dec.ReadBytes()
	if got != nil {
		t.Fatal("should return nil on truncated data")
	}
	if dec.Err() == nil {
		t.Fatal("should set error")
	}
}

func TestDecoderReadIntError(t *testing.T) {
	dec := NewDecoder([]byte{0x01}) // field 1, no value
	dec.NextField()
	v := dec.ReadInt()
	if v != 0 || dec.Err() == nil {
		t.Fatal("should error on truncated int")
	}
}

func TestDecoderReadFloatError(t *testing.T) {
	dec := NewDecoder([]byte{0x01, 0x01, 0x02}) // field 1, short float
	dec.NextField()
	v := dec.ReadFloat()
	if v != 0 || dec.Err() == nil {
		t.Fatal("should error on truncated float")
	}
}

func TestDecoderReadStringError(t *testing.T) {
	// field 1 + varint length says 100 but no data
	buf := []byte{0x01}
	buf = AppendVarint(buf, 100)
	dec := NewDecoder(buf)
	dec.NextField()
	v := dec.ReadString()
	if v != "" || dec.Err() == nil {
		t.Fatal("should error on truncated string")
	}
}

func TestDecoderReadBoolError(t *testing.T) {
	dec := NewDecoder([]byte{0x01}) // field 1, no value
	dec.NextField()
	v := dec.ReadBool()
	if v != false || dec.Err() == nil {
		t.Fatal("should error on truncated bool")
	}
}

func TestDecoderSkipField(t *testing.T) {
	var enc Encoder
	enc.WriteFieldInt(1, 42)
	enc.WriteEnd()

	dec := NewDecoder(enc.Bytes())
	dec.NextField()
	dec.SkipField()
	if dec.Err() == nil {
		t.Fatal("SkipField should set error")
	}
}

func TestDecoderNextFieldOverflow(t *testing.T) {
	// Create a varint that overflows to trigger the n<0 branch
	buf := make([]byte, 12)
	for i := range buf {
		buf[i] = 0x80
	}
	dec := NewDecoder(buf)
	if dec.NextField() {
		t.Fatal("should not advance on overflow")
	}
	if dec.Err() == nil {
		t.Fatal("should set overflow error")
	}
}

func TestDecoderNextFieldTruncated(t *testing.T) {
	// Test the truncated varint error branch (n==0 but not at buf end)
	// Actually, for n==0 at buf end, that's already covered by empty test.
	// We need n==0 with data in buffer that's all continuation bytes but incomplete
	buf := []byte{0x80} // single continuation byte, incomplete varint
	dec := NewDecoder(buf)
	if dec.NextField() {
		t.Fatal("should not advance on truncated varint")
	}
	if dec.Err() == nil {
		t.Fatal("should set truncated error")
	}
}

func TestDecoderReadIntPtrNullableError(t *testing.T) {
	dec := NewDecoder([]byte{0x01})
	dec.NextField()
	// now off is past buffer, ReadIntPtr calls ReadNullable on empty
	v := dec.ReadIntPtr()
	if v != nil || dec.Err() == nil {
		t.Fatal("should error on truncated nullable")
	}
}

func TestDecoderReadFloatPtrNullableError(t *testing.T) {
	dec := NewDecoder([]byte{0x01})
	dec.NextField()
	v := dec.ReadFloatPtr()
	if v != nil || dec.Err() == nil {
		t.Fatal("should error on truncated nullable")
	}
}

func TestDecoderReadBoolPtrNullableError(t *testing.T) {
	dec := NewDecoder([]byte{0x01})
	dec.NextField()
	v := dec.ReadBoolPtr()
	if v != nil || dec.Err() == nil {
		t.Fatal("should error on truncated nullable")
	}
}

func TestDecoderReadStringPtrNullableError(t *testing.T) {
	dec := NewDecoder([]byte{0x01})
	dec.NextField()
	v := dec.ReadStringPtr()
	if v != nil || dec.Err() == nil {
		t.Fatal("should error on truncated nullable")
	}
}

func TestDecoderArrayHeaderError(t *testing.T) {
	dec := NewDecoder([]byte{0x01})
	dec.NextField()
	got := dec.ReadIntArray()
	if got != nil || dec.Err() == nil {
		t.Fatal("should error on truncated array header")
	}
}

func TestDecoderStringArrayHeaderError(t *testing.T) {
	dec := NewDecoder([]byte{0x01})
	dec.NextField()
	got := dec.ReadStringArray()
	if got != nil || dec.Err() == nil {
		t.Fatal("should error")
	}
}

func TestDecoderFloatArrayHeaderError(t *testing.T) {
	dec := NewDecoder([]byte{0x01})
	dec.NextField()
	got := dec.ReadFloatArray()
	if got != nil || dec.Err() == nil {
		t.Fatal("should error")
	}
}

func TestDecoderBoolArrayHeaderError(t *testing.T) {
	dec := NewDecoder([]byte{0x01})
	dec.NextField()
	if got := dec.ReadBoolArray(); got != nil || dec.Err() == nil {
		t.Fatal("should error on truncated bool array header")
	}
}

func TestDecoderBytesArrayHeaderError(t *testing.T) {
	dec := NewDecoder([]byte{0x01})
	dec.NextField()
	if got := dec.ReadBytesArray(); got != nil || dec.Err() == nil {
		t.Fatal("should error on truncated bytes array header")
	}
}

func TestDecoderBoolArrayItemError(t *testing.T) {
	buf := []byte{0x01}
	buf = AppendVarint(buf, 5) // 5 items, no data
	dec := NewDecoder(buf)
	dec.NextField()
	if got := dec.ReadBoolArray(); got != nil || dec.Err() == nil {
		t.Fatal("should error on truncated bool array items")
	}
}

func TestDecoderBytesArrayItemError(t *testing.T) {
	buf := []byte{0x01}
	buf = AppendVarint(buf, 5) // 5 items, no data
	dec := NewDecoder(buf)
	dec.NextField()
	if got := dec.ReadBytesArray(); got != nil || dec.Err() == nil {
		t.Fatal("should error on truncated bytes array items")
	}
}

func TestDecoderBoolArraySizeLimit(t *testing.T) {
	buf := []byte{0x01}
	buf = AppendVarint(buf, uint64(MaxArrayElements+1))
	dec := NewDecoder(buf)
	dec.NextField()
	if got := dec.ReadBoolArray(); got != nil || dec.Err() == nil {
		t.Fatal("should error when bool array exceeds size limit")
	}
}

func TestDecoderBytesArraySizeLimit(t *testing.T) {
	buf := []byte{0x01}
	buf = AppendVarint(buf, uint64(MaxArrayElements+1))
	dec := NewDecoder(buf)
	dec.NextField()
	if got := dec.ReadBytesArray(); got != nil || dec.Err() == nil {
		t.Fatal("should error when bytes array exceeds size limit")
	}
}

func TestDecoderIntArrayItemError(t *testing.T) {
	// array header says 5 items, but no item data
	buf := []byte{0x01} // field 1
	buf = AppendVarint(buf, 5)
	dec := NewDecoder(buf)
	dec.NextField()
	got := dec.ReadIntArray()
	if got != nil || dec.Err() == nil {
		t.Fatal("should error on truncated array items")
	}
}

func TestDecoderStringArrayItemError(t *testing.T) {
	buf := []byte{0x01}
	buf = AppendVarint(buf, 5) // 5 items, no data
	dec := NewDecoder(buf)
	dec.NextField()
	got := dec.ReadStringArray()
	if got != nil || dec.Err() == nil {
		t.Fatal("should error on truncated string array items")
	}
}

func TestDecoderFloatArrayItemError(t *testing.T) {
	buf := []byte{0x01}
	buf = AppendVarint(buf, 5) // 5 items, no data
	dec := NewDecoder(buf)
	dec.NextField()
	got := dec.ReadFloatArray()
	if got != nil || dec.Err() == nil {
		t.Fatal("should error on truncated float array items")
	}
}

func TestDecoderNextFieldWithExistingError(t *testing.T) {
	dec := NewDecoder([]byte{0x01, 0x00})
	dec.NextField()
	dec.SkipField() // sets error
	// NextField should return false when err is set
	if dec.NextField() {
		t.Fatal("should not advance when error is set")
	}
}

// --- ColumnarWriter Reset ---

func TestColumnarWriterReset(t *testing.T) {
	var w ColumnarWriter
	w.SetCount(2)
	w.WriteColumnInt(1, []int64{10, 20})
	_ = testutil.Bytes(t)(w.Bytes())

	w.Reset()
	w.SetCount(1)
	w.WriteColumnInt(1, []int64{42})
	data := testutil.Bytes(t)(w.Bytes())

	r := NewColumnarReader(data)
	if r.Count() != 1 {
		t.Fatalf("count = %d after reset, want 1", r.Count())
	}
	r.NextColumn()
	vals := r.ReadColumnInt()
	if len(vals) != 1 || vals[0] != 42 {
		t.Fatalf("got %v", vals)
	}
}

// --- Columnar nullable ptr columns ---

func TestColumnarFloatPtrWrite(t *testing.T) {
	f1 := 1.5
	f3 := 3.5
	var w ColumnarWriter
	w.SetCount(3)
	w.WriteColumnFloatPtr(1, []*float64{&f1, nil, &f3})
	data := testutil.Bytes(t)(w.Bytes())

	// Verify we can read the data (reader for FloatPtr doesn't exist, verify no panic)
	r := NewColumnarReader(data)
	if r.Count() != 3 {
		t.Fatalf("count = %d", r.Count())
	}
	if r.Err() != nil {
		t.Fatal(r.Err())
	}
}

func TestColumnarStringPtr(t *testing.T) {
	s1 := "hello"
	s3 := "world"
	var w ColumnarWriter
	w.SetCount(3)
	w.WriteColumnStringPtr(1, []*string{&s1, nil, &s3})
	data := testutil.Bytes(t)(w.Bytes())

	r := NewColumnarReader(data)
	r.NextColumn()
	vals := r.ReadColumnStringPtr()
	if len(vals) != 3 {
		t.Fatalf("len = %d", len(vals))
	}
	if vals[0] == nil || *vals[0] != "hello" {
		t.Fatal("vals[0]")
	}
	if vals[1] != nil {
		t.Fatal("vals[1] should be nil")
	}
	if vals[2] == nil || *vals[2] != "world" {
		t.Fatal("vals[2]")
	}
}

func TestColumnarBoolPtrWrite(t *testing.T) {
	b1 := true
	b3 := false
	var w ColumnarWriter
	w.SetCount(3)
	w.WriteColumnBoolPtr(1, []*bool{&b1, nil, &b3})
	data := testutil.Bytes(t)(w.Bytes())

	// Verify write produces data without error
	r := NewColumnarReader(data)
	if r.Count() != 3 {
		t.Fatalf("count = %d", r.Count())
	}
	if r.Err() != nil {
		t.Fatal(r.Err())
	}
}

// --- ColumnarReader error branches ---

func TestColumnarReaderInvalidHeader(t *testing.T) {
	r := NewColumnarReader(nil)
	if r.Err() == nil {
		t.Fatal("should error on nil data")
	}
}

func TestColumnarReaderIntTruncated(t *testing.T) {
	var w ColumnarWriter
	w.SetCount(1)
	w.WriteColumnInt(1, []int64{1}) // only 1 value, but count=3
	data := testutil.Bytes(t)(w.Bytes())
	data[0] = 3 // Corrupt the valid header; the writer itself now rejects this count.

	r := NewColumnarReader(data)
	r.NextColumn()
	vals := r.ReadColumnInt()
	if vals != nil || r.Err() == nil {
		t.Fatal("should error on truncated column")
	}
}

func TestColumnarReaderFloatTruncated(t *testing.T) {
	var w ColumnarWriter
	w.SetCount(1)
	w.WriteColumnFloat(1, []float64{1.0}) // only 1, count=3
	data := testutil.Bytes(t)(w.Bytes())
	data[0] = 3 // Corrupt the valid header; the writer itself now rejects this count.

	r := NewColumnarReader(data)
	r.NextColumn()
	vals := r.ReadColumnFloat()
	if vals != nil || r.Err() == nil {
		t.Fatal("should error")
	}
}

func TestColumnarReaderStringTruncated(t *testing.T) {
	var w ColumnarWriter
	w.SetCount(1)
	w.WriteColumnString(1, []string{"a"}) // only 1, count=3
	data := testutil.Bytes(t)(w.Bytes())
	data[0] = 3 // Corrupt the valid header; the writer itself now rejects this count.

	r := NewColumnarReader(data)
	r.NextColumn()
	vals := r.ReadColumnString()
	if vals != nil || r.Err() == nil {
		t.Fatal("should error")
	}
}

func TestColumnarReaderBoolTruncated(t *testing.T) {
	var w ColumnarWriter
	w.SetCount(1)
	w.WriteColumnBool(1, []bool{true}) // only 1, count=3
	data := testutil.Bytes(t)(w.Bytes())
	data[0] = 3 // Corrupt the valid header; the writer itself now rejects this count.

	r := NewColumnarReader(data)
	r.NextColumn()
	vals := r.ReadColumnBool()
	if vals != nil || r.Err() == nil {
		t.Fatal("should error")
	}
}

func TestColumnarReaderIntPtrTruncatedNullable(t *testing.T) {
	// count=3 but only 1 value worth of data
	v := int64(1)
	var w ColumnarWriter
	w.SetCount(1)
	w.WriteColumnIntPtr(1, []*int64{&v}) // only 1, count=3
	data := testutil.Bytes(t)(w.Bytes())
	data[0] = 3 // Corrupt the valid header; the writer itself now rejects this count.

	r := NewColumnarReader(data)
	r.NextColumn()
	vals := r.ReadColumnIntPtr()
	if vals != nil || r.Err() == nil {
		t.Fatal("should error")
	}
}

func TestColumnarReaderStringPtrTruncated(t *testing.T) {
	s := "a"
	var w ColumnarWriter
	w.SetCount(1)
	w.WriteColumnStringPtr(1, []*string{&s}) // only 1, count=3
	data := testutil.Bytes(t)(w.Bytes())
	data[0] = 3 // Corrupt the valid header; the writer itself now rejects this count.

	r := NewColumnarReader(data)
	r.NextColumn()
	vals := r.ReadColumnStringPtr()
	if vals != nil || r.Err() == nil {
		t.Fatal("should error")
	}
}

func TestColumnarReaderNextColumnWithError(t *testing.T) {
	r := NewColumnarReader(nil)
	// error already set
	if r.NextColumn() {
		t.Fatal("should not advance with error")
	}
}

// --- UUID (16-byte fixed) ---

var (
	uuidA = [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	uuidB = [16]byte{0xff, 0xee, 0xdd, 0xcc, 0xbb, 0xaa, 9, 8, 7, 6, 5, 4, 3, 2, 1, 0}
)

func TestUUIDFieldRoundTrip(t *testing.T) {
	var enc Encoder
	enc.WriteFieldUUID(1, uuidA)
	enc.WriteEnd()

	dec := NewDecoder(enc.Bytes())
	dec.NextField()
	if got := dec.ReadUUID(); got != uuidA {
		t.Fatalf("got %v want %v", got, uuidA)
	}
	if dec.Err() != nil {
		t.Fatal(dec.Err())
	}
}

func TestUUIDPtrRoundTrip(t *testing.T) {
	var enc Encoder
	enc.WriteFieldUUIDPtr(1, &uuidA)
	enc.WriteFieldUUIDPtr(2, nil)
	enc.WriteEnd()

	dec := NewDecoder(enc.Bytes())
	dec.NextField()
	if got := dec.ReadUUIDPtr(); got == nil || *got != uuidA {
		t.Fatalf("field 1 should be uuidA, got %v", got)
	}
	dec.NextField()
	if got := dec.ReadUUIDPtr(); got != nil {
		t.Fatalf("field 2 should be nil, got %v", got)
	}
	if dec.Err() != nil {
		t.Fatal(dec.Err())
	}
}

func TestUUIDArrayRoundTrip(t *testing.T) {
	var enc Encoder
	enc.WriteFieldUUIDArray(1, [][16]byte{uuidA, uuidB})
	enc.WriteEnd()

	dec := NewDecoder(enc.Bytes())
	dec.NextField()
	got := dec.ReadUUIDArray()
	if dec.Err() != nil {
		t.Fatal(dec.Err())
	}
	if len(got) != 2 || got[0] != uuidA || got[1] != uuidB {
		t.Fatalf("got %v", got)
	}
}

func TestUUIDArrayEmpty(t *testing.T) {
	var enc Encoder
	enc.WriteFieldUUIDArray(1, nil)
	enc.WriteEnd()

	dec := NewDecoder(enc.Bytes())
	dec.NextField()
	if got := dec.ReadUUIDArray(); len(got) != 0 {
		t.Fatalf("empty uuid array should be 0, got %d", len(got))
	}
}

func TestWireReadUUIDTruncated(t *testing.T) {
	if _, n := ReadUUID([]byte{1, 2, 3}, 0); n != 0 {
		t.Fatal("short buffer should return 0")
	}
	if _, n := ReadUUID(uuidA[:], -1); n != 0 {
		t.Fatal("negative offset should return 0")
	}
}

func TestDecoderReadUUIDTruncated(t *testing.T) {
	raw := AppendVarint(nil, 1) // fieldID only, no value
	dec := NewDecoder(raw)
	dec.NextField()
	dec.ReadUUID()
	if dec.Err() == nil {
		t.Fatal("should error on truncated uuid")
	}
}

func TestDecoderReadUUIDPtrErrors(t *testing.T) {
	// nullable flag truncated
	raw := AppendVarint(nil, 1)
	dec := NewDecoder(raw)
	dec.NextField()
	if dec.ReadUUIDPtr(); dec.Err() == nil {
		t.Fatal("should error on truncated nullable flag")
	}

	// present but value truncated
	raw2 := AppendVarint(nil, 1)
	raw2 = AppendPresent(raw2)
	dec2 := NewDecoder(raw2)
	dec2.NextField()
	if dec2.ReadUUIDPtr(); dec2.Err() == nil {
		t.Fatal("should error on truncated uuid value")
	}
}

func TestDecoderUUIDArrayErrors(t *testing.T) {
	// header error
	raw := AppendVarint(nil, 1)
	dec := NewDecoder(raw)
	dec.NextField()
	if dec.ReadUUIDArray(); dec.Err() == nil {
		t.Fatal("should error on missing array header")
	}

	// size limit
	raw2 := AppendVarint(nil, 1)
	raw2 = AppendVarint(raw2, uint64(MaxArrayElements+1))
	dec2 := NewDecoder(raw2)
	dec2.NextField()
	if dec2.ReadUUIDArray(); dec2.Err() == nil {
		t.Fatal("should error on array size limit")
	}

	// item truncated: count=2, only 1 uuid present
	raw3 := AppendVarint(nil, 1)
	raw3 = AppendVarint(raw3, uint64(2))
	raw3 = AppendUUID(raw3, uuidA)
	dec3 := NewDecoder(raw3)
	dec3.NextField()
	if dec3.ReadUUIDArray(); dec3.Err() == nil {
		t.Fatal("should error on truncated array item")
	}
}

// --- Columnar UUID / Bytes columns ---

func TestColumnarUUID(t *testing.T) {
	var w ColumnarWriter
	w.SetCount(2)
	w.WriteColumnUUID(1, [][16]byte{uuidA, uuidB})
	data := testutil.Bytes(t)(w.Bytes())

	r := NewColumnarReader(data)
	r.NextColumn()
	got := r.ReadColumnUUID()
	if r.Err() != nil {
		t.Fatal(r.Err())
	}
	if len(got) != 2 || got[0] != uuidA || got[1] != uuidB {
		t.Fatalf("got %v", got)
	}
}

func TestColumnarUUIDPtr(t *testing.T) {
	var w ColumnarWriter
	w.SetCount(3)
	w.WriteColumnUUIDPtr(1, []*[16]byte{&uuidA, nil, &uuidB})
	data := testutil.Bytes(t)(w.Bytes())

	r := NewColumnarReader(data)
	r.NextColumn()
	got := r.ReadColumnUUIDPtr()
	if r.Err() != nil {
		t.Fatal(r.Err())
	}
	if len(got) != 3 || got[0] == nil || *got[0] != uuidA || got[1] != nil || got[2] == nil || *got[2] != uuidB {
		t.Fatalf("got %v", got)
	}
}

func TestColumnarBytes(t *testing.T) {
	var w ColumnarWriter
	w.SetCount(3)
	w.WriteColumnBytes(1, [][]byte{[]byte("a"), {}, []byte("\x00\x01")})
	data := testutil.Bytes(t)(w.Bytes())

	r := NewColumnarReader(data)
	r.NextColumn()
	got := r.ReadColumnBytes()
	if r.Err() != nil {
		t.Fatal(r.Err())
	}
	if len(got) != 3 || string(got[0]) != "a" || len(got[1]) != 0 || got[2][1] != 0x01 {
		t.Fatalf("got %v", got)
	}
}

func TestColumnarBytesPtr(t *testing.T) {
	blob := []byte("payload")
	var w ColumnarWriter
	w.SetCount(2)
	w.WriteColumnBytesPtr(1, []*[]byte{&blob, nil})
	data := testutil.Bytes(t)(w.Bytes())

	r := NewColumnarReader(data)
	r.NextColumn()
	got := r.ReadColumnBytesPtr()
	if r.Err() != nil {
		t.Fatal(r.Err())
	}
	if len(got) != 2 || got[0] == nil || string(*got[0]) != "payload" || got[1] != nil {
		t.Fatalf("got %v", got)
	}
}

func TestColumnarNullableByteSlices(t *testing.T) {
	values := [][]byte{nil, {}, {0, 255}}
	var writer ColumnarWriter
	writer.SetCount(len(values))
	writer.WriteColumnBytesNullable(1, values)
	want := []byte{3, 0, 1, 0, 1, 0, 1, 2, 0, 255, 0}
	if got := testutil.Bytes(t)(writer.Bytes()); !bytes.Equal(got, want) {
		t.Fatalf("wire=%x want=%x", got, want)
	}
	reader := NewColumnarReader(want)
	if !reader.NextColumn() || reader.FieldID() != 1 {
		t.Fatal("missing byte column")
	}
	decoded := reader.ReadColumnBytesPtr()
	if reader.Err() != nil || decoded[0] != nil || decoded[1] == nil || len(*decoded[1]) != 0 || !bytes.Equal(*decoded[2], values[2]) {
		t.Fatalf("nullable byte slices=%v error=%v", decoded, reader.Err())
	}
	if reader.NextColumn() || reader.Err() != nil {
		t.Fatalf("column terminator=%v", reader.Err())
	}
	writer.Reset()
	writer.SetCount(0)
	writer.WriteColumnBytesNullable(2, nil)
	if got := testutil.Bytes(t)(writer.Bytes()); !bytes.Equal(got, []byte{0, 0, 0}) {
		t.Fatalf("empty column=%x", got)
	}
}

func TestColumnarSkipUUIDBytes(t *testing.T) {
	u := uuidB
	blob := []byte("x")
	var w ColumnarWriter
	w.SetCount(1)
	w.WriteColumnUUID(1, [][16]byte{uuidA})
	w.WriteColumnUUIDPtr(2, []*[16]byte{&u})
	w.WriteColumnBytesPtr(3, []*[]byte{&blob})
	w.WriteColumnInt(4, []int64{99})
	data := testutil.Bytes(t)(w.Bytes())

	r := NewColumnarReader(data)
	r.NextColumn()
	r.SkipColumnUUID()
	r.NextColumn()
	r.SkipColumnUUIDPtr()
	r.NextColumn()
	r.SkipColumnBytesPtr()
	r.NextColumn()
	vals := r.ReadColumnInt()
	if r.Err() != nil {
		t.Fatal(r.Err())
	}
	if len(vals) != 1 || vals[0] != 99 {
		t.Fatalf("after skips, int col = %v", vals)
	}
}

func TestColumnarUUIDTruncated(t *testing.T) {
	var w ColumnarWriter
	w.SetCount(1)
	w.WriteColumnUUID(1, [][16]byte{uuidA}) // only 1, count=3
	data := testutil.Bytes(t)(w.Bytes())
	data[0] = 3 // Corrupt the valid header; the writer itself now rejects this count.

	r := NewColumnarReader(data)
	r.NextColumn()
	if r.ReadColumnUUID(); r.Err() == nil {
		t.Fatal("should error on truncated uuid column")
	}
}

func TestColumnarUUIDPtrTruncated(t *testing.T) {
	var w ColumnarWriter
	w.SetCount(1)
	w.WriteColumnUUIDPtr(1, []*[16]byte{&uuidA}) // only 1, count=3
	data := testutil.Bytes(t)(w.Bytes())
	data[0] = 3 // Corrupt the valid header; the writer itself now rejects this count.

	r := NewColumnarReader(data)
	r.NextColumn()
	if r.ReadColumnUUIDPtr(); r.Err() == nil {
		t.Fatal("should error on truncated uuid ptr column")
	}
}

func TestColumnarBytesPtrTruncated(t *testing.T) {
	blob := []byte("x")
	var w ColumnarWriter
	w.SetCount(1)
	w.WriteColumnBytesPtr(1, []*[]byte{&blob}) // only 1, count=3
	data := testutil.Bytes(t)(w.Bytes())
	data[0] = 3 // Corrupt the valid header; the writer itself now rejects this count.

	r := NewColumnarReader(data)
	r.NextColumn()
	if r.ReadColumnBytesPtr(); r.Err() == nil {
		t.Fatal("should error on truncated bytes ptr column")
	}
}

func TestColumnarSkipUUIDTruncated(t *testing.T) {
	var w ColumnarWriter
	w.SetCount(1)
	w.WriteColumnUUID(1, [][16]byte{uuidA}) // only 1, count=3
	data := testutil.Bytes(t)(w.Bytes())
	data[0] = 3 // Corrupt the valid header; the writer itself now rejects this count.

	r := NewColumnarReader(data)
	r.NextColumn()
	r.SkipColumnUUID()
	if r.Err() == nil {
		t.Fatal("skip should error on truncated uuid column")
	}
}

func TestColumnarSkipUUIDPtrTruncated(t *testing.T) {
	var w ColumnarWriter
	w.SetCount(1)
	w.WriteColumnUUIDPtr(1, []*[16]byte{&uuidA}) // only 1, count=3
	data := testutil.Bytes(t)(w.Bytes())
	data[0] = 3 // Corrupt the valid header; the writer itself now rejects this count.

	r := NewColumnarReader(data)
	r.NextColumn()
	r.SkipColumnUUIDPtr()
	if r.Err() == nil {
		t.Fatal("skip should error on truncated uuid ptr column")
	}
}

func TestColumnarSkipBytesPtrTruncated(t *testing.T) {
	blob := []byte("x")
	var w ColumnarWriter
	w.SetCount(1)
	w.WriteColumnBytesPtr(1, []*[]byte{&blob}) // only 1, count=3
	data := testutil.Bytes(t)(w.Bytes())
	data[0] = 3 // Corrupt the valid header; the writer itself now rejects this count.

	r := NewColumnarReader(data)
	r.NextColumn()
	r.SkipColumnBytesPtr()
	if r.Err() == nil {
		t.Fatal("skip should error on truncated bytes ptr column")
	}
}

// colHdr builds a columnar header for 1 record, 1 column (fieldID 1),
// positioned exactly at the start of the column data — for truncation tests.
func colHdr() []byte {
	b := AppendVarint(nil, 1) // count = 1
	b = AppendVarint(b, 0)    // arenaSize = 0
	b = AppendVarint(b, 1)    // fieldID = 1
	return b
}

func TestColumnarBytesPtrErrors(t *testing.T) {
	// nullable flag truncated (buffer ends at column start)
	r := NewColumnarReader(colHdr())
	r.NextColumn()
	if r.ReadColumnBytesPtr(); r.Err() == nil {
		t.Fatal("should error on truncated nullable flag")
	}
	// present marker but value truncated
	r2 := NewColumnarReader(append(colHdr(), 0x01))
	r2.NextColumn()
	if r2.ReadColumnBytesPtr(); r2.Err() == nil {
		t.Fatal("should error on truncated bytes value")
	}
}

func TestColumnarUUIDPtrErrors(t *testing.T) {
	r := NewColumnarReader(colHdr())
	r.NextColumn()
	if r.ReadColumnUUIDPtr(); r.Err() == nil {
		t.Fatal("should error on truncated nullable flag")
	}
	r2 := NewColumnarReader(append(colHdr(), 0x01))
	r2.NextColumn()
	if r2.ReadColumnUUIDPtr(); r2.Err() == nil {
		t.Fatal("should error on truncated uuid value")
	}
}

func TestColumnarSkipBytesPtrErrors(t *testing.T) {
	r := NewColumnarReader(colHdr())
	r.NextColumn()
	if r.SkipColumnBytesPtr(); r.Err() == nil {
		t.Fatal("skip should error on truncated nullable flag")
	}
	r2 := NewColumnarReader(append(colHdr(), 0x01))
	r2.NextColumn()
	if r2.SkipColumnBytesPtr(); r2.Err() == nil {
		t.Fatal("skip should error on truncated bytes value")
	}
}

func TestColumnarSkipUUIDPtrErrors(t *testing.T) {
	r := NewColumnarReader(colHdr())
	r.NextColumn()
	if r.SkipColumnUUIDPtr(); r.Err() == nil {
		t.Fatal("skip should error on truncated nullable flag")
	}
	r2 := NewColumnarReader(append(colHdr(), 0x01))
	r2.NextColumn()
	if r2.SkipColumnUUIDPtr(); r2.Err() == nil {
		t.Fatal("skip should error on truncated uuid value")
	}
}

// --- FieldMask edge cases ---

func TestFieldMaskSetInvalid(t *testing.T) {
	mask, err := FieldMaskSet(nil, 0)
	if err == nil || mask != nil {
		t.Error("fieldID 0 should not set anything")
	}
	mask, err = FieldMaskSet(nil, -1)
	if err == nil || mask != nil {
		t.Error("negative fieldID should not set anything")
	}
}

func TestFieldMaskHasInvalid(t *testing.T) {
	mask := testutil.Bytes(t)(FieldMaskSet(nil, 1))
	if FieldMaskHas(mask, 0) {
		t.Error("fieldID 0 should not match")
	}
	if FieldMaskHas(mask, -1) {
		t.Error("negative fieldID should not match")
	}
}

func TestFieldMaskHasBeyondLen(t *testing.T) {
	mask := testutil.Bytes(t)(FieldMaskSet(nil, 1)) // 1 byte
	if FieldMaskHas(mask, 100) {
		t.Error("field beyond mask length should not match")
	}
}

func TestFieldMaskAllZero(t *testing.T) {
	mask, err := FieldMaskAll(0)
	if err == nil || mask != nil {
		t.Error("FieldMaskAll(0) should return nil")
	}
	mask, err = FieldMaskAll(-1)
	if err == nil || mask != nil {
		t.Error("FieldMaskAll(-1) should return nil")
	}
}

// --- Columnar: NextColumn with id==0 (end marker) ---

func TestColumnarReaderNextColumnEndMarker(t *testing.T) {
	// Build minimal columnar: count=1, arenaSize=0, then field ID=0 (end marker)
	var buf []byte
	buf = AppendVarint(buf, 1) // count=1
	buf = AppendVarint(buf, 0) // arena size=0
	buf = AppendVarint(buf, 0) // field ID=0 → end
	r := NewColumnarReader(buf)
	if r.NextColumn() {
		t.Fatal("field ID 0 should signal end of columns")
	}
}

// --- Columnar: ReadColumnIntPtr truncated value after present ---

func TestColumnarReaderIntPtrTruncatedValue(t *testing.T) {
	// count=1, write present marker (0x01) but no int value after
	var buf []byte
	buf = AppendVarint(buf, 1) // count=1
	buf = AppendVarint(buf, 0) // arena size=0
	buf = AppendVarint(buf, 1) // field ID=1
	buf = AppendPresent(buf)   // present marker
	// No int value follows → truncated

	r := NewColumnarReader(buf)
	r.NextColumn()
	vals := r.ReadColumnIntPtr()
	if vals != nil {
		t.Fatal("should return nil on truncated int value")
	}
	if r.Err() == nil {
		t.Fatal("should set error on truncated int value")
	}
}

// --- Columnar: ReadColumnStringPtr truncated value after present ---

func TestColumnarReaderStringPtrTruncatedValue(t *testing.T) {
	// count=1, write present marker but string length says 100, no data
	var buf []byte
	buf = AppendVarint(buf, 1) // count=1
	buf = AppendVarint(buf, 0) // arena size=0
	buf = AppendVarint(buf, 1) // field ID=1
	buf = AppendPresent(buf)   // present marker
	// String length says 100 but no data
	buf = AppendVarint(buf, 100)

	r := NewColumnarReader(buf)
	r.NextColumn()
	vals := r.ReadColumnStringPtr()
	if vals != nil {
		t.Fatal("should return nil on truncated string value")
	}
	if r.Err() == nil {
		t.Fatal("should set error on truncated string value")
	}
}

func BenchmarkRowWrite10(b *testing.B) {
	type user struct {
		id    int64
		name  string
		score float64
	}
	users := []user{
		{1, "alice", 10.5}, {2, "bob", 20.5}, {3, "carol", 30.5},
		{4, "dave", 40.5}, {5, "eve", 50.5}, {6, "frank", 60.5},
		{7, "grace", 70.5}, {8, "hank", 80.5}, {9, "ivy", 90.5},
		{10, "jack", 100.5},
	}
	b.ReportAllocs()
	for b.Loop() {
		var buf []byte
		buf = AppendVarint(buf, uint64(len(users)))
		for _, u := range users {
			var enc Encoder
			enc.WriteFieldInt(1, u.id)
			enc.WriteFieldString(2, u.name)
			enc.WriteFieldFloat(3, u.score)
			enc.WriteEnd()
			buf = append(buf, enc.Bytes()...)
		}
	}
}

func TestColumnarNullableFloat(t *testing.T) {
	v1 := 1.5
	v3 := 3.14
	var w ColumnarWriter
	w.SetCount(3)
	w.WriteColumnFloatPtr(1, []*float64{&v1, nil, &v3})
	data := testutil.Bytes(t)(w.Bytes())

	r := NewColumnarReader(data)
	r.NextColumn()
	vals := r.ReadColumnFloatPtr()
	if len(vals) != 3 {
		t.Fatalf("len = %d", len(vals))
	}
	if vals[0] == nil || *vals[0] != 1.5 {
		t.Fatalf("vals[0] = %v, want 1.5", vals[0])
	}
	if vals[1] != nil {
		t.Fatal("vals[1] should be nil")
	}
	if vals[2] == nil || *vals[2] != 3.14 {
		t.Fatalf("vals[2] = %v, want 3.14", vals[2])
	}
}

func TestColumnarNullableBool(t *testing.T) {
	tr := true
	fa := false
	var w ColumnarWriter
	w.SetCount(3)
	w.WriteColumnBoolPtr(1, []*bool{&tr, nil, &fa})
	data := testutil.Bytes(t)(w.Bytes())

	r := NewColumnarReader(data)
	r.NextColumn()
	vals := r.ReadColumnBoolPtr()
	if len(vals) != 3 {
		t.Fatalf("len = %d", len(vals))
	}
	if vals[0] == nil || !*vals[0] {
		t.Fatal("vals[0] should be true")
	}
	if vals[1] != nil {
		t.Fatal("vals[1] should be nil")
	}
	if vals[2] == nil || *vals[2] {
		t.Fatal("vals[2] should be false")
	}
}

func TestDecoderReadBytesPtr(t *testing.T) {
	// Present bytes
	var enc Encoder
	enc.WriteFieldBytes(1, []byte{0xCA, 0xFE})
	enc.WriteEnd()
	data := enc.Bytes()

	dec := NewDecoder(data)
	if !dec.NextField() || dec.FieldID() != 1 {
		t.Fatal("expected field 1")
	}
	got := dec.ReadBytes()
	if len(got) != 2 || got[0] != 0xCA || got[1] != 0xFE {
		t.Fatalf("got = %x", got)
	}
}

func TestDecoderReadBytesValuePtr(t *testing.T) {
	var enc Encoder
	enc.WritePresent()
	enc.WriteBytes([]byte{})
	dec := NewDecoder(enc.Bytes())
	value := dec.ReadBytesValuePtr()
	if value == nil || len(*value) != 0 || dec.Err() != nil {
		t.Fatalf("empty present bytes = %v, err=%v", value, dec.Err())
	}

	dec = NewDecoder([]byte{0})
	if value := dec.ReadBytesValuePtr(); value != nil || dec.Err() != nil {
		t.Fatalf("null bytes = %v, err=%v", value, dec.Err())
	}

	dec = NewDecoder(nil)
	if value := dec.ReadBytesValuePtr(); value != nil || dec.Err() == nil {
		t.Fatalf("truncated bytes = %v, err=%v", value, dec.Err())
	}
}

func TestDecoderReadBytesPtrNullable(t *testing.T) {
	// Nullable bytes: present
	buf := AppendVarint(nil, 1) // field ID
	buf = AppendVarint(buf, 1)  // present marker
	buf = AppendBytes(buf, []byte{0xDE, 0xAD})
	buf = append(buf, 0x00) // end

	dec := NewDecoder(buf)
	if !dec.NextField() || dec.FieldID() != 1 {
		t.Fatal("expected field 1")
	}
	got := dec.ReadBytesPtr()
	if got == nil || len(got) != 2 || got[0] != 0xDE {
		t.Fatalf("got = %v", got)
	}

	// Nullable bytes: null
	buf2 := AppendVarint(nil, 1) // field ID
	buf2 = AppendVarint(buf2, 0) // null marker
	buf2 = append(buf2, 0x00)    // end

	dec2 := NewDecoder(buf2)
	if !dec2.NextField() || dec2.FieldID() != 1 {
		t.Fatal("expected field 1")
	}
	got2 := dec2.ReadBytesPtr()
	if got2 != nil {
		t.Fatalf("expected nil, got %v", got2)
	}
}

func TestDecoderNullableBytesRejectMalformedInput(t *testing.T) {
	for _, data := range [][]byte{nil, {2}, {255}, {1}, {1, 2, 42}} {
		dec := NewDecoder(data)
		if value := dec.ReadBytesPtr(); value != nil || dec.Err() == nil {
			t.Fatalf("ReadBytesPtr(%x) = %x, err=%v", data, value, dec.Err())
		}
		if dec.Finish() == nil || dec.NextField() {
			t.Fatalf("malformed nullable bytes continued decoding: %x", data)
		}
		dec = NewDecoder(data)
		if value := dec.ReadBytesValuePtr(); value != nil || dec.Err() == nil {
			t.Fatalf("ReadBytesValuePtr(%x) = %v, err=%v", data, value, dec.Err())
		}
	}
}

func TestDecoderSkipFixed16Boundaries(t *testing.T) {
	for length := 0; length <= 16; length++ {
		data := append([]byte{0}, make([]byte, length)...)
		dec := NewDecoder(data)
		dec.ReadInt()
		dec.SkipFixed16()
		if length < 16 {
			if dec.Err() == nil || dec.Offset() != 1 || dec.Finish() == nil || dec.NextField() {
				t.Fatalf("truncated fixed16 advanced or succeeded: length=%d offset=%d err=%v", length, dec.Offset(), dec.Err())
			}
		} else if dec.Offset() != 17 || dec.Finish() != nil {
			t.Fatalf("complete fixed16 failed: offset=%d err=%v", dec.Offset(), dec.Err())
		}
	}
	for _, offset := range []int{-1, 17, math.MaxInt} {
		dec := NewDecoder(make([]byte, 16))
		dec.off = offset
		dec.SkipFixed16()
		if dec.Err() == nil || dec.Offset() != offset {
			t.Fatalf("invalid offset %d accepted or changed", offset)
		}
	}
}

func TestColumnarFloatPtrTruncated(t *testing.T) {
	// Write header but truncate the float data
	buf := AppendVarint(nil, 2) // count=2
	buf = AppendVarint(buf, 1)  // fieldID=1
	buf = AppendVarint(buf, 1)  // present marker
	// Missing float64 bytes — truncated

	r := NewColumnarReader(buf)
	r.NextColumn()
	vals := r.ReadColumnFloatPtr()
	if vals != nil {
		t.Fatal("expected nil on truncated data")
	}
}

func TestColumnarBoolPtrTruncated(t *testing.T) {
	buf := AppendVarint(nil, 2) // count=2
	buf = AppendVarint(buf, 1)  // fieldID=1
	buf = AppendVarint(buf, 1)  // present marker
	// Missing bool byte — truncated

	r := NewColumnarReader(buf)
	r.NextColumn()
	vals := r.ReadColumnBoolPtr()
	if vals != nil {
		t.Fatal("expected nil on truncated data")
	}
}

func TestArraySizeLimit(t *testing.T) {
	// Craft a buffer with count exceeding MaxArrayElements (varint encoded)
	buf := AppendVarint(nil, uint64(MaxArrayElements+1))
	dec := NewDecoder(buf)
	got := dec.ReadIntArray()
	if got != nil {
		t.Fatal("expected nil for oversized array")
	}
	if dec.Err() == nil {
		t.Fatal("expected error for oversized array")
	}
}

func TestColumnarCountLimit(t *testing.T) {
	// Craft columnar data with count exceeding MaxColumnarRecords
	buf := AppendVarint(nil, uint64(MaxColumnarRecords+1))
	r := NewColumnarReader(buf)
	if r.Err() == nil {
		t.Fatal("expected error for oversized columnar count")
	}
	if r.Count() != 0 {
		t.Errorf("count should be 0, got %d", r.Count())
	}
}

// --- Arena tests ---

func TestReadArenaSize(t *testing.T) {
	buf := AppendVarint(nil, 42)
	buf = append(buf, 1)
	buf = AppendBytes(buf, []byte(string(bytes.Repeat([]byte{'a'}, 42))))
	buf = append(buf, 0)
	dec := NewDecoder(buf)
	size := dec.ReadArenaSize()
	if size != 42 {
		t.Fatalf("expected arena size 42, got %d", size)
	}
	if dec.Err() != nil {
		t.Fatalf("unexpected error: %v", dec.Err())
	}
}

func TestReadArenaSizeEmpty(t *testing.T) {
	dec := NewDecoder(nil)
	size := dec.ReadArenaSize()
	if size != 0 {
		t.Fatalf("expected 0 for empty buf, got %d", size)
	}
	if dec.Err() == nil {
		t.Fatal("expected error for empty buf")
	}
}

func TestSkipArenaHeader(t *testing.T) {
	// Build: [arena_size varint] [fieldID=1] [int value] [fieldID=2] [string] [end]
	var buf []byte
	buf = AppendVarint(buf, 100) // arena size
	buf = AppendVarint(buf, 1)   // field ID 1
	buf = AppendSvarint(buf, 42) // int value
	buf = append(buf, 2)
	buf = AppendBytes(buf, []byte(string(bytes.Repeat([]byte{'a'}, 100))))
	buf = append(buf, 0)

	dec := NewDecoder(buf)
	dec.SkipArenaHeader()
	if dec.Err() != nil {
		t.Fatalf("unexpected error: %v", dec.Err())
	}
	if !dec.NextField() {
		t.Fatal("expected field after skipping arena header")
	}
	if dec.FieldID() != 1 {
		t.Fatalf("expected field ID 1, got %d", dec.FieldID())
	}
	v := dec.ReadInt()
	if v != 42 {
		t.Fatalf("expected 42, got %d", v)
	}
}

func TestSkipArenaHeaderEmpty(t *testing.T) {
	dec := NewDecoder(nil)
	dec.SkipArenaHeader()
	if dec.Err() == nil {
		t.Fatal("expected error for empty buf")
	}
}

func TestReadStringArena(t *testing.T) {
	// Encode two strings
	var buf []byte
	buf = AppendVarint(buf, 1) // field ID 1
	buf = AppendBytes(buf, []byte("hello"))
	buf = AppendVarint(buf, 2) // field ID 2
	buf = AppendBytes(buf, []byte("world"))
	buf = append(buf, 0x00) // end marker

	arena := make([]byte, 10) // "hello"(5) + "world"(5)
	arenaOff := 0

	dec := NewDecoder(buf)
	var s1, s2 string
	for dec.NextField() {
		switch dec.FieldID() {
		case 1:
			s1 = dec.ReadStringArena(arena, &arenaOff)
		case 2:
			s2 = dec.ReadStringArena(arena, &arenaOff)
		}
	}
	if dec.Err() != nil {
		t.Fatalf("unexpected error: %v", dec.Err())
	}
	if s1 != "hello" {
		t.Fatalf("s1: expected %q, got %q", "hello", s1)
	}
	if s2 != "world" {
		t.Fatalf("s2: expected %q, got %q", "world", s2)
	}
	if arenaOff != 10 {
		t.Fatalf("arenaOff: expected 10, got %d", arenaOff)
	}
	// Verify both strings share the same underlying arena
	if unsafe.StringData(s1) != &arena[0] {
		t.Fatal("s1 should point into arena")
	}
	if unsafe.StringData(s2) != &arena[5] {
		t.Fatal("s2 should point into arena at offset 5")
	}
}

func TestReadStringArenaEmpty(t *testing.T) {
	// Empty string should work without advancing arena offset
	var buf []byte
	buf = AppendVarint(buf, 1)
	buf = AppendBytes(buf, []byte(""))
	buf = append(buf, 0x00)

	arena := make([]byte, 0)
	arenaOff := 0

	dec := NewDecoder(buf)
	dec.NextField()
	s := dec.ReadStringArena(arena, &arenaOff)
	if s != "" {
		t.Fatalf("expected empty string, got %q", s)
	}
	if arenaOff != 0 {
		t.Fatalf("arenaOff should be 0 for empty string, got %d", arenaOff)
	}
}

func TestReadStringArenaPtr(t *testing.T) {
	// Non-null string
	var buf []byte
	buf = AppendPresent(buf)
	buf = AppendBytes(buf, []byte("hello"))

	arena := make([]byte, 5)
	arenaOff := 0

	dec := NewDecoder(buf)
	v := dec.ReadStringArenaPtr(arena, &arenaOff)
	if dec.Err() != nil {
		t.Fatalf("unexpected error: %v", dec.Err())
	}
	if v == nil {
		t.Fatal("expected non-nil")
	}
	if *v != "hello" {
		t.Fatalf("expected %q, got %q", "hello", *v)
	}
	if arenaOff != 5 {
		t.Fatalf("arenaOff: expected 5, got %d", arenaOff)
	}
}

func TestReadStringArenaPtrNull(t *testing.T) {
	buf := AppendNull(nil)

	arena := make([]byte, 10)
	arenaOff := 0

	dec := NewDecoder(buf)
	v := dec.ReadStringArenaPtr(arena, &arenaOff)
	if dec.Err() != nil {
		t.Fatalf("unexpected error: %v", dec.Err())
	}
	if v != nil {
		t.Fatalf("expected nil, got %q", *v)
	}
	if arenaOff != 0 {
		t.Fatalf("arenaOff should be 0 for null, got %d", arenaOff)
	}
}

func TestReadStringArenaOverflow(t *testing.T) {
	// Arena too small — should fall back to regular allocation, not panic
	var buf []byte
	buf = AppendVarint(buf, 1)
	buf = AppendBytes(buf, []byte("hello world")) // 11 bytes
	buf = append(buf, 0x00)

	arena := make([]byte, 3) // too small for "hello world"
	arenaOff := 0

	dec := NewDecoder(buf)
	dec.NextField()
	s := dec.ReadStringArena(arena, &arenaOff)
	if s != "hello world" {
		t.Fatalf("expected %q, got %q", "hello world", s)
	}
	// arenaOff should NOT have advanced (fallback path)
	if arenaOff != 0 {
		t.Fatalf("arenaOff should be 0 on fallback, got %d", arenaOff)
	}
}

func TestReadArenaSizeLimit(t *testing.T) {
	// Arena size exceeding MaxArenaSize should error
	buf := AppendVarint(nil, uint64(MaxArenaSize+1))
	dec := NewDecoder(buf)
	size := dec.ReadArenaSize()
	if size != 0 {
		t.Fatalf("expected 0 for oversized arena, got %d", size)
	}
	if dec.Err() == nil {
		t.Fatal("expected error for oversized arena")
	}
}

func TestReadStringArenaInvalidData(t *testing.T) {
	// Truncated string data
	dec := NewDecoder([]byte{0xFF}) // invalid varint-like
	arena := make([]byte, 10)
	arenaOff := 0
	s := dec.ReadStringArena(arena, &arenaOff)
	if s != "" {
		t.Fatalf("expected empty string for invalid data, got %q", s)
	}
	if dec.Err() == nil {
		t.Fatal("expected error for invalid data")
	}
}

func TestReadStringArenaPtrInvalid(t *testing.T) {
	dec := NewDecoder(nil)
	arena := make([]byte, 10)
	arenaOff := 0
	v := dec.ReadStringArenaPtr(arena, &arenaOff)
	if v != nil {
		t.Fatal("expected nil for empty buffer")
	}
	if dec.Err() == nil {
		t.Fatal("expected error for empty buffer")
	}
}

func TestReadStringArenaFullRoundTrip(t *testing.T) {
	// Simulate a full model encode/decode with arena header
	name := "Alice"
	email := "alice@example.com"
	totalStringLen := len(name) + len(email) // 5 + 17 = 22

	// Encode: [totalStringLen] [field1: name] [field2: age] [field3: email] [0x00]
	var buf []byte
	buf = AppendVarint(buf, uint64(totalStringLen))
	buf = AppendVarint(buf, 1)
	buf = AppendBytes(buf, []byte(name))
	buf = AppendVarint(buf, 2)
	buf = AppendSvarint(buf, 30) // age (non-string field)
	buf = AppendVarint(buf, 3)
	buf = AppendBytes(buf, []byte(email))
	buf = append(buf, 0x00)

	// Decode with arena
	dec := NewDecoder(buf)
	arenaSize := dec.ReadArenaSize()
	if arenaSize != totalStringLen {
		t.Fatalf("arena size: expected %d, got %d", totalStringLen, arenaSize)
	}
	arena := make([]byte, arenaSize)
	arenaOff := 0

	var gotName, gotEmail string
	var gotAge int64
	for dec.NextField() {
		switch dec.FieldID() {
		case 1:
			gotName = dec.ReadStringArena(arena, &arenaOff)
		case 2:
			gotAge = dec.ReadInt()
		case 3:
			gotEmail = dec.ReadStringArena(arena, &arenaOff)
		}
	}
	if dec.Err() != nil {
		t.Fatalf("decode error: %v", dec.Err())
	}
	if gotName != name {
		t.Fatalf("name: expected %q, got %q", name, gotName)
	}
	if gotAge != 30 {
		t.Fatalf("age: expected 30, got %d", gotAge)
	}
	if gotEmail != email {
		t.Fatalf("email: expected %q, got %q", email, gotEmail)
	}
	if arenaOff != totalStringLen {
		t.Fatalf("arenaOff: expected %d, got %d", totalStringLen, arenaOff)
	}
}

func TestReadStringArenaUTF8(t *testing.T) {
	s := "你好世界🌍"
	var buf []byte
	buf = AppendVarint(buf, 1)
	buf = AppendBytes(buf, []byte(s))
	buf = append(buf, 0x00)

	arena := make([]byte, len(s))
	arenaOff := 0

	dec := NewDecoder(buf)
	dec.NextField()
	got := dec.ReadStringArena(arena, &arenaOff)
	if got != s {
		t.Fatalf("expected %q, got %q", s, got)
	}
	if arenaOff != len(s) {
		t.Fatalf("arenaOff: expected %d, got %d", len(s), arenaOff)
	}
}

func BenchmarkReadStringVsArena(b *testing.B) {
	// Build a message with 5 string fields
	var buf []byte
	strs := []string{"Alice", "alice@example.com", "New York", "Engineer", "Bio text here"}
	totalLen := 0
	for _, s := range strs {
		totalLen += len(s)
	}
	// With arena header
	arenaBuf := AppendVarint(nil, uint64(totalLen))
	for i, s := range strs {
		arenaBuf = AppendVarint(arenaBuf, uint64(i+1))
		arenaBuf = AppendBytes(arenaBuf, []byte(s))
	}
	arenaBuf = append(arenaBuf, 0x00)

	// Without arena header
	for i, s := range strs {
		buf = AppendVarint(buf, uint64(i+1))
		buf = AppendBytes(buf, []byte(s))
	}
	buf = append(buf, 0x00)

	b.Run("NoArena", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			dec := NewDecoder(buf)
			for dec.NextField() {
				_ = dec.ReadString()
			}
		}
	})

	b.Run("Arena", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			dec := NewDecoder(arenaBuf)
			size := dec.ReadArenaSize()
			arena := make([]byte, size)
			off := 0
			for dec.NextField() {
				_ = dec.ReadStringArena(arena, &off)
			}
		}
	})
}

// --- SkipColumn* tests ---

func TestSkipColumnInt(t *testing.T) {
	w := &ColumnarWriter{}
	w.SetCount(3)
	w.WriteColumnInt(1, []int64{10, 20, 30})
	w.WriteColumnString(2, []string{"a", "b", "c"})
	data := testutil.Bytes(t)(w.Bytes())

	r := NewColumnarReader(data)
	// Skip int column, read string column
	r.NextColumn()
	r.SkipColumnInt()
	if r.Err() != nil {
		t.Fatalf("SkipColumnInt error: %v", r.Err())
	}
	r.NextColumn()
	strs := r.ReadColumnString()
	if len(strs) != 3 || strs[0] != "a" {
		t.Fatalf("after skip, strings = %v", strs)
	}
}

func TestSkipColumnFloat(t *testing.T) {
	w := &ColumnarWriter{}
	w.SetCount(2)
	w.WriteColumnFloat(1, []float64{1.1, 2.2})
	w.WriteColumnInt(2, []int64{42, 43})
	data := testutil.Bytes(t)(w.Bytes())

	r := NewColumnarReader(data)
	r.NextColumn()
	r.SkipColumnFloat()
	if r.Err() != nil {
		t.Fatalf("SkipColumnFloat error: %v", r.Err())
	}
	r.NextColumn()
	ints := r.ReadColumnInt()
	if len(ints) != 2 || ints[0] != 42 {
		t.Fatalf("after skip, ints = %v", ints)
	}
}

func TestSkipColumnString(t *testing.T) {
	w := &ColumnarWriter{}
	w.SetCount(2)
	w.WriteColumnString(1, []string{"hello", "world"})
	w.WriteColumnInt(2, []int64{1, 2})
	data := testutil.Bytes(t)(w.Bytes())

	r := NewColumnarReader(data)
	r.NextColumn()
	r.SkipColumnString()
	if r.Err() != nil {
		t.Fatalf("SkipColumnString error: %v", r.Err())
	}
	r.NextColumn()
	ints := r.ReadColumnInt()
	if len(ints) != 2 || ints[0] != 1 {
		t.Fatalf("after skip, ints = %v", ints)
	}
}

func TestSkipColumnBool(t *testing.T) {
	w := &ColumnarWriter{}
	w.SetCount(2)
	w.WriteColumnBool(1, []bool{true, false})
	w.WriteColumnInt(2, []int64{7, 8})
	data := testutil.Bytes(t)(w.Bytes())

	r := NewColumnarReader(data)
	r.NextColumn()
	r.SkipColumnBool()
	if r.Err() != nil {
		t.Fatalf("SkipColumnBool error: %v", r.Err())
	}
	r.NextColumn()
	ints := r.ReadColumnInt()
	if len(ints) != 2 || ints[0] != 7 {
		t.Fatalf("after skip, ints = %v", ints)
	}
}

func TestSkipColumnNullable(t *testing.T) {
	w := &ColumnarWriter{}
	w.SetCount(3)
	v1 := int64(10)
	w.WriteColumnIntPtr(1, []*int64{&v1, nil, &v1})
	s1 := "hi"
	w.WriteColumnStringPtr(2, []*string{&s1, nil, &s1})
	f1 := 3.14
	w.WriteColumnFloatPtr(3, []*float64{&f1, nil, nil})
	b1 := true
	w.WriteColumnBoolPtr(4, []*bool{&b1, nil, &b1})
	w.WriteColumnInt(5, []int64{99, 88, 77})
	data := testutil.Bytes(t)(w.Bytes())

	r := NewColumnarReader(data)
	// Skip all nullable columns
	r.NextColumn()
	r.SkipColumnIntPtr()
	if r.Err() != nil {
		t.Fatalf("SkipColumnIntPtr: %v", r.Err())
	}
	r.NextColumn()
	r.SkipColumnStringPtr()
	if r.Err() != nil {
		t.Fatalf("SkipColumnStringPtr: %v", r.Err())
	}
	r.NextColumn()
	r.SkipColumnFloatPtr()
	if r.Err() != nil {
		t.Fatalf("SkipColumnFloatPtr: %v", r.Err())
	}
	r.NextColumn()
	r.SkipColumnBoolPtr()
	if r.Err() != nil {
		t.Fatalf("SkipColumnBoolPtr: %v", r.Err())
	}
	// Read the last column
	r.NextColumn()
	ints := r.ReadColumnInt()
	if len(ints) != 3 || ints[0] != 99 || ints[1] != 88 || ints[2] != 77 {
		t.Fatalf("after skipping nullable cols, ints = %v", ints)
	}
}

func TestSkipColumnBytes(t *testing.T) {
	// Manually build columnar data with a bytes column
	var col []byte
	col = AppendVarint(col, 1) // fieldID
	col = AppendBytes(col, []byte{0xCA, 0xFE})
	col = AppendBytes(col, []byte{0xDE, 0xAD})
	// Rebuild: [count=2][arenaSize=0][col][int col][0x00]
	var buf []byte
	buf = AppendVarint(buf, 2) // count
	buf = AppendVarint(buf, 0) // arena size (no strings)
	buf = append(buf, col...)
	buf = AppendVarint(buf, 2) // fieldID 2
	buf = AppendSvarint(buf, 42)
	buf = AppendSvarint(buf, 43)
	buf = append(buf, 0x00)

	r := NewColumnarReader(buf)
	r.NextColumn()
	r.SkipColumnBytes()
	if r.Err() != nil {
		t.Fatalf("SkipColumnBytes: %v", r.Err())
	}
	r.NextColumn()
	ints := r.ReadColumnInt()
	if len(ints) != 2 || ints[0] != 42 {
		t.Fatalf("after skip bytes, ints = %v", ints)
	}
}

func TestReadColumnBytes(t *testing.T) {
	var buf []byte
	buf = AppendVarint(buf, 2) // count = 2
	buf = AppendVarint(buf, 0) // arena size (no strings)
	buf = AppendVarint(buf, 1) // fieldID = 1
	buf = AppendBytes(buf, []byte{0x01, 0x02, 0x03})
	buf = AppendBytes(buf, []byte{0x04, 0x05})
	buf = append(buf, 0x00)

	r := NewColumnarReader(buf)
	r.NextColumn()
	blobs := r.ReadColumnBytes()
	if r.Err() != nil {
		t.Fatalf("ReadColumnBytes error: %v", r.Err())
	}
	if len(blobs) != 2 {
		t.Fatalf("expected 2 blobs, got %d", len(blobs))
	}
	if len(blobs[0]) != 3 || blobs[0][0] != 0x01 {
		t.Fatalf("blob[0] = %x", blobs[0])
	}
	if len(blobs[1]) != 2 || blobs[1][0] != 0x04 {
		t.Fatalf("blob[1] = %x", blobs[1])
	}
}

// --- SkipColumn error path tests ---

func TestSkipColumnInt_Truncated(t *testing.T) {
	buf := AppendVarint(nil, 2)  // count=2
	buf = AppendVarint(buf, 0)   // arena size=0
	buf = AppendVarint(buf, 1)   // fieldID
	buf = AppendSvarint(buf, 42) // only 1 value, expect 2
	r := NewColumnarReader(buf)
	r.NextColumn()
	r.SkipColumnInt()
	if r.Err() == nil {
		t.Fatal("expected error for truncated int column")
	}
}

func TestSkipColumnFloat_Truncated(t *testing.T) {
	buf := AppendVarint(nil, 1)
	buf = AppendVarint(buf, 0) // arena size=0
	buf = AppendVarint(buf, 1)
	buf = append(buf, 0x01, 0x02) // only 2 bytes, need 8
	r := NewColumnarReader(buf)
	r.NextColumn()
	r.SkipColumnFloat()
	if r.Err() == nil {
		t.Fatal("expected error for truncated float column")
	}
}

func TestSkipColumnString_Truncated(t *testing.T) {
	buf := AppendVarint(nil, 2)
	buf = AppendVarint(buf, 0) // arena size=0
	buf = AppendVarint(buf, 1)
	buf = AppendBytes(buf, []byte("ok")) // only 1 value
	r := NewColumnarReader(buf)
	r.NextColumn()
	r.SkipColumnString()
	if r.Err() == nil {
		t.Fatal("expected error for truncated string column")
	}
}

func TestSkipColumnBool_Truncated(t *testing.T) {
	buf := AppendVarint(nil, 2)
	buf = AppendVarint(buf, 0) // arena size=0
	buf = AppendVarint(buf, 1)
	buf = AppendBool(buf, true) // only 1
	r := NewColumnarReader(buf)
	r.NextColumn()
	r.SkipColumnBool()
	if r.Err() == nil {
		t.Fatal("expected error for truncated bool column")
	}
}

func TestSkipColumnIntPtr_Truncated(t *testing.T) {
	buf := AppendVarint(nil, 2)
	buf = AppendVarint(buf, 0) // arena size=0
	buf = AppendVarint(buf, 1)
	buf = AppendPresent(buf)
	buf = AppendSvarint(buf, 10) // 1 value, expect 2
	r := NewColumnarReader(buf)
	r.NextColumn()
	r.SkipColumnIntPtr()
	if r.Err() == nil {
		t.Fatal("expected error")
	}
}

func TestSkipColumnFloatPtr_Truncated(t *testing.T) {
	buf := AppendVarint(nil, 1)
	buf = AppendVarint(buf, 0) // arena size=0
	buf = AppendVarint(buf, 1)
	buf = AppendPresent(buf)
	buf = append(buf, 0x01) // only 1 byte, need 8
	r := NewColumnarReader(buf)
	r.NextColumn()
	r.SkipColumnFloatPtr()
	if r.Err() == nil {
		t.Fatal("expected error")
	}
}

func TestSkipColumnStringPtr_Truncated(t *testing.T) {
	buf := AppendVarint(nil, 2)
	buf = AppendVarint(buf, 0) // arena size=0
	buf = AppendVarint(buf, 1)
	buf = AppendNull(buf)
	// only 1 value (null), expect 2
	r := NewColumnarReader(buf)
	r.NextColumn()
	r.SkipColumnStringPtr()
	if r.Err() == nil {
		t.Fatal("expected error")
	}
}

func TestSkipColumnBoolPtr_Truncated(t *testing.T) {
	buf := AppendVarint(nil, 2)
	buf = AppendVarint(buf, 0) // arena size=0
	buf = AppendVarint(buf, 1)
	buf = AppendPresent(buf)
	buf = AppendBool(buf, true) // 1 value, expect 2
	r := NewColumnarReader(buf)
	r.NextColumn()
	r.SkipColumnBoolPtr()
	if r.Err() == nil {
		t.Fatal("expected error")
	}
}

func TestSkipColumnBytes_Truncated(t *testing.T) {
	buf := AppendVarint(nil, 2)
	buf = AppendVarint(buf, 0) // arena size=0
	buf = AppendVarint(buf, 1)
	buf = AppendBytes(buf, []byte{0x01}) // 1 value, expect 2
	r := NewColumnarReader(buf)
	r.NextColumn()
	r.SkipColumnBytes()
	if r.Err() == nil {
		t.Fatal("expected error")
	}
}

func TestReadColumnBytes_Truncated(t *testing.T) {
	buf := AppendVarint(nil, 2)
	buf = AppendVarint(buf, 0) // arena size=0
	buf = AppendVarint(buf, 1)
	buf = AppendBytes(buf, []byte{0x01}) // 1 value, expect 2
	r := NewColumnarReader(buf)
	r.NextColumn()
	blobs := r.ReadColumnBytes()
	if blobs != nil {
		t.Fatal("truncated should return nil")
	}
	if r.Err() == nil {
		t.Fatal("expected error")
	}
}

func TestDecoderSkipMethods(t *testing.T) {
	// Build: [varint][fixed64][len-prefixed string][0x00]
	var buf []byte
	buf = AppendVarint(buf, 1)                                          // field 1
	buf = AppendSvarint(buf, 42)                                        // varint value
	buf = AppendVarint(buf, 2)                                          // field 2
	buf = binary.LittleEndian.AppendUint64(buf, math.Float64bits(3.14)) // fixed64 value
	buf = AppendVarint(buf, 3)                                          // field 3
	buf = AppendBytes(buf, []byte("hi"))                                // len-prefixed
	buf = append(buf, 0x00)

	dec := NewDecoder(buf)
	dec.NextField() // field 1
	dec.SkipVarint()
	dec.NextField() // field 2
	dec.SkipFixed64()
	dec.NextField() // field 3
	dec.SkipLenPrefixed()
	if dec.Err() != nil {
		t.Fatalf("unexpected error: %v", dec.Err())
	}
	if dec.NextField() {
		t.Fatal("expected end")
	}
}

func TestDecoderSkipArrayAndFixed16(t *testing.T) {
	uuidValue := [16]byte{1, 2, 3}
	var data []byte
	data = AppendVarint(data, 2)
	data = AppendBytes(data, []byte("a"))
	data = AppendBytes(data, []byte("b"))
	data = AppendUUID(data, uuidValue)
	dec := NewDecoder(data)
	dec.SkipArray(SkipBytes)
	dec.SkipFixed16()
	if dec.Err() != nil || dec.Offset() != len(data) {
		t.Fatalf("skip offset = %d/%d, err %v", dec.Offset(), len(data), dec.Err())
	}
}

func TestDecoderSkipNullable(t *testing.T) {
	var buf []byte
	buf = AppendVarint(buf, 1) // field 1
	buf = AppendNull(buf)      // nullable varint = null
	buf = AppendVarint(buf, 2) // field 2
	buf = AppendPresent(buf)
	buf = binary.LittleEndian.AppendUint64(buf, math.Float64bits(1.0)) // nullable fixed64 = present
	buf = AppendVarint(buf, 3)                                         // field 3
	buf = AppendPresent(buf)
	buf = AppendBytes(buf, []byte("x")) // nullable string = present
	buf = append(buf, 0x00)

	dec := NewDecoder(buf)
	dec.NextField()
	dec.SkipNullableVarint()
	dec.NextField()
	dec.SkipNullableFixed64()
	dec.NextField()
	dec.SkipNullableLenPrefixed()
	if dec.Err() != nil {
		t.Fatalf("unexpected error: %v", dec.Err())
	}
	if dec.NextField() {
		t.Fatal("expected end")
	}
}

func TestDecoderSkipValueVariants(t *testing.T) {
	uuidValue := [16]byte{1, 2, 3}
	tests := []struct {
		name   string
		typeID FieldSkipType
		data   []byte
	}{
		{name: "varint", typeID: SkipVarint, data: AppendVarint(nil, 7)},
		{name: "fixed64", typeID: SkipFixed64, data: binary.LittleEndian.AppendUint64(nil, math.Float64bits(1.5))},
		{name: "bytes", typeID: SkipBytes, data: AppendBytes(nil, []byte("x"))},
		{name: "nullable varint", typeID: SkipNullVarint, data: AppendVarint(AppendPresent(nil), 7)},
		{name: "nullable fixed64", typeID: SkipNullFixed64, data: binary.LittleEndian.AppendUint64(AppendPresent(nil), math.Float64bits(1.5))},
		{name: "nullable bytes", typeID: SkipNullBytes, data: AppendBytes(AppendPresent(nil), []byte("x"))},
		{name: "fixed16", typeID: SkipFixed16, data: AppendUUID(nil, uuidValue)},
		{name: "nullable fixed16", typeID: SkipNullFixed16, data: AppendUUID(AppendPresent(nil), uuidValue)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dec := NewDecoder(tt.data)
			dec.SkipValue(tt.typeID)
			if dec.Err() != nil || dec.Offset() != len(tt.data) {
				t.Fatalf("skip offset = %d/%d, err = %v", dec.Offset(), len(tt.data), dec.Err())
			}
		})
	}

	dec := NewDecoder([]byte{2})
	dec.SkipNullableFixed16()
	if dec.Err() == nil {
		t.Fatal("invalid nullable marker must fail")
	}
	dec = NewDecoder(nil)
	dec.SkipValue(FieldSkipType(255))
	if dec.Err() == nil {
		t.Fatal("unknown skip type must fail")
	}
}

func TestDecoderOffset(t *testing.T) {
	buf := AppendVarint(nil, 42)
	dec := NewDecoder(buf)
	if dec.Offset() != 0 {
		t.Fatalf("initial offset should be 0")
	}
	dec.NextField()
	if dec.Offset() <= 0 {
		t.Fatal("offset should advance after NextField")
	}
}

func TestDecoderSkipVarint_Error(t *testing.T) {
	dec := NewDecoder(nil)
	dec.SkipVarint()
	if dec.Err() == nil {
		t.Fatal("expected error")
	}
}

func TestDecoderSkipFixed64_Error(t *testing.T) {
	dec := NewDecoder([]byte{0x01})
	dec.SkipFixed64()
	if dec.Err() == nil {
		t.Fatal("expected error")
	}
}

func TestDecoderSkipLenPrefixed_Error(t *testing.T) {
	dec := NewDecoder(nil)
	dec.SkipLenPrefixed()
	if dec.Err() == nil {
		t.Fatal("expected error")
	}
}

func TestDecoderSkipNullableVarint_Error(t *testing.T) {
	dec := NewDecoder(nil)
	dec.SkipNullableVarint()
	if dec.Err() == nil {
		t.Fatal("expected error")
	}
}

func TestDecoderSkipNullableFixed64_Error(t *testing.T) {
	dec := NewDecoder(nil)
	dec.SkipNullableFixed64()
	if dec.Err() == nil {
		t.Fatal("expected error")
	}
}

func TestDecoderSkipNullableLenPrefixed_Error(t *testing.T) {
	dec := NewDecoder(nil)
	dec.SkipNullableLenPrefixed()
	if dec.Err() == nil {
		t.Fatal("expected error")
	}
}

func TestSkipColumnIntPtr_PresentValueTruncated(t *testing.T) {
	buf := AppendVarint(nil, 1) // count=1
	buf = AppendVarint(buf, 0)  // arena size=0
	buf = AppendVarint(buf, 1)  // fieldID
	buf = AppendPresent(buf)    // present but no value after
	r := NewColumnarReader(buf)
	r.NextColumn()
	r.SkipColumnIntPtr()
	if r.Err() == nil {
		t.Fatal("expected error for present but truncated value")
	}
}

func TestSkipColumnFloatPtr_PresentValueTruncated(t *testing.T) {
	buf := AppendVarint(nil, 1)
	buf = AppendVarint(buf, 0) // arena size=0
	buf = AppendVarint(buf, 1)
	buf = AppendPresent(buf)
	buf = append(buf, 0x01) // only 1 byte, need 8
	r := NewColumnarReader(buf)
	r.NextColumn()
	r.SkipColumnFloatPtr()
	if r.Err() == nil {
		t.Fatal("expected error for present but truncated float")
	}
}

func TestSkipColumnStringPtr_PresentValueTruncated(t *testing.T) {
	buf := AppendVarint(nil, 1)
	buf = AppendVarint(buf, 0) // arena size=0
	buf = AppendVarint(buf, 1)
	buf = AppendPresent(buf) // present but no string data
	r := NewColumnarReader(buf)
	r.NextColumn()
	r.SkipColumnStringPtr()
	if r.Err() == nil {
		t.Fatal("expected error for present but truncated string")
	}
}

func TestSkipColumnBoolPtr_PresentValueTruncated(t *testing.T) {
	buf := AppendVarint(nil, 1)
	buf = AppendVarint(buf, 0) // arena size=0
	buf = AppendVarint(buf, 1)
	buf = AppendPresent(buf) // present but no bool data
	r := NewColumnarReader(buf)
	r.NextColumn()
	r.SkipColumnBoolPtr()
	if r.Err() == nil {
		t.Fatal("expected error for present but truncated bool")
	}
}

func TestDecoderSkipNullableVarint_PresentTruncated(t *testing.T) {
	buf := AppendPresent(nil) // present flag, but no varint data
	dec := NewDecoder(buf)
	dec.SkipNullableVarint()
	if dec.Err() == nil {
		t.Fatal("expected error")
	}
}

func TestDecoderSkipNullableFixed64_PresentTruncated(t *testing.T) {
	buf := AppendPresent(nil) // present flag, but no fixed64 data
	dec := NewDecoder(buf)
	dec.SkipNullableFixed64()
	if dec.Err() == nil {
		t.Fatal("expected error")
	}
}

func TestDecoderSkipNullableLenPrefixed_PresentTruncated(t *testing.T) {
	buf := AppendPresent(nil) // present flag, but no len-prefixed data
	dec := NewDecoder(buf)
	dec.SkipNullableLenPrefixed()
	if dec.Err() == nil {
		t.Fatal("expected error")
	}
}

func TestColumnarOffset(t *testing.T) {
	w := &ColumnarWriter{}
	w.SetCount(1)
	w.WriteColumnInt(1, []int64{42})
	data := testutil.Bytes(t)(w.Bytes())
	r := NewColumnarReader(data)
	if r.Offset() <= 0 {
		t.Fatal("offset should be > 0 after reading count")
	}
}

// --- Columnar Arena tests ---

func TestColumnarArenaSize(t *testing.T) {
	w := &ColumnarWriter{}
	w.SetCount(3)
	w.WriteColumnString(1, []string{"hello", "world", "!"})
	w.WriteColumnInt(2, []int64{1, 2, 3})
	data := testutil.Bytes(t)(w.Bytes())

	if w.TotalStringLen() != 11 { // "hello"(5) + "world"(5) + "!"(1)
		t.Fatalf("TotalStringLen: expected 11, got %d", w.TotalStringLen())
	}

	r := NewColumnarReader(data)
	if r.Err() != nil {
		t.Fatalf("NewColumnarReader error: %v", r.Err())
	}
	if r.ArenaSize() != 11 {
		t.Fatalf("ArenaSize: expected 11, got %d", r.ArenaSize())
	}
}

func TestColumnarArenaSizeWithPtr(t *testing.T) {
	s1 := "foo"
	s2 := "barbaz"
	w := &ColumnarWriter{}
	w.SetCount(3)
	w.WriteColumnStringPtr(1, []*string{&s1, nil, &s2})
	data := testutil.Bytes(t)(w.Bytes())

	if w.TotalStringLen() != 9 { // "foo"(3) + "barbaz"(6), nil doesn't count
		t.Fatalf("TotalStringLen: expected 9, got %d", w.TotalStringLen())
	}

	r := NewColumnarReader(data)
	if r.ArenaSize() != 9 {
		t.Fatalf("ArenaSize: expected 9, got %d", r.ArenaSize())
	}
}

func TestColumnarReadColumnStringArena(t *testing.T) {
	w := &ColumnarWriter{}
	w.SetCount(3)
	w.WriteColumnString(1, []string{"alpha", "beta", "gamma"})
	data := testutil.Bytes(t)(w.Bytes())

	r := NewColumnarReader(data)
	arena := make([]byte, r.ArenaSize())
	arenaOff := 0

	r.NextColumn()
	vals := r.ReadColumnStringArena(arena, &arenaOff)
	if r.Err() != nil {
		t.Fatalf("ReadColumnStringArena error: %v", r.Err())
	}
	if len(vals) != 3 {
		t.Fatalf("expected 3 values, got %d", len(vals))
	}
	if vals[0] != "alpha" || vals[1] != "beta" || vals[2] != "gamma" {
		t.Fatalf("values mismatch: %v", vals)
	}
	// Verify all strings share the arena
	if unsafe.StringData(vals[0]) != &arena[0] {
		t.Fatal("vals[0] should point into arena")
	}
	if unsafe.StringData(vals[1]) != &arena[5] {
		t.Fatal("vals[1] should point into arena at offset 5")
	}
	if unsafe.StringData(vals[2]) != &arena[9] {
		t.Fatal("vals[2] should point into arena at offset 9")
	}
	expectedOff := 5 + 4 + 5 // "alpha"(5) + "beta"(4) + "gamma"(5)
	if arenaOff != expectedOff {
		t.Fatalf("arenaOff: expected %d, got %d", expectedOff, arenaOff)
	}
}

func TestColumnarReadColumnStringArenaEmpty(t *testing.T) {
	w := &ColumnarWriter{}
	w.SetCount(2)
	w.WriteColumnString(1, []string{"", "hi"})
	data := testutil.Bytes(t)(w.Bytes())

	r := NewColumnarReader(data)
	arena := make([]byte, r.ArenaSize())
	arenaOff := 0

	r.NextColumn()
	vals := r.ReadColumnStringArena(arena, &arenaOff)
	if r.Err() != nil {
		t.Fatalf("error: %v", r.Err())
	}
	if vals[0] != "" {
		t.Fatalf("expected empty string, got %q", vals[0])
	}
	if vals[1] != "hi" {
		t.Fatalf("expected 'hi', got %q", vals[1])
	}
	if arenaOff != 2 { // only "hi" goes into arena
		t.Fatalf("arenaOff: expected 2, got %d", arenaOff)
	}
}

func TestColumnarReadColumnStringArenaOverflow(t *testing.T) {
	w := &ColumnarWriter{}
	w.SetCount(2)
	w.WriteColumnString(1, []string{"hello", "world"})
	data := testutil.Bytes(t)(w.Bytes())

	r := NewColumnarReader(data)
	// Allocate arena too small
	arena := make([]byte, 3)
	arenaOff := 0

	r.NextColumn()
	vals := r.ReadColumnStringArena(arena, &arenaOff)
	if r.Err() != nil {
		t.Fatalf("error: %v", r.Err())
	}
	// Should fall back to regular allocation
	if vals[0] != "hello" || vals[1] != "world" {
		t.Fatalf("values mismatch: %v", vals)
	}
	// arenaOff should not advance
	if arenaOff != 0 {
		t.Fatalf("arenaOff should be 0 on fallback, got %d", arenaOff)
	}
}

func TestColumnarReadColumnStringPtrArena(t *testing.T) {
	s1 := "foo"
	s2 := "bar"
	w := &ColumnarWriter{}
	w.SetCount(3)
	w.WriteColumnStringPtr(1, []*string{&s1, nil, &s2})
	data := testutil.Bytes(t)(w.Bytes())

	r := NewColumnarReader(data)
	arena := make([]byte, r.ArenaSize())
	arenaOff := 0

	r.NextColumn()
	vals := r.ReadColumnStringPtrArena(arena, &arenaOff)
	if r.Err() != nil {
		t.Fatalf("error: %v", r.Err())
	}
	if len(vals) != 3 {
		t.Fatalf("expected 3, got %d", len(vals))
	}
	if vals[0] == nil || *vals[0] != "foo" {
		t.Fatalf("vals[0]: expected 'foo', got %v", vals[0])
	}
	if vals[1] != nil {
		t.Fatalf("vals[1]: expected nil, got %v", vals[1])
	}
	if vals[2] == nil || *vals[2] != "bar" {
		t.Fatalf("vals[2]: expected 'bar', got %v", vals[2])
	}
	// Verify arena usage
	if unsafe.StringData(*vals[0]) != &arena[0] {
		t.Fatal("vals[0] should point into arena")
	}
	if unsafe.StringData(*vals[2]) != &arena[3] {
		t.Fatal("vals[2] should point into arena at offset 3")
	}
	if arenaOff != 6 { // "foo"(3) + "bar"(3)
		t.Fatalf("arenaOff: expected 6, got %d", arenaOff)
	}
}

func TestColumnarReadColumnStringPtrArenaEmptyString(t *testing.T) {
	s := ""
	w := &ColumnarWriter{}
	w.SetCount(1)
	w.WriteColumnStringPtr(1, []*string{&s})
	data := testutil.Bytes(t)(w.Bytes())

	r := NewColumnarReader(data)
	arena := make([]byte, r.ArenaSize())
	arenaOff := 0

	r.NextColumn()
	vals := r.ReadColumnStringPtrArena(arena, &arenaOff)
	if r.Err() != nil {
		t.Fatalf("error: %v", r.Err())
	}
	if vals[0] == nil || *vals[0] != "" {
		t.Fatalf("expected empty string ptr, got %v", vals[0])
	}
	if arenaOff != 0 {
		t.Fatalf("arenaOff should be 0 for empty string, got %d", arenaOff)
	}
}

func TestColumnarReadColumnStringPtrArenaOverflow(t *testing.T) {
	s := "hello world"
	w := &ColumnarWriter{}
	w.SetCount(1)
	w.WriteColumnStringPtr(1, []*string{&s})
	data := testutil.Bytes(t)(w.Bytes())

	r := NewColumnarReader(data)
	arena := make([]byte, 3) // too small
	arenaOff := 0

	r.NextColumn()
	vals := r.ReadColumnStringPtrArena(arena, &arenaOff)
	if r.Err() != nil {
		t.Fatalf("error: %v", r.Err())
	}
	if vals[0] == nil || *vals[0] != "hello world" {
		t.Fatalf("expected 'hello world', got %v", vals[0])
	}
	if arenaOff != 0 {
		t.Fatalf("arenaOff should be 0 on fallback, got %d", arenaOff)
	}
}

func TestColumnarArenaFullRoundTrip(t *testing.T) {
	// Multi-column with mixed types including strings
	w := &ColumnarWriter{}
	w.SetCount(2)
	w.WriteColumnInt(1, []int64{10, 20})
	w.WriteColumnString(2, []string{"alice", "bob"})
	w.WriteColumnString(3, []string{"x@example.com", "y@test.org"})
	w.WriteColumnFloat(4, []float64{1.5, 2.5})
	data := testutil.Bytes(t)(w.Bytes())

	r := NewColumnarReader(data)
	if r.ArenaSize() != 5+3+13+10 { // alice(5)+bob(3)+x@example.com(13)+y@test.org(10)
		t.Fatalf("ArenaSize: expected %d, got %d", 5+3+13+10, r.ArenaSize())
	}
	arena := make([]byte, r.ArenaSize())
	arenaOff := 0

	r.NextColumn() // fieldID=1, int
	ints := r.ReadColumnInt()
	if ints[0] != 10 || ints[1] != 20 {
		t.Fatalf("ints: %v", ints)
	}

	r.NextColumn() // fieldID=2, string
	names := r.ReadColumnStringArena(arena, &arenaOff)
	if names[0] != "alice" || names[1] != "bob" {
		t.Fatalf("names: %v", names)
	}

	r.NextColumn() // fieldID=3, string
	emails := r.ReadColumnStringArena(arena, &arenaOff)
	if emails[0] != "x@example.com" || emails[1] != "y@test.org" {
		t.Fatalf("emails: %v", emails)
	}

	r.NextColumn() // fieldID=4, float
	floats := r.ReadColumnFloat()
	if floats[0] != 1.5 || floats[1] != 2.5 {
		t.Fatalf("floats: %v", floats)
	}

	if !r.NextColumn() {
		// end
	}
	if r.Err() != nil {
		t.Fatalf("unexpected error: %v", r.Err())
	}
	if arenaOff != r.ArenaSize() {
		t.Fatalf("arenaOff: expected %d, got %d", r.ArenaSize(), arenaOff)
	}
}

func TestColumnarArenaNoStrings(t *testing.T) {
	w := &ColumnarWriter{}
	w.SetCount(2)
	w.WriteColumnInt(1, []int64{1, 2})
	w.WriteColumnBool(2, []bool{true, false})
	data := testutil.Bytes(t)(w.Bytes())

	if w.TotalStringLen() != 0 {
		t.Fatalf("TotalStringLen should be 0, got %d", w.TotalStringLen())
	}

	r := NewColumnarReader(data)
	if r.ArenaSize() != 0 {
		t.Fatalf("ArenaSize should be 0, got %d", r.ArenaSize())
	}
}

func TestColumnarWriterEmptyOmitsFieldColumns(t *testing.T) {
	w := &ColumnarWriter{}
	w.SetCount(0)
	w.WriteColumnInt(1, nil)
	w.WriteColumnString(2, nil)

	want := []byte{0, 0, 0}
	if got := testutil.Bytes(t)(w.Bytes()); !bytes.Equal(got, want) {
		t.Fatalf("empty columnar payload = %v, want %v", got, want)
	}
}

func TestColumnarWriterReset_ClearsArena(t *testing.T) {
	w := &ColumnarWriter{}
	w.SetCount(1)
	w.WriteColumnString(1, []string{"hello"})
	if w.TotalStringLen() != 5 {
		t.Fatalf("expected 5, got %d", w.TotalStringLen())
	}
	w.Reset()
	if w.TotalStringLen() != 0 {
		t.Fatalf("after reset, expected 0, got %d", w.TotalStringLen())
	}
}

func TestColumnarReaderInvalidArenaSize(t *testing.T) {
	// Arena size varint is truncated
	buf := AppendVarint(nil, 1) // count=1, then nothing for arena size
	r := NewColumnarReader(buf)
	if r.Err() == nil {
		t.Fatal("expected error for missing arena size")
	}
}

func TestColumnarReaderArenaSizeExceedsLimit(t *testing.T) {
	buf := AppendVarint(nil, 1)                     // count=1
	buf = AppendVarint(buf, uint64(MaxArenaSize+1)) // arena size exceeds limit
	r := NewColumnarReader(buf)
	if r.Err() == nil {
		t.Fatal("expected error for oversized arena")
	}
}

func TestColumnarReadColumnStringArenaTruncated(t *testing.T) {
	// Manually craft: count=3, arena=0, fieldID=1, then only 1 string with length > remaining buf
	var buf []byte
	buf = AppendVarint(buf, 3)           // count=3
	buf = AppendVarint(buf, 0)           // arena size=0
	buf = AppendVarint(buf, 1)           // fieldID=1
	buf = AppendBytes(buf, []byte("ok")) // 1st value
	buf = AppendVarint(buf, 100)         // 2nd value: length=100 but no data → truncated

	r := NewColumnarReader(buf)
	arena := make([]byte, 10)
	arenaOff := 0
	r.NextColumn()
	vals := r.ReadColumnStringArena(arena, &arenaOff)
	if vals != nil {
		t.Fatal("expected nil on truncated column")
	}
	if r.Err() == nil {
		t.Fatal("expected error")
	}
}

func TestColumnarReadColumnStringPtrArenaTruncated(t *testing.T) {
	// Manually craft: count=2, arena=0, fieldID=1, present+string, then truncated
	var buf []byte
	buf = AppendVarint(buf, 2)          // count=2
	buf = AppendVarint(buf, 0)          // arena size=0
	buf = AppendVarint(buf, 1)          // fieldID=1
	buf = AppendPresent(buf)            // present
	buf = AppendBytes(buf, []byte("x")) // 1st value
	buf = AppendPresent(buf)            // present
	buf = AppendVarint(buf, 100)        // length=100 but no data → truncated

	r := NewColumnarReader(buf)
	arena := make([]byte, 10)
	arenaOff := 0
	r.NextColumn()
	vals := r.ReadColumnStringPtrArena(arena, &arenaOff)
	if vals != nil {
		t.Fatal("expected nil on truncated column")
	}
	if r.Err() == nil {
		t.Fatal("expected error")
	}
}

func BenchmarkColumnarStringNoArena(b *testing.B) {
	w := &ColumnarWriter{}
	w.SetCount(100)
	vals := make([]string, 100)
	for i := range vals {
		vals[i] = "user_name_value_" + string(rune('A'+i%26))
	}
	w.WriteColumnString(1, vals)
	data := testutil.Bytes(b)(w.Bytes())

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		r := NewColumnarReader(data)
		r.NextColumn()
		_ = r.ReadColumnString()
	}
}

func BenchmarkColumnarStringArena(b *testing.B) {
	w := &ColumnarWriter{}
	w.SetCount(100)
	vals := make([]string, 100)
	for i := range vals {
		vals[i] = "user_name_value_" + string(rune('A'+i%26))
	}
	w.WriteColumnString(1, vals)
	data := testutil.Bytes(b)(w.Bytes())

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		r := NewColumnarReader(data)
		arena := make([]byte, r.ArenaSize())
		arenaOff := 0
		r.NextColumn()
		_ = r.ReadColumnStringArena(arena, &arenaOff)
	}
}

func TestMissingInputField(t *testing.T) {
	const required = 1 | 1<<6 | 1<<63
	const fields = "first\x00middle\x00last\x00"
	complete := NewDecoder(nil)
	complete.RequireFields("Record", fields, required, required|4)
	if err := complete.Err(); err != nil {
		t.Fatalf("all required fields were present: %v", err)
	}
	complete.Fail(ErrInvalidEnum)
	complete.RequireFields("Record", fields, required, 0)
	if complete.Err() != ErrInvalidEnum {
		t.Fatalf("presence check replaced the original error: %v", complete.Err())
	}
	for _, sample := range []struct {
		missing uint64
		want    string
	}{
		{required, "first"},
		{1<<6 | 1<<63, "middle"},
		{1 << 63, "last"},
	} {
		dec := NewDecoder(nil)
		dec.RequireFields("Record", fields, required, required&^sample.missing)
		if got, want := dec.Err(), "Record."+sample.want+": missing required field"; got == nil || got.Error() != want {
			t.Errorf("missing bits %#x: got %v, want %q", sample.missing, got, want)
		}
	}
}
