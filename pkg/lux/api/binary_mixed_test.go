package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/light-speak/luxo/pkg/lux/codec"
)

func TestBinaryTypedReuseAfterFailure(t *testing.T) {
	registry := slotRegistry(t, ParamMeta{Name: "value", FieldID: 3, Type: "Bytes", Nullable: true})
	var req Request
	prefix := codec.AppendPresent([]byte{1, 0, 3})
	body := codec.AppendBytes(prefix, []byte("retained"))
	for _, suffix := range [][]byte{nil, {3, 0, 0}, {0, 1}} {
		if err := registry.ParseBinaryRequestInto(append(bytes.Clone(body), 0), &req); err != nil {
			t.Fatal(err)
		}
		if err := registry.ParseBinaryRequestInto(append(bytes.Clone(body), suffix...), &req); err == nil {
			t.Fatal("accepted malformed body")
		}
		if req.HasParam("value") || req.BinaryRequest() != nil || req.BinaryParams() != nil {
			t.Fatal("exposed partial parameter after rejected frame")
		}
	}
}

func TestBinaryTypedMixedParameters(t *testing.T) {
	input := uuid.MustParse("12345678-1234-1234-1234-1234567890ab")
	when := time.Date(1, 1, 1, 0, 0, 0, 987654321, time.UTC)
	registry := slotRegistry(t,
		ParamMeta{Name: "text", Type: "String", FieldID: 10},
		ParamMeta{Name: "uid", Type: "UUID", FieldID: 4},
		ParamMeta{Name: "time", Type: "DateTime", FieldID: 6},
		ParamMeta{Name: "key", Type: "Int", FieldID: 2},
		ParamMeta{Name: "raw", Type: "JSON", FieldID: 3},
		ParamMeta{Name: "file", Type: "Bytes", FieldID: 5},
		ParamMeta{Name: "null", Type: "Int", FieldID: 7, Nullable: true},
		ParamMeta{Name: "active", Type: "Boolean", FieldID: 8},
		ParamMeta{Name: "role", Type: "Enum", FieldID: 9},
		ParamMeta{Name: "age", Type: "Duration", FieldID: 1},
		ParamMeta{Name: "price", Type: "Float", FieldID: 12},
		ParamMeta{Name: "input", Type: "Sealed", FieldID: 11, TypeName: "Input"},
	)
	items := map[string]any{"text": "café", "role": "ADMIN", "uid": input, "time": when, "key": int64(-9999), "raw": json.RawMessage("true"), "file": []byte{1, 2, 3}, "null": nil, "active": false, "age": time.Duration(-3), "price": 1.25, "input": BinaryMessage{5, 0}}
	body, err := EncodeBinaryRequest(1, nil, items, registry.ParamOrder("read"))
	if err != nil {
		t.Fatal(err)
	}
	var req Request
	if err = registry.ParseBinaryRequestInto(body, &req); err != nil {
		t.Fatal(err)
	}
	if got := binaryStreamParams(&req); !reflect.DeepEqual(got, items) {
		t.Fatalf("stream params %#v", got)
	}
	if got, err := req.ParamUUID("uid"); err != nil || got != input {
		t.Fatal(got, err)
	}
	if got, err := req.ParamUUIDArray("uid"); err != nil || len(got) != 1 || got[0] != input {
		t.Fatal(got, err)
	}
	if got, err := req.ParamDateTime("time"); err != nil || got != when {
		t.Fatal(got, err)
	}
	if got, err := req.ParamBytes("file"); err != nil || cap(got) != len(got) {
		t.Fatalf("file cap=%d len=%d err=%v", cap(got), len(got), err)
	}
	if _, err := req.ParamBytes("raw"); err == nil {
		t.Fatal("accepted JSON as Bytes")
	}
	if _, err := req.ParamUUID("file"); err == nil {
		t.Fatal("accepted Bytes as UUID")
	}
	if _, _, err := req.ParamMessage("file", false, true); err == nil {
		t.Fatal("accepted Bytes as message")
	}
	if _, _, err := req.ParamMessageArray("input", false, true); err == nil {
		t.Fatal("accepted message as list")
	}
	req.SetParamSlot(3, int64(25))
	if got, err := req.ParamIntArray("key"); err != nil || !reflect.DeepEqual(got, []int64{-9999, 25}) {
		t.Fatal(got, err)
	}
	req.SetParamSlot(5, nil)
	if _, err := req.ParamBytes("file"); err == nil || !req.ParamIsNull("file") {
		t.Fatal("retained native range after explicit null")
	}
	req.SetParamSlot(5, []byte("new"))
	if got, err := req.ParamBytes("file"); err != nil || string(got) != "new" {
		t.Fatal(got, err)
	}
}

func TestBinaryTypedWideParameters(t *testing.T) {
	meta, values := binaryIDParameters(19, false)
	meta[15].Nullable = true
	meta[16].Nullable = true
	meta[17].Type = "Bytes"
	meta[18].Type = "String"
	values["p15"] = int64(math.MaxInt64)
	values["p16"] = int64(math.MinInt64)
	values["p17"] = []byte("end")
	values["p18"] = "last"
	registry := slotRegistry(t, meta...)
	var req Request
	for _, nulls := range []bool{false, true} {
		if nulls {
			values["p15"], values["p16"] = nil, nil
		}
		body, err := EncodeBinaryRequest(1, nil, values, meta)
		if err != nil {
			t.Fatal(err)
		}
		if err := registry.ParseRPCRequestInto(body, &req); err != nil {
			t.Fatal(err)
		}
		if got := binaryStreamParams(&req); !reflect.DeepEqual(got, values) {
			t.Fatalf("got %#v", got)
		}
		if req.ParamIsNull("p16") != nulls || req.ParamIsNull("p15") != nulls {
			t.Fatal("null state at inline boundary")
		}
		if got, err := req.ParamString("p18"); err != nil || got != "last" {
			t.Fatal(got, err)
		}
		if got, err := req.ParamBytes("p17"); err != nil || string(got) != "end" {
			t.Fatal(got, err)
		}
		req.SetParamSlot(17, int64(-17))
		if got, err := req.ParamInt("p17"); err != nil || got != -17 {
			t.Fatal(got, err)
		}
	}
	req.SetBinaryParams([]string{"page", "pageSize"}, 2)
	req.SetParamSlot(0, int64(4))
	req.SetParamSlot(1, int64(8))
	req.applyBinaryListParams()
	if req.Page != 4 || req.PageSize != 8 || req.HasParam("p17") {
		t.Fatal("unexpected page settings after reuse")
	}
}

func BenchmarkBinaryTextParams(b *testing.B) {
	for _, count := range []int{1, 4, 16, 17} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			meta, values := binaryIDParameters(count, false)
			for i := range meta {
				meta[i].Type = "String"
				values[meta[i].Name] = "東京"
			}
			registry := slotRegistry(b, meta...)
			body, err := EncodeBinaryRequest(1, nil, values, meta)
			if err != nil {
				b.Fatal(err)
			}
			var req Request
			b.ReportAllocs()
			for b.Loop() {
				if err := registry.ParseBinaryRequestInto(body, &req); err != nil {
					b.Fatal(err)
				}
				if got, err := req.ParamString(meta[count-1].Name); err != nil || got != "東京" {
					b.Fatal(got, err)
				}
			}
		})
	}
}
