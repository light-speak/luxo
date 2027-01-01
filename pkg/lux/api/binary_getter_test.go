package api

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/errors"
)

func TestBinaryGetterNativeSlotsAcrossReuse(t *testing.T) {
	params := make([]ParamMeta, 2*inlineParams+1)
	for i := range params {
		params[i] = ParamMeta{Name: strconv.Itoa(i), Type: "JSON", IsList: true, Nullable: true, FieldID: i + 1}
	}
	params[0].Type, params[0].IsList = "Bytes", false
	params[1].Type = "Float"
	registry := slotRegistry(t, params...)
	small := params[:inlineParams+1]
	if err := registry.Register("small", 2); err != nil {
		t.Fatal(err)
	}
	if err := registry.RegisterParams("small", small); err != nil {
		t.Fatal(err)
	}
	first := mustEncodeBinaryRequest(t, 2, nil, map[string]any{"0": []byte{2}}, small)
	full := mustEncodeBinaryRequest(t, 1, nil, map[string]any{
		"0": []byte{9, 1}, "1": []float64{-1.5}, "15": []json.RawMessage{},
		"16": []json.RawMessage{json.RawMessage("null"), json.RawMessage("12345678901234567890")},
		"17": nil, "32": []json.RawMessage{json.RawMessage("true")},
	}, params)
	empty := mustEncodeBinaryRequest(t, 1, nil, map[string]any{"0": []byte{}, "17": []json.RawMessage{}}, params)

	req := GetRequest()
	defer PutRequest(req)
	parse := func(wire []byte) {
		t.Helper()
		if err := registry.ParseBinaryRequestInto(wire, req); err != nil {
			t.Fatal(err)
		}
	}
	parse(first)
	assertBinaryGetterBytes(t, req, "0", []byte{2})
	assertBinaryGetterFailure(t, req, "16", "missing", (*Request).ParamRawJSONArray)

	parse(full)
	assertBinaryGetterBytes(t, req, "0", []byte{9, 1})
	if values, err := req.ParamFloatArray("1"); err != nil || !slices.Equal(values, []float64{-1.5}) || len(values) != cap(values) {
		t.Fatalf("float list: %v, %v", values, err)
	}
	assertBinaryGetterDocuments(t, req, "15")
	documents := assertBinaryGetterDocuments(t, req, "16", "null", "12345678901234567890")
	assertBinaryGetterDocuments(t, req, "32", "true")
	assertBinaryGetterFailure(t, req, "16", "invalid binary parameter type", (*Request).ParamBytes)
	assertBinaryGetterFailure(t, req, "1", "invalid binary parameter type", (*Request).ParamRawJSONArray)
	assertBinaryGetterFailure(t, req, "17", "invalid binary parameter type", (*Request).ParamRawJSONArray)
	assertBinaryGetterFailure(t, req, "18", "missing", (*Request).ParamRawJSONArray)
	if !req.HasParam("17") || !req.ParamIsNull("17") || req.HasParam("18") || req.ParamIsNull("18") {
		t.Fatal("null and empty slots must be distinguishable")
	}
	if got := testing.AllocsPerRun(100, func() {
		if blob, err := req.ParamBytes("0"); err != nil || len(blob) != 2 || blob[0] != 9 {
			t.Fatal("bytes read failed")
		}
		if docs, err := req.ParamRawJSONArray("16"); err != nil || len(docs) != 2 || string(docs[1]) != "12345678901234567890" {
			t.Fatal("document list read failed")
		}
	}); got != 0 {
		t.Fatalf("binary reads allocated %v times", got)
	}

	parse(empty)
	assertBinaryGetterBytes(t, req, "0", []byte{})
	assertBinaryGetterDocuments(t, req, "17")
	assertBinaryGetterFailure(t, req, "16", "missing", (*Request).ParamRawJSONArray)
	assertBinaryGetterFailure(t, req, "32", "missing", (*Request).ParamRawJSONArray)
	if string(documents[1]) != "12345678901234567890" {
		t.Fatal("request reuse modified a previously returned list")
	}
}

func TestBinaryGetterManualSlicesKeepCallerStorage(t *testing.T) {
	names := make([]string, inlineParams+1)
	for i := range names {
		names[i] = strconv.Itoa(i)
	}
	var req Request
	req.SetBinaryParams(names, len(names))
	for _, index := range []int{0, inlineParams - 1, inlineParams} {
		values := make([]float64, 1, 4)
		values[0] = float64(index) + 0.5
		req.SetParamSlot(index, values)
		name := names[index]
		got, err := req.ParamFloatArray(name)
		if err != nil || len(got) != len(values) || cap(got) != cap(values) || &got[0] != &values[0] {
			t.Fatalf("slot %d: got %v (cap %d), err %v", index, got, cap(got), err)
		}
		assertBinaryGetterFailure(t, &req, name, "invalid binary parameter type", (*Request).ParamBoolArray)
		allocations := testing.AllocsPerRun(50, func() {
			got, err = req.ParamFloatArray(name)
		})
		if allocations != 0 || err != nil || len(got) != 1 || got[0] != values[0] {
			t.Fatalf("slot %d: got %v, err %v, %g allocs", index, got, err, allocations)
		}
	}
}

func TestBinaryGetterManualSlotsPreserveTypedNil(t *testing.T) {
	names := make([]string, inlineParams+2)
	for i := range names {
		names[i] = strconv.Itoa(i)
	}
	var req Request
	req.SetBinaryParams(names, len(names))
	req.SetParamSlot(15, []float64(nil))
	req.SetParamSlot(0, []byte(nil))
	req.SetParamSlot(16, []json.RawMessage(nil))
	req.SetParamSlot(17, []json.RawMessage{json.RawMessage("1")})

	assertBinaryGetterTypedNil(t, &req, "15", (*Request).ParamFloatArray)
	assertBinaryGetterTypedNil(t, &req, "0", (*Request).ParamBytes)
	assertBinaryGetterTypedNil(t, &req, "16", (*Request).ParamRawJSONArray)
	assertBinaryGetterDocuments(t, &req, "17", "1")
	assertBinaryGetterFailure(t, &req, "16", "invalid binary parameter type", (*Request).ParamBytes)
	assertBinaryGetterFailure(t, &req, "14", "missing", (*Request).ParamFloatArray)

	clone := req
	clone.SetParamSlot(15, nil)
	clone.SetParamSlot(16, []json.RawMessage{})
	if !clone.ParamIsNull("15") {
		t.Fatal("untyped nil must mark a slot as null")
	}
	assertBinaryGetterFailure(t, &clone, "15", "invalid binary parameter type", (*Request).ParamFloatArray)
	assertBinaryGetterDocuments(t, &clone, "16")
	assertBinaryGetterTypedNil(t, &req, "15", (*Request).ParamFloatArray)
	assertBinaryGetterTypedNil(t, &req, "16", (*Request).ParamRawJSONArray)

	req.SetBinaryParams([]string{"new", "new"}, 2)
	req.SetParamSlot(0, []byte{3})
	req.SetParamSlot(1, []byte{4})
	assertBinaryGetterBytes(t, &req, "new", []byte{3})
	assertBinaryGetterFailure(t, &req, "16", "missing", (*Request).ParamRawJSONArray)
}

func assertBinaryGetterBytes(t *testing.T, req *Request, name string, want []byte) {
	t.Helper()
	got, err := req.ParamBytes(name)
	if err != nil || got == nil || !bytes.Equal(got, want) || len(got) != cap(got) {
		t.Fatalf("%s: bytes %v, cap=%d, err=%v; want %v", name, got, cap(got), err, want)
	}
}

func assertBinaryGetterDocuments(t *testing.T, req *Request, name string, want ...string) []json.RawMessage {
	t.Helper()
	got, err := req.ParamRawJSONArray(name)
	if err != nil || got == nil || len(got) != len(want) || len(got) != cap(got) {
		t.Fatalf("%s: documents %q, cap=%d, err=%v; want %q", name, got, cap(got), err, want)
	}
	for i, document := range got {
		if string(document) != want[i] || len(document) != cap(document) {
			t.Fatalf("%s[%d]: %q, cap=%d; want %q", name, i, document, cap(document), want[i])
		}
	}
	return got
}

func assertBinaryGetterFailure[T any](t *testing.T, req *Request, name, detail string, read func(*Request, string) ([]T, error)) {
	t.Helper()
	got, err := read(req, name)
	appErr, ok := err.(*errors.AppError)
	if got != nil || !ok || appErr.Code != 400 || appErr.Data != (errors.ParamError{Param: name, Error: detail}) {
		t.Fatalf("%s: got %v with error %#v; want %q", name, got, err, detail)
	}
}

func assertBinaryGetterTypedNil[T any](t *testing.T, req *Request, name string, read func(*Request, string) ([]T, error)) {
	t.Helper()
	got, err := read(req, name)
	if got != nil || err != nil || !req.HasParam(name) || req.ParamIsNull(name) {
		t.Fatalf("%s: got %v, %v; want a present, typed nil", name, got, err)
	}
}

func TestBinaryGetterNamesUseContent(t *testing.T) {
	const full = "sampleReadings"
	names := []string{full[:6], full, full[:7]}
	var r Request
	r.SetBinaryParams(names, len(names))
	for i := range names {
		r.SetParamSlot(i, []float64{float64(i)})
	}
	for i, key := range names {
		for _, name := range []string{key, strings.Clone(key)} {
			got, err := r.ParamFloatArray(name)
			if err != nil || len(got) != 1 || got[0] != float64(i) {
				t.Fatalf("%q: got %v, %v", name, got, err)
			}
		}
	}
	for _, key := range []string{full[:5], full[:9], full + "2", ""} {
		assertBinaryGetterFailure(t, &r, key, "missing", (*Request).ParamFloatArray)
	}
}

func TestBinaryGetterStreamValuesAndRepeatedSlots(t *testing.T) {
	names := make([]string, inlineParams+1)
	for i := range names {
		names[i] = strconv.Itoa(i)
	}
	var r Request
	r.SetBinaryParams(names, len(names))
	const first = inlineParams - 1
	r.SetParamSlot(first, int64(256))
	r.SetParamSlot(0, int64(257))
	r.SetParamSlot(1, []float64(nil))
	r.SetParamSlot(2, nil)
	r.SetParamSlot(inlineParams, int64(258))

	fields := binaryStreamParams(&r)
	if len(fields) != 5 || fields[names[first]] != int64(256) || fields["0"] != int64(257) || fields[names[inlineParams]] != int64(258) {
		t.Fatalf("stream parameters: %v", fields)
	}
	if value, ok := fields["1"].([]float64); !ok || value != nil {
		t.Fatalf("typed nil: %#v", fields["1"])
	}
	if value, present := fields["2"]; !present || value != nil {
		t.Fatalf("explicit null: %v", fields)
	}
	for i, index := range []int{first, 0, inlineParams} {
		r.SetParamSlot(index, int64(500+i))
		got, err := r.ParamIntArray(names[index])
		want := []int64{int64(256 + i), int64(500 + i)}
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("slot %d: got %v, %v; want %v", index, got, err, want)
		}
	}
}

// Mix single- and multi-byte IDs independently of the inline storage boundary.
func TestBinaryGetterIntegerBoundaries(t *testing.T) {
	meta, _ := binaryIDParameters(inlineParams+3, false)
	meta[0].FieldID = 127
	meta[inlineParams].FieldID = 128
	meta[inlineParams+1].FieldID = codec.MaxParameterID
	meta[inlineParams+2].Nullable = true
	reg := slotRegistry(t, meta...)
	body := []byte{1, 0}
	for _, i := range []int{inlineParams, 0, inlineParams + 1} {
		body = codec.AppendVarint(body, uint64(meta[i].FieldID))
		body = codec.AppendSvarint(body, int64(i)-1_000_000)
	}
	body = append(body, byte(meta[inlineParams+2].FieldID), 0)
	var req Request
	for _, tail := range [][]byte{{0}, {0x80, 0}} {
		if err := reg.ParseBinaryRequestInto(append(body, tail...), &req); err != nil {
			t.Fatal(err)
		}
		for _, i := range []int{0, inlineParams, inlineParams + 1} {
			if got, err := req.ParamInt(strings.Clone(meta[i].Name)); err != nil || got != int64(i)-1_000_000 {
				t.Fatal(i, got, err)
			}
		}
		for _, key := range []string{"absent", meta[1].Name, meta[inlineParams+2].Name} {
			if _, err := req.ParamInt(key); err == nil {
				t.Fatalf("unexpected integer for %s", key)
			}
		}
	}
	for _, tail := range [][]byte{nil, {0, 1}, {0x80}, {127, 2, 0}, {0xff, 0, 2, 0}} {
		if err := reg.ParseBinaryRequestInto(append(body, tail...), &req); err == nil {
			t.Fatalf("accepted malformed or duplicate field: %x", tail)
		}
	}
	req.SetBinaryParams(reg.ParamNames("read"), len(meta))
	for _, i := range []int{0, 1, inlineParams} {
		req.SetParamSlot(i, int64(1_000_000+i))
		if got, err := req.ParamInt(meta[i].Name); err != nil || got != int64(1_000_000+i) {
			t.Fatal(i, got, err)
		}
		if values, err := req.ParamIntArray(meta[i].Name); err != nil || !slices.Equal(values, []int64{int64(1_000_000 + i)}) {
			t.Fatal(i, values, err)
		}
	}
}

// Field IDs and the zero terminator accept non-minimal varints. Once
// decoded, the same ID cannot occur twice with different wire widths.
func TestBinaryFieldIDWidths(t *testing.T) {
	for _, id := range []int{1, 127, 128, 16383, 16384, codec.MaxParameterID} {
		reg := slotRegistry(t, ParamMeta{FieldID: id, Name: "value", Type: "Int"})
		canonical := codec.AppendVarint(nil, uint64(id))
		extended := slices.Clone(canonical)
		extended[len(extended)-1] |= 0x80
		extended = append(extended, 0)
		var req Request
		for _, encoded := range [][]byte{canonical, extended} {
			body := append([]byte{1, 0}, encoded...)
			body = codec.AppendSvarint(body, -1_000_000)
			if err := reg.ParseBinaryRequestInto(append(body, 0x80, 0), &req); err != nil {
				t.Fatalf("field %d (%x): %v", id, encoded, err)
			}
			if v, err := req.ParamInt("value"); err != nil || v != -1_000_000 {
				t.Fatalf("field %d (%x): got %d, %v", id, encoded, v, err)
			}
			for _, invalid := range []struct {
				tail []byte
				want string
			}{
				{append(slices.Clone(canonical), 2, 0), "duplicate param field ID"},
				{[]byte{0x80}, "truncated param field ID"},
				{[]byte{0x80, 0, 1}, "trailing bytes after param terminator"},
			} {
				err := reg.ParseBinaryRequestInto(append(body, invalid.tail...), &req)
				if err == nil || !strings.Contains(err.Error(), invalid.want) || req.HasParam("value") {
					t.Fatalf("field %d (%x) followed by %x: %v", id, encoded, invalid.tail, err)
				}
			}
		}
	}
}
