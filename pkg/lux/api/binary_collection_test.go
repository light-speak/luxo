package api

import (
	"fmt"
	"math"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/codec"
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
