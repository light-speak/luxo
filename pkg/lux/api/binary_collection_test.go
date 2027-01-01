package api

import (
	"fmt"
	"math"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/datetime"
)

func collectionWire(kind string, count int) []byte {
	wire := append([]byte{1, 0, 1}, binaryListPayloadFixture(kind, count)...)
	return append(wire, 0)
}

func TestBinaryListOnlyAllocatesOwnedElements(t *testing.T) {
	reg := slotRegistry(t, ParamMeta{Name: "items", Type: "Int", FieldID: 1, IsList: true})
	for _, count := range []int{0, 1, 128} {
		body := collectionWire("Int", count)
		var req Request
		allocations := testing.AllocsPerRun(100, func() {
			if err := reg.ParseBinaryRequestInto(body, &req); err != nil {
				t.Fatal(err)
			}
			got, err := req.ParamIntArray("items")
			if err != nil || got == nil || len(got) != count || count != 0 && got[count-1] != 42 {
				t.Fatal(got, err)
			}
		})
		var want float64
		if count > 0 {
			want = 1
		}
		if allocations != want {
			t.Errorf("%d integers: %g allocations, want %g", count, allocations, want)
		}
	}
}

func TestBinaryListStorageLifetime(t *testing.T) {
	reg := slotRegistry(t, ParamMeta{Name: "a", Type: "Int", FieldID: 1, IsList: true}, ParamMeta{Name: "b", Type: "Int", FieldID: 2, IsList: true}, ParamMeta{Name: "c", Type: "Decimal", FieldID: 3}, ParamMeta{Name: "d", Type: "Decimal", FieldID: 4})
	wire := codec.AppendBytes([]byte{1, 0, 2, 1, 4, 1, 1, 2, 4}, []byte("456.25"))
	wire = append(codec.AppendBytes(append(wire, 3), []byte("-0.01")), 0)
	var req Request
	if err := reg.ParseBinaryRequestInto(wire, &req); err != nil {
		t.Fatal(err)
	}
	a, err := req.ParamIntArray("a")
	if err != nil || len(a) != 1 || a[0] != 1 {
		t.Fatal(a, err)
	}
	b, err := req.ParamIntArray("b")
	if err != nil || len(b) != 1 || b[0] != 2 {
		t.Fatal(b, err)
	}
	for key, value := range map[string]string{"c": "-0.01", "d": "456.25"} {
		got, err := req.ParamDecimal(key)
		if err != nil || got.String() != value {
			t.Fatal(got, err)
		}
	}
	if _, err := req.ParamDecimal("a"); err == nil {
		t.Fatal("list accepted as a Decimal")
	}
	stream := binaryStreamParams(&req)
	if err := reg.ParseRPCRequestInto(collectionWire("Int", 1), &req); err != nil {
		t.Fatal(err)
	}
	if a[0] != 1 || b[0] != 2 || stream["a"].([]int64)[0] != 1 || req.HasParam("b") {
		t.Fatal("reuse changed the previous owned values or retained input")
	}
	if err := reg.ParseRPCRequestInto(wire[:len(wire)-1], &req); err == nil || req.HasParam("a") {
		t.Fatal("partial values visible after error")
	}
}

func BenchmarkBinaryTypedLists(b *testing.B) {
	for _, kind := range []string{"Int", "Bytes", "Decimal", "Model"} {
		reg := slotRegistry(b, ParamMeta{Name: "items", Type: kind, FieldID: 1, IsList: true})
		for _, count := range []int{0, 1, 128} {
			wire := collectionWire(kind, count)
			b.Run(fmt.Sprintf("%s/%d", kind, count), func(b *testing.B) {
				var req Request
				b.ReportAllocs()
				for b.Loop() {
					if err := reg.ParseBinaryRequestInto(wire, &req); err != nil {
						b.Fatal(err)
					}
					if kind == "Int" {
						if list, err := req.ParamIntArray("items"); err != nil || len(list) != count {
							b.Fatal(err)
						}
					}
				}
			})
		}
	}
}

func BenchmarkBinaryColdList(b *testing.B) {
	reg := slotRegistry(b, ParamMeta{Name: "items", Type: "Int", FieldID: 1, IsList: true})
	wire := collectionWire("Int", 1)
	b.ReportAllocs()
	for b.Loop() {
		var req Request
		if err := reg.ParseBinaryRequestInto(wire, &req); err != nil {
			b.Fatal(err)
		}
	}
}

func TestBinaryCollectionsAllReaders(t *testing.T) {
	types := []string{"Int", "Duration", "Float", "DateTime", "String", "Decimal", "Boolean", "UUID", "Bytes", "JSON", "Model"}
	meta := make([]ParamMeta, len(types))
	body := []byte{1, 0}
	for i, kind := range types {
		meta[i] = ParamMeta{Name: kind, Type: kind, TypeName: "Record", FieldID: i + 1, IsList: true}
		body = append(body, byte(i+1))
		body = append(body, binaryListPayloadFixture(kind, 1)...)
	}
	reg := slotRegistry(t, meta...)
	var req Request
	if err := reg.ParseBinaryRequestInto(append(body, 0), &req); err != nil {
		t.Fatal(err)
	}
	got := binaryStreamParams(&req)
	if ids, err := req.ParamUUIDArray("UUID"); err != nil || len(ids) != 1 || ids[0][0] != 42 {
		t.Fatal(ids, err)
	}
	if text, err := req.ParamStringArray("String"); err != nil || len(text) != 1 || text[0] != "42" {
		t.Fatal(text, err)
	}
	if items, err := req.ParamFloatArray("Float"); err != nil || len(items) != 1 || items[0] != 1.25 {
		t.Fatal(items, err)
	}
	if items, err := req.ParamDateTimeArray("DateTime"); err != nil || len(items) != 1 || items[0].Unix() != 42 {
		t.Fatal(items, err)
	}
	if items, err := req.ParamDurationArray("Duration"); err != nil || len(items) != 1 || items[0] != 42 {
		t.Fatal(items, err)
	}
	if items, ok, err := req.ParamMessageArray("Model", false, false); err != nil || !ok || len(items) != 1 || len(items[0]) != 2 {
		t.Fatal(items, err)
	}
	for _, k := range types {
		if got[k] == nil {
			t.Errorf("stream has no %s", k)
		}
	}
}

func TestBinaryShortSignedLists(t *testing.T) {
	for _, kind := range []string{"Int", "Duration"} {
		reg := slotRegistry(t, ParamMeta{Name: "values", FieldID: 1, Type: kind, IsList: true})
		var req Request
		for _, x := range []int64{math.MinInt64, -1, 0, 255, 256, math.MaxInt64} {
			data := append(codec.AppendSvarint([]byte{1, 0, 1, 1}, x), 0)
			if err := reg.ParseBinaryRequestInto(data, &req); err != nil {
				t.Fatal(kind, x, err)
			}
			if kind == "Int" {
				if got, err := req.ParamIntArray("values"); err != nil || len(got) != 1 || got[0] != x {
					t.Fatal(kind, got, err)
				}
			} else if got, err := req.ParamDurationArray("values"); err != nil || len(got) != 1 || int64(got[0]) != x {
				t.Fatal(kind, got, err)
			}
			if err := reg.ParseBinaryRequestInto([]byte{1, 0, 1, 1, 0x80}, &req); err == nil || req.HasParam("values") {
				t.Fatal("invalid terminal integer accepted", kind)
			}
			if err := reg.ParseBinaryRequestInto([]byte{1, 0, 1, 0, 0}, &req); err != nil {
				t.Fatal(kind, err)
			}
			if kind == "Int" {
				if got, err := req.ParamIntArray("values"); err != nil || got == nil || len(got) != 0 {
					t.Fatal(kind, got, err)
				}
			} else if got, err := req.ParamDurationArray("values"); err != nil || got == nil || len(got) != 0 {
				t.Fatal(kind, got, err)
			}
		}
	}
}

func TestBinaryColdOwnedList(t *testing.T) {
	reg := slotRegistry(t, ParamMeta{Name: "items", Type: "Int", FieldID: 1, IsList: true})
	wire := collectionWire("Int", 1)
	var owned *Request
	n := testing.AllocsPerRun(50, func() {
		req, err := reg.ParseBinaryRequest(wire)
		if err != nil {
			t.Fatal(err)
		}
		ids, err := req.ParamIntArray("items")
		if err != nil || len(ids) != 1 || ids[0] != 42 {
			t.Fatal(ids, err)
		}
		owned = req
	})
	if owned == nil || n > 3 {
		t.Errorf("new request, owned slice and its descriptor should suffice, got %g allocations", n)
	}
	n = testing.AllocsPerRun(50, func() {
		var req Request
		if err := reg.ParseBinaryRequestInto(wire, &req); err != nil {
			t.Fatal(err)
		}
		ids, err := req.ParamIntArray("items")
		if err != nil || len(ids) != 1 || ids[0] != 42 {
			t.Fatal(ids, err)
		}
	})
	if n > 2 {
		t.Errorf("cold stack request allocated %g times", n)
	}
}

func TestBinaryDuplicateColumnKinds(t *testing.T) {
	kinds := []string{"Int", "Duration", "Float", "DateTime", "String", "Decimal", "Boolean", "UUID", "Bytes", "JSON", "Model"}
	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			meta := []ParamMeta{{Name: "a", FieldID: 1, Type: kind, IsList: true}, {Name: "b", FieldID: 2, Type: kind, IsList: true}, {Name: "c", FieldID: 3, Type: kind, IsList: true}}
			reg := slotRegistry(t, meta...)
			var req Request
			for _, count := range []int{1, 0, 3, 0, 129} {
				body := []byte{1, 0}
				for _, n := range []int{2, 0, 1} {
					body = append(body, byte(n+1))
					body = append(body, binaryListPayloadFixture(kind, count+n)...)
				}
				if err := reg.ParseBinaryRequestInto(append(body, 0), &req); err != nil {
					t.Fatal(err)
				}
				values := binaryStreamParams(&req)
				for i, p := range meta {
					got := reflect.ValueOf(values[p.Name])
					if got.Kind() != reflect.Slice || got.IsNil() || got.Len() != count+i {
						t.Fatalf("%s %v: invalid %s", kind, count, p.Name)
					}
				}
			}
		})
	}
}

func TestBinaryTimestampStorageBoundaries(t *testing.T) {
	reg := slotRegistry(t, ParamMeta{Name: "time", FieldID: 1, Type: "DateTime"})
	for _, seconds := range []int64{datetime.MinSeconds, datetime.MinSeconds + (1 << 34) - 1, datetime.MinSeconds + 1<<34, -1, 0, 1, datetime.MaxSeconds} {
		for _, nanos := range []int64{0, 1, 999999999} {
			want := time.Unix(seconds, nanos).UTC()
			data, err := codec.AppendDateTime([]byte{1, 0, 1}, want)
			if err != nil {
				t.Fatal(err)
			}
			var r Request
			if err := reg.ParseBinaryRequestInto(append(data, 0), &r); err != nil {
				t.Fatal(err)
			}
			got, err := r.ParamDateTime("time")
			if err != nil || got != want || binaryStreamParams(&r)["time"] != want {
				t.Fatal(want, got, err)
			}
		}
	}
}

func TestBinaryCollectionScratchRelease(t *testing.T) {
	var r Request
	for _, kind := range []string{"Int", "Duration", "Float", "DateTime", "String", "Decimal", "Boolean", "UUID", "Bytes", "JSON", "Model"} {
		reg := slotRegistry(t, ParamMeta{Name: "items", Type: kind, FieldID: 1, IsList: true})
		if err := reg.ParseBinaryRequestInto(collectionWire(kind, 2), &r); err != nil {
			t.Fatal(err)
		}
		r.resetBinary()
		checkReleasedColumns(t, &r)
	}
	reg := slotRegistry(t, ParamMeta{Name: "bytes", Type: "Bytes", FieldID: 1, IsList: true}, ParamMeta{Name: "models", Type: "Model", FieldID: 2, IsList: true})
	for _, first := range []bool{true, false} {
		body := []byte{1, 0}
		for _, blobs := range []bool{first, !first} {
			if blobs {
				body = append(body, 1)
				body = append(body, binaryListPayloadFixture("Bytes", 2)...)
			} else {
				body = append(body, 2)
				body = append(body, binaryListPayloadFixture("Model", 3)...)
			}
		}
		if err := reg.ParseBinaryRequestInto(append(body, 0), &r); err != nil {
			t.Fatal(err)
		}
		values := binaryStreamParams(&r)
		if got, ok := values["bytes"].([][]byte); !ok || len(got) != 2 {
			t.Fatal(values)
		}
		if got, ok := values["models"].(BinaryMessages); !ok || len(got) != 3 {
			t.Fatal(values)
		}
		r.resetBinary()
		checkReleasedColumns(t, &r)
	}
}

func checkReleasedColumns(t *testing.T, r *Request) {
	t.Helper()
	if r.paramRefs != [inlineParams]payloadRef{} || r.BinaryParams() != nil {
		t.Fatal("request still owns decoded values")
	}
	for _, slot := range r.paramOverflow[:cap(r.paramOverflow)] {
		if slot.ref.data != nil {
			t.Fatal("retained value beyond inline slots")
		}
	}
}

func TestBinaryTypeGuardedViews(t *testing.T) {
	s := intsColumn.bind([]int64{1, 2})
	if flagsColumn.get(s) != nil || s.textValue() != "" || !s.decimalValue(&Request{}).IsZero() {
		t.Fatal("type mismatch exposed a view")
	}
	if v := intsColumn.get(s); len(v) != 2 || v[0] != 1 || v[1] != 2 || cap(v) != 2 {
		t.Fatal(v)
	}
}

func BenchmarkBinaryOwnedList(b *testing.B) {
	for _, kind := range []string{"Int", "Bytes", "Decimal", "Model"} {
		for _, count := range []int{0, 1, 128} {
			reg := slotRegistry(b, ParamMeta{Name: "items", Type: kind, FieldID: 1, IsList: true})
			body := collectionWire(kind, count)
			b.Run(fmt.Sprintf("%s/%d", kind, count), func(b *testing.B) {
				b.ReportAllocs()
				var owned *Request
				for b.Loop() {
					r, err := reg.ParseBinaryRequest(body)
					if err != nil {
						b.Fatal(err)
					}
					if kind == "Int" {
						v, e := r.ParamIntArray("items")
						if e != nil || len(v) != count {
							b.Fatal(e)
						}
					}
					owned = r
				}
				if owned == nil {
					b.Fatal("missing request")
				}
			})
		}
	}
}

func TestManualRequestInlineValues(t *testing.T) {
	names := make([]string, inlineParams)
	for i := range names {
		names[i] = fmt.Sprintf("p%d", i)
	}
	var r Request
	if got := testing.AllocsPerRun(100, func() {
		r.SetBinaryParams(names, len(names))
		for i := range names {
			r.SetParamSlot(i, "value")
		}
	}); got != 0 {
		t.Fatalf("constant manual parameter set allocates %g times", got)
	}
	other := r
	for i := range names {
		other.SetParamSlot(i, nil)
	}
	for _, name := range names {
		if got, err := r.ParamString(name); err != nil || got != "value" || !other.ParamIsNull(name) {
			t.Fatal(got, err)
		}
	}
}

func TestIndependentRepeatedBinaryLists(t *testing.T) {
	reg := slotRegistry(t, ParamMeta{Name: "a", Type: "Int", FieldID: 1, IsList: true}, ParamMeta{Name: "b", Type: "Int", FieldID: 2, IsList: true})
	body := []byte{1, 0, 1, 1, 2, 2, 1, 4, 0}
	var saved Request
	n := testing.AllocsPerRun(100, func() {
		var r Request
		if err := reg.ParseBinaryRequestInto(body, &r); err != nil {
			t.Fatal(err)
		}
		saved = r
	})
	if n > 2 {
		t.Fatalf("two one-element lists took %g allocations", n)
	}
	runtime.GC()
	a, err := saved.ParamIntArray("a")
	if err != nil || len(a) != 1 || a[0] != 1 || cap(a) != 1 {
		t.Fatal(a, err)
	}
	b, err := saved.ParamIntArray("b")
	if err != nil || len(b) != 1 || b[0] != 2 || cap(b) != 1 {
		t.Fatal(b, err)
	}
	a[0] = 80
	if b[0] != 2 {
		t.Fatal("shared element storage")
	}
}

func TestWideTypedParametersAcrossGC(t *testing.T) {
	for _, kind := range []string{"Int", "Duration", "Float", "Boolean", "Bytes", "String", "Decimal", "UUID", "JSON", "DateTime", "Model"} {
		meta := make([]ParamMeta, 64)
		wire := []byte{1, 0}
		for i := range meta {
			meta[i] = ParamMeta{Name: fmt.Sprintf("m%d", i), FieldID: i + 1, Type: kind, IsList: true}
			wire = append(wire, byte(i+1))
			wire = append(wire, binaryListPayloadFixture(kind, i%7)...)
		}
		reg := slotRegistry(t, meta...)
		var r Request
		if err := reg.ParseBinaryRequestInto(append(wire, 0), &r); err != nil {
			t.Fatal(err)
		}
		runtime.GC()
		values := binaryStreamParams(&r)
		for i, p := range meta {
			tail := reflect.ValueOf(values[p.Name])
			if tail.Kind() != reflect.Slice || tail.IsNil() || tail.Len() != i%7 {
				t.Fatalf("%s slot %d lost elements", kind, i)
			}
		}
		r.resetBinary()
		checkReleasedColumns(t, &r)
	}
}

func TestSingleDecimalSlotCopySurvivesReset(t *testing.T) {
	reg := slotRegistry(t, ParamMeta{Name: "price", FieldID: 1, Type: "Decimal"})
	var r Request
	if err := reg.ParseBinaryRequestInto([]byte{1, 0, 1, 2, '4', '2', 0}, &r); err != nil {
		t.Fatal(err)
	}
	before := r
	if err := reg.ParseBinaryRequestInto([]byte{1, 0, 1, 1, '7', 0}, &r); err != nil {
		t.Fatal(err)
	}
	if v, err := before.ParamDecimal("price"); err != nil || v.String() != "42" {
		t.Error(v, err)
	}
	if v, err := r.ParamDecimal("price"); err != nil || v.String() != "7" {
		t.Error(v, err)
	}
}
