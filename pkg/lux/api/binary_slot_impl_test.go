package api

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

func TestBinaryViewsBoundCapacity(t *testing.T) {
	for _, kind := range []column[byte]{byteView, jsonView, messageView} {
		var r Request
		r.SetBinaryParams([]string{"value"}, 1)
		payload := []byte("123456")
		r.storeNative(0, kind.bind(payload[:3]))
		switch paramKind(kind) {
		case paramBytes:
			v, err := r.ParamBytes("value")
			if err != nil || !bytes.Equal(v, payload[:3]) || cap(v) != 3 {
				t.Fatal(v, err)
			}
		case paramJSON:
			v, err := r.ParamRawJSON("value")
			if err != nil || !bytes.Equal(v, json.RawMessage("123")) || cap(v) != 3 {
				t.Fatal(v, err)
			}
		case paramMessage:
			v, ok, err := r.ParamMessage("value", false, false)
			if err != nil || !ok || !bytes.Equal(v, payload[:3]) || cap(v) != 3 {
				t.Fatal(v, ok, err)
			}
		}
	}
}

func TestManualSlotsRetainBoundedStorage(t *testing.T) {
	var req Request
	req.SetBinaryParams([]string{"one", "two", "three"}, 3)
	req.SetParamSlot(0, 1.25)
	req.SetParamSlot(1, int64(-1))
	req.SetParamSlot(2, time.Second)
	for i := range 200 {
		req.SetParamSlot(1, nil)
		req.SetParamSlot(1, nil)
		if !req.HasParam("two") || !req.ParamIsNull("two") {
			t.Fatal("lost null")
		}
		req.SetParamSlot(1, int64(-i))
		if v, err := req.ParamInt("two"); err != nil || v != int64(-i) {
			t.Fatal(v, err)
		}
	}
	if slices.Contains(req.paramKinds[:], paramExtraObject) {
		t.Fatal("numeric setters allocated an object spill")
	}
	req.SetParamSlot(0, nil)
	req.SetParamSlot(2, 2*time.Second)
	req.SetParamSlot(0, 3.5)
	if got, err := req.ParamDuration("three"); err != nil || got != 2*time.Second {
		t.Fatal(got, err)
	}
	if got, err := req.ParamFloat("one"); err != nil || got != 3.5 {
		t.Fatal(got, err)
	}
}

func TestSetBinaryParamsClearsUnnamedSlots(t *testing.T) {
	var r Request
	r.SetParamSlot(0, int64(123))
	r.SetBinaryParams([]string{"id"}, 1)
	if r.HasParam("id") {
		t.Fatal("an unnamed value became a named parameter")
	}
}

func TestWarmWideParameterStorage(t *testing.T) {
	r, meta, wire := requiredFixture(t, 256, false)
	var req Request
	allocs := testing.AllocsPerRun(50, func() {
		if err := r.ParseRPCRequestInto(wire, &req); err != nil {
			t.Fatal(err)
		}
		if n, err := req.ParamInt(meta[255].Name); err != nil || n != 1255 {
			t.Fatal(n, err)
		}
	})
	if allocs != 0 {
		t.Fatalf("%g allocations for a warmed 256-parameter request", allocs)
	}
	if err := r.ParseRPCRequestInto(requiredWire(meta, 255), &req); err == nil || req.HasParam(meta[255].Name) {
		t.Fatal("stale last value")
	}
}

func TestRecycledParameterStorageLimit(t *testing.T) {
	var req Request
	for _, size := range []int{1, maxRetainedSlots, maxRetainedSlots + 1} {
		req.allocateParamOverflow(inlineParams + size)
		req.setNative(inlineParams, paramInt, 34)
		req.resetBinary()
		if len(req.paramOverflow) != 0 || (cap(req.paramOverflow) > 0) != (size <= maxRetainedSlots) {
			t.Fatal(size, cap(req.paramOverflow))
		}
		req.allocateParamOverflow(inlineParams + size)
		if req.paramPresent(inlineParams) {
			t.Fatal("retained stale slot")
		}
	}
}

func TestBinaryValuesStayTyped(t *testing.T) {
	params := []ParamMeta{
		{Name: "a", FieldID: 1, Type: "Int", IsList: true},
		{Name: "b", FieldID: 2, Type: "Decimal"},
		{Name: "c", FieldID: 3, Type: "UUID", IsList: true},
	}
	body := []byte{1, 0, 1, 1, 2, 2, 2, '4', '2', 3, 0, 0}
	reg := slotRegistry(t, params...)
	var req Request
	if err := reg.ParseRPCRequestInto(body, &req); err != nil {
		t.Fatal(err)
	}
	if req.paramSlots[0] != nil || slices.Contains(req.paramKinds[:], paramExtraObject) {
		t.Fatal("binary data in dynamic slots")
	}
	req.SetBinaryParams([]string{"raw"}, 1)
	req.storeNative(0, byteView.bind([]byte{4}))
	if req.paramSlots[0] != nil || slices.Contains(req.paramKinds[:], paramExtraObject) {
		t.Fatal("byte span in a dynamic slot")
	}
}

func TestUnknownTypedList(t *testing.T) {
	_, _, err := readBinaryParam([]byte{0}, 0, ParamMeta{Type: "Missing", IsList: true})
	if err == nil {
		t.Fatal("read list with no decoder")
	}
}

// The size class includes an eight-byte allocation header on 64-bit Go.
func TestBinaryRequestAllocationClass(t *testing.T) {
	if size := reflect.TypeFor[Request]().Size(); size > 568 {
		t.Fatalf("Request is %d bytes, exceeds the existing 576-byte allocation class", size)
	}
}

func TestBinaryRequiredPlanFollowsSchemaReplacement(t *testing.T) {
	registry := slotRegistry(t, ParamMeta{Name: "limit", FieldID: 1, Type: "Int"})
	frame := []byte{1, 0, 0}
	for _, optional := range []bool{true, false, true} {
		s := schema.New()
		s.RegisterAPI(&schema.API{ID: 1, Name: "read", Params: []schema.Param{
			{ID: 1, Name: "limit", Type: schema.FieldInt, HasDefault: optional},
		}})
		if err := registry.SetSchema(s); err != nil {
			t.Fatal(err)
		}
		if registry.binaryPlans[1].checkRequired == optional {
			t.Fatal("stale required-argument plan")
		}
		var req Request
		if err := registry.ParseBinaryRequestInto(frame, &req); (err == nil) != optional {
			t.Fatal(optional, err)
		}
	}
}

func TestManualRequestCopyIsolatesSlotWrites(t *testing.T) {
	var original Request
	original.SetBinaryParams([]string{"x", "y", "z", "uid", "tags", "duration", "delta", "flag", "rest"}, 9)
	original.SetParamSlot(0, true)
	original.SetParamSlot(1, 1.25)
	original.SetParamSlot(2, "red")
	original.SetParamSlot(3, []byte{1, 2})
	original.SetParamSlot(4, []string{"first"})
	original.SetParamSlot(5, time.Second)
	original.SetParamSlot(6, int64(-1000000))
	original.SetParamSlot(7, true)
	clone := original
	clone.SetParamSlot(0, false)
	clone.SetParamSlot(1, 2.5)
	clone.SetParamSlot(2, "green")
	clone.SetParamSlot(3, nil)
	clone.SetParamSlot(4, "second")
	clone.SetParamSlot(5, 2*time.Second)
	clone.SetParamSlot(6, nil)
	clone.SetParamSlot(7, false)
	clone.SetParamSlot(8, "added")
	checkManualOriginal(t, &original)
	if original.HasParam("rest") || !clone.ParamIsNull("uid") || !clone.ParamIsNull("delta") {
		t.Fatal("presence changed")
	}
	if v, err := clone.ParamStringArray("z"); err != nil || len(v) != 2 || v[1] != "green" {
		t.Fatal(v, err)
	}
	original.SetParamSlot(3, []byte{3})
	clone.SetParamSlot(3, []byte{4})
	if v, err := original.ParamBytes("uid"); err != nil || !bytes.Equal(v, []byte{3}) {
		t.Fatal(v, err)
	}
}

func checkManualOriginal(t *testing.T, original *Request) {
	t.Helper()
	if x, err := original.ParamBool("x"); err != nil || !x {
		t.Errorf("first slot %v, %v", x, err)
	}
	if y, err := original.ParamFloat("y"); err != nil || y != 1.25 {
		t.Errorf("overwritten float %v, %v", y, err)
	}
	if z, err := original.ParamString("z"); err != nil || z != "red" {
		t.Errorf("overwritten text %q, %v", z, err)
	}
	if v, err := original.ParamBytes("uid"); err != nil || !bytes.Equal(v, []byte{1, 2}) {
		t.Errorf("cleared bytes %v, %v", v, err)
	}
	if v, err := original.ParamStringArray("tags"); err != nil || len(v) != 1 || v[0] != "first" {
		t.Errorf("changed array %v, %v", v, err)
	}
	if v, err := original.ParamDuration("duration"); err != nil || v != time.Second {
		t.Errorf("changed duration %v, %v", v, err)
	}
	if v, err := original.ParamInt("delta"); err != nil || v != -1000000 {
		t.Errorf("changed int %v, %v", v, err)
	}
	if v, err := original.ParamBool("flag"); err != nil || !v {
		t.Errorf("changed bool %v, %v", v, err)
	}
}

func BenchmarkManualRequestSlots(b *testing.B) {
	names := []string{"x", "y", "z", "w", "u"}
	b.Run("numeric", func(b *testing.B) {
		var r Request
		b.ReportAllocs()
		for b.Loop() {
			r.SetBinaryParams(names, 5)
			r.SetParamSlot(0, true)
			r.SetParamSlot(1, 1.25)
			r.SetParamSlot(2, int64(1000000))
			r.SetParamSlot(3, time.Second)
			r.SetParamSlot(4, false)
		}
	})
	b.Run("objects", func(b *testing.B) {
		var r Request
		b.ReportAllocs()
		for b.Loop() {
			r.SetBinaryParams(names, 5)
			r.SetParamSlot(0, "first")
			r.SetParamSlot(1, "second")
			r.SetParamSlot(2, "third")
			r.SetParamSlot(3, "fourth")
			r.SetParamSlot(4, "fifth")
		}
	})
}

func TestManualReplaceReleasesData(t *testing.T) {
	for _, index := range []int{0, 1, inlineParams} {
		for _, replacement := range []any{true, nil, []byte{3}} {
			meta, _ := binaryIDParameters(inlineParams+2, false)
			meta[index].Type = "String"
			body, err := codec.AppendString([]byte{1, 0, byte(index + 1)}, "original")
			if err != nil {
				t.Fatal(err)
			}
			var r Request
			if err := slotRegistry(t, meta...).ParseBinaryRequestInto(append(body, 0), &r); err != nil {
				t.Fatal(err)
			}
			prior := r.native(index).ref.data
			if prior == nil {
				t.Fatal("missing test precondition")
			}
			r.SetParamSlot(index, replacement)
			if got := r.paramValue(index); !reflect.DeepEqual(got, replacement) {
				t.Errorf("slot %d got %#v, want %#v", index, got, replacement)
			}
			if r.native(index).ref.data == prior {
				t.Errorf("slot %d retained prior text after replacement by %T", index, replacement)
			}
		}
	}
}

func TestOwnedRequestCopyKeepsOverflow(t *testing.T) {
	meta, _ := binaryIDParameters(17, false)
	reg := slotRegistry(t, meta...)
	wire := []byte{1, 0, 17, 84, 0}
	req, err := reg.ParseBinaryRequest(wire)
	if err != nil {
		t.Fatal(err)
	}
	other := *req
	if err := reg.ParseBinaryRequestInto([]byte{1, 0, 17, 14, 0}, &other); err != nil {
		t.Fatal(err)
	}
	if v, err := req.ParamInt("p16"); err != nil || v != 42 {
		t.Error(v, err)
	}
	if v, err := other.ParamInt("p16"); err != nil || v != 7 {
		t.Error(v, err)
	}
}

func TestManualRequestCopyKeepsOverflow(t *testing.T) {
	names := make([]string, 17)
	names[16] = "value"
	var req Request
	req.SetBinaryParams(names, len(names))
	req.SetParamSlot(0, "first")
	req.SetParamSlot(16, "wide")
	other := req
	other.SetParamSlot(16, nil)
	if v, err := req.ParamString("value"); err != nil || v != "wide" || !other.ParamIsNull("value") {
		t.Error(v, err)
	}
}

func TestManualFastRepeatedTypes(t *testing.T) {
	r := Request{}
	r.SetBinaryParams([]string{"opt", "tags", "numbers", "duration", "changed"}, 5)
	r.SetParamSlot(0, false)
	r.SetParamSlot(1, "a")
	r.SetParamSlot(2, int64(4))
	r.SetParamSlot(3, time.Second)
	r.SetParamSlot(4, true)
	r.SetParamSlot(4, false)
	r.SetParamSlot(3, 2*time.Second)
	r.SetParamSlot(2, int64(5))
	r.SetParamSlot(1, "b")
	if v, e := r.ParamBool("changed"); e != nil || v {
		t.Error(v, e)
	}
	if v, e := r.ParamDuration("duration"); e != nil || v != 2*time.Second {
		t.Error(v, e)
	}
	if v, e := r.ParamIntArray("numbers"); e != nil || !reflect.DeepEqual(v, []int64{4, 5}) {
		t.Error(v, e)
	}
	if v, e := r.ParamStringArray("tags"); e != nil || !reflect.DeepEqual(v, []string{"a", "b"}) {
		t.Error(v, e)
	}
}

func TestManualStructuredInputs(t *testing.T) {
	const first = "message"
	const second = "messages"
	for _, reverse := range []bool{false, true} {
		var r Request
		r.SetBinaryParams([]string{first, second}, 2)
		message := BinaryMessage{1, 0}
		messages := BinaryMessages{{0}, {1, 0}}
		if reverse {
			r.SetParamSlot(1, messages)
			r.SetParamSlot(0, message)
		} else {
			r.SetParamSlot(0, message)
			r.SetParamSlot(1, messages)
		}
		if got, set, err := r.ParamMessage(first, false, false); err != nil || !set || !bytes.Equal(got, message) {
			t.Fatal(got, set, err)
		}
		if got, set, err := r.ParamMessageArray(second, false, false); err != nil || !set || !reflect.DeepEqual(got, messages) {
			t.Fatal(got, set, err)
		}
		before := r
		r.SetParamSlot(0, nil)
		r.SetParamSlot(1, nil)
		if !r.ParamIsNull(first) || !r.ParamIsNull(second) || before.ParamIsNull(first) || before.ParamIsNull(second) {
			t.Fatal("copy lost its manual values")
		}
	}
}

func TestExplicitSetterReleasesInlineDecimal(t *testing.T) {
	reg := slotRegistry(t, ParamMeta{Name: "a", FieldID: 1, Type: "Decimal"}, ParamMeta{Name: "b", FieldID: 2, Type: "Decimal"})
	for _, v := range []any{nil, true} {
		var r Request
		if err := reg.ParseBinaryRequestInto([]byte{1, 0, 1, 2, '4', '2', 2, 1, '9', 0}, &r); err != nil {
			t.Fatal(err)
		}
		r.SetParamSlot(0, v)
		if !reflect.ValueOf(r.decimal).IsZero() {
			t.Fatal("replaced Decimal retained its arbitrary precision storage")
		}
		if got, err := r.ParamDecimal("b"); err != nil || got.String() != "9" {
			t.Fatal(got, err)
		}
	}
}
