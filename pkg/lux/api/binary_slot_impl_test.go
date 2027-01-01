package api

import (
	"bytes"
	"encoding/json"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/lux/schema"
)

func TestBinaryVeryWideByteRanges(t *testing.T) {
	for _, kind := range []paramKind{paramBytes, paramJSON, paramMessage} {
		var r Request
		r.SetBinaryParams([]string{"value"}, 1)
		payload := []byte("123456")
		r.setRange(0, kind, math.MaxUint32+1, payload[:3])
		switch kind {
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
	if len(req.paramObjects.rest) > 1 {
		t.Fatalf("retained %d surplus entries", len(req.paramObjects.rest)-1)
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
		req.setNative(inlineParams, paramInt, 34, 0)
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
	if req.paramSlots[0] != nil || req.paramObjects != nil {
		t.Fatal("binary data in dynamic slots")
	}
	req.SetBinaryParams([]string{"raw"}, 1)
	req.setRange(0, paramBytes, math.MaxUint32+1, []byte{4})
	if req.paramSlots[0] != nil || req.paramObjects != nil {
		t.Fatal("wide range in a dynamic slot")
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
