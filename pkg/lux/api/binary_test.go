package api

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/testutil"
	"time"

	"github.com/google/uuid"
	"github.com/light-speak/luxo/pkg/lux"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/errors"
	"github.com/light-speak/luxo/pkg/lux/jsonutil"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/shopspring/decimal"
)

func TestEncodeTypedBooleanArray(t *testing.T) {
	meta := ParamMeta{Name: "active", Type: "Boolean", FieldID: 2, IsList: true, Nullable: true}
	value, present, err := decodeJSONTypedParam([]byte("[ true,\nfalse, true ]"), meta)
	if !present || err != nil || !reflect.DeepEqual(value, []bool{true, false, true}) {
		t.Fatalf("decoded %T %v, present=%v, err=%v", value, value, present, err)
	}
	enc := codec.NewEncoder(make([]byte, 0, 16))
	allocs := testing.AllocsPerRun(100, func() {
		enc.Reset()
		err = encodeBinaryParam(&enc, meta, value)
	})
	if err != nil || !bytes.Equal(enc.Bytes(), []byte{2, 1, 3, 1, 0, 1}) || allocs != 0 {
		t.Fatalf("typed bool list: encoded %x with %v allocations, err=%v", enc.Bytes(), allocs, err)
	}
	enc.Reset()
	if err := encodeBinaryListValue(&enc, meta, make([]bool, codec.MaxArrayElements+1)); err == nil || len(enc.Bytes()) != 0 {
		t.Fatalf("oversized bool list: encoded %d bytes, err=%v", len(enc.Bytes()), err)
	}
}

func TestBooleanArrayReadersAgree(t *testing.T) {
	meta := ParamMeta{Name: "v", Type: "Boolean", IsList: true}
	for _, raw := range []string{"[]", "[ false, true ]", "[null]", "[42]", "[{}]", "[\"true\"]"} {
		want, referenceErr := jsonutil.ParseArray([]byte(raw), jsonutil.ParseBool)
		input := &Request{Params: map[string]json.RawMessage{"v": []byte(raw)}}
		local, localErr := input.ParamBoolArray("v")
		forwarded, present, err := decodeJSONTypedParam([]byte(raw), meta)
		if referenceErr == nil {
			if !present || err != nil || localErr != nil ||
				!reflect.DeepEqual(local, want) || !reflect.DeepEqual(forwarded, want) {
				t.Errorf("readers disagree on %s: local=%v forwarded=%v", raw, local, forwarded)
			}
		} else if present || err == nil || localErr == nil || local != nil || forwarded != nil {
			t.Errorf("invalid array %s was accepted or returned partial data", raw)
		}
	}
}

func TestEncodeBinaryRequestRejectsOversizedArrays(t *testing.T) {
	for _, sample := range []struct {
		kind  string
		value any
	}{
		{"Boolean", make([]any, codec.MaxArrayElements+1)},
		{"Model", make(BinaryMessages, codec.MaxArrayElements+1)},
	} {
		data, err := EncodeBinaryRequest(1, nil, map[string]any{"items": sample.value}, []ParamMeta{{FieldID: 1, Name: "items", Type: sample.kind, IsList: true}})
		if data != nil || err != codec.ErrInvalidArrayCount {
			t.Fatal("oversized request", sample.kind, len(data), err)
		}
	}
}

func TestEncodeBinaryRequestOwnsOutput(t *testing.T) {
	meta := []ParamMeta{{Name: "data", Type: "Bytes", FieldID: 1}}
	data := bytes.Repeat([]byte{0x5a}, 4096)
	got, err := EncodeBinaryRequest(1, nil, map[string]any{"data": data}, meta)
	if err != nil {
		t.Fatal(err)
	}
	want := codec.AppendVarint(nil, 1)
	want = codec.AppendVarint(want, 0)
	want = codec.AppendVarint(want, 1)
	want = codec.AppendBytes(want, data)
	want = append(want, 0)
	if !bytes.Equal(got, want) {
		t.Fatal("request wire differs")
	}
	data[0] = 0
	if !bytes.Equal(got, want) {
		t.Fatal("request aliases caller payload")
	}
	bad, err := EncodeBinaryRequest(1, nil, map[string]any{"data": data, "unknown": true}, meta)
	if err == nil || bad != nil {
		t.Fatal("invalid request returned a partial body")
	}
}

func TestEncodeBinaryParamRejectsNonPositiveFieldID(t *testing.T) {
	for _, id := range []int{0, -1} {
		var enc codec.Encoder
		err := encodeBinaryParam(&enc, ParamMeta{Name: "value", Type: "Int", FieldID: id}, int64(7))
		if err == nil || !strings.Contains(err.Error(), "invalid field ID") {
			t.Fatalf("field ID %d: expected metadata error, got %v", id, err)
		}
		if len(enc.Bytes()) != 0 {
			t.Fatalf("field ID %d emitted partial parameter bytes", id)
		}
	}
}

func TestBinaryFloatRejectsNonFiniteRequestValues(t *testing.T) {
	for _, value := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		for _, list := range []bool{false, true} {
			meta := []ParamMeta{{Name: "value", Type: "Float", FieldID: 1, IsList: list}}
			var input any = value
			if list {
				input = []float64{1, value}
			}
			if body, err := EncodeBinaryRequest(1, nil, map[string]any{"value": input}, meta); err == nil || body != nil {
				t.Errorf("non-finite Float encoded: list=%v err=%v body=%x", list, err, body)
			}
			registry := NewAPIRegistry()
			registry.Register("read", 1)
			registry.RegisterParams("read", meta)
			wire := []byte{1, 0, 1}
			if list {
				wire = append(wire, 1)
			}
			wire = binary.LittleEndian.AppendUint64(wire, math.Float64bits(value))
			if _, err := registry.ParseBinaryRequest(append(wire, 0)); err == nil {
				t.Errorf("non-finite Float parsed: list=%v", list)
			}
		}
	}
}

func mustEncodeBinaryRequest(t *testing.T, apiID int, fieldMask []byte, params map[string]any, meta []ParamMeta) []byte {
	t.Helper()
	body, err := EncodeBinaryRequest(apiID, fieldMask, params, meta)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func testSelectionMask(fieldMask []byte, children ...codec.SelectionMaskChild) []byte {
	// Deliberately independent of the checked constructor: parser tests need bad wire.
	mask := codec.AppendVarint(nil, uint64(len(fieldMask)))
	mask = append(mask, fieldMask...)
	for _, child := range children {
		mask = codec.AppendVarint(mask, uint64(child.FieldID))
		mask = codec.AppendVarint(mask, uint64(len(child.Mask)))
		mask = append(mask, child.Mask...)
	}
	return mask
}

func TestBinaryRequestRejectsSelectionFieldOverflow(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("read", 1)
	fields := make([]byte, codec.MaxSelectionMaskBytes)
	fields[len(fields)-1] = 0x80
	for _, mask := range [][]byte{
		testSelectionMask(fields),
		testSelectionMask(append(fields, 1)),
		testSelectionMask([]byte{1}, codec.SelectionMaskChild{FieldID: codec.MaxSelectionFieldID + 1, Mask: []byte{1, 1}}),
	} {
		wire := codec.AppendVarint([]byte{1}, uint64(len(mask)))
		wire = append(wire, mask...)
		wire = append(wire, 0)
		if _, err := reg.ParseBinaryRequest(wire); err == nil {
			t.Fatal("request parser accepted out-of-range selection")
		}
		if _, err := EncodeBinaryRequest(1, mask, nil, nil); err == nil {
			t.Fatal("request encoder accepted out-of-range selection")
		}
	}
}

func TestBinaryRequestRoundTrip(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("getUser", 1)
	reg.RegisterParams("getUser", []ParamMeta{
		{Name: "id", Type: "Int", FieldID: 1},
	})

	// Encode binary request
	body := mustEncodeBinaryRequest(t, 1, nil, map[string]any{"id": 42}, reg.ParamOrder("getUser"))

	// Decode
	req, err := reg.ParseBinaryRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	if req.API != "getUser" {
		t.Fatalf("API = %q, want getUser", req.API)
	}
	id, err := req.ParamInt("id")
	if err != nil {
		t.Fatal(err)
	}
	if id != 42 {
		t.Fatalf("id = %d, want 42", id)
	}
}

func TestBinaryRequestMultipleParams(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("createTask", 2)
	reg.RegisterParams("createTask", []ParamMeta{
		{Name: "title", Type: "String", FieldID: 1},
		{Name: "projectId", Type: "Int", FieldID: 2},
		{Name: "priority", Type: "Int", FieldID: 3},
	})

	body := mustEncodeBinaryRequest(t, 2, nil, map[string]any{
		"title":     "Test task",
		"projectId": 1,
		"priority":  3,
	}, reg.ParamOrder("createTask"))

	req, err := reg.ParseBinaryRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	if req.API != "createTask" {
		t.Fatalf("API = %q", req.API)
	}
	title, _ := req.ParamString("title")
	if title != "Test task" {
		t.Fatalf("title = %q", title)
	}
	pid, _ := req.ParamInt("projectId")
	if pid != 1 {
		t.Fatalf("projectId = %d", pid)
	}
}

func TestPrepareJSONRequestParamsProducesCanonicalBinary(t *testing.T) {
	rt := NewRouter()
	rt.Registry.Register("watch", 41)
	rt.Registry.RegisterParams("watch", []ParamMeta{
		{Name: "id", Type: "Int", FieldID: 1},
		{Name: "payload", Type: "JSON", FieldID: 2, Nullable: true},
	})
	rt.Schema.RegisterAPI(&schema.API{
		ID: 41, Name: "watch", Stream: true,
		Params: []schema.Param{
			{ID: 1, Name: "id", Type: schema.FieldInt},
			{ID: 2, Name: "payload", Type: schema.FieldJSON, Nullable: true},
		},
	})
	req, err := parseRawRequest(map[string]json.RawMessage{
		"$api":    json.RawMessage(`"watch"`),
		"id":      json.RawMessage(`42`),
		"payload": json.RawMessage(`{"ok":true}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.prepareRequest(req, false); err != nil {
		t.Fatal(err)
	}
	canonical, err := rt.Registry.ParseBinaryRequest(req.BinaryRequest())
	if err != nil {
		t.Fatal(err)
	}
	if got, err := canonical.ParamInt("id"); err != nil || got != 42 {
		t.Fatalf("canonical id = %d, err = %v", got, err)
	}
	payload, err := canonical.ParamRawJSON("payload")
	if err != nil || string(payload) != `{"ok":true}` {
		t.Fatalf("canonical payload = %v, err = %v", payload, err)
	}
}

func TestPrepareJSONStructuredParamsProducesNativeMessages(t *testing.T) {
	rt := NewRouter()
	rt.Registry.Register("create", 43)
	meta := []ParamMeta{
		{Name: "input", Type: "Model", TypeName: "CreateInput", FieldID: 1},
		{Name: "inputs", Type: "Model", TypeName: "CreateInput", FieldID: 2, IsList: true},
	}
	rt.Registry.RegisterParams("create", meta)
	rt.Schema.RegisterType(&schema.TypeDecl{Name: "Child", Fields: []schema.Field{
		{ID: 1, Name: "enabled", Type: schema.FieldBool},
	}})
	rt.Schema.RegisterType(&schema.TypeDecl{Name: "CreateInput", Fields: []schema.Field{
		{ID: 1, Name: "name", Type: schema.FieldString},
		{ID: 2, Name: "scores", Type: schema.FieldInt, IsList: true},
		{ID: 3, Name: "child", Type: schema.FieldModel, TypeName: "Child", Nullable: true},
	}})
	rt.Schema.RegisterAPI(&schema.API{ID: 43, Name: "create", Params: []schema.Param{
		{ID: 1, Name: "input", Type: schema.FieldModel, TypeName: "CreateInput"},
		{ID: 2, Name: "inputs", Type: schema.FieldModel, TypeName: "CreateInput", IsList: true},
	}})
	value := `{"name":"é","scores":[1,-2],"child":{"enabled":true}}`
	req, err := parseRawRequest(map[string]json.RawMessage{
		"$api":   json.RawMessage(`"create"`),
		"input":  json.RawMessage(value),
		"inputs": json.RawMessage(`[` + value + `]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.prepareRequest(req, false); err != nil {
		t.Fatal(err)
	}
	canonical, err := rt.Registry.ParseBinaryRequest(req.BinaryRequest())
	if err != nil {
		t.Fatal(err)
	}
	want := BinaryMessage{2, 1, 2, 0xc3, 0xa9, 2, 2, 2, 3, 3, 1, 0, 1, 1, 0, 0}
	message, present, err := canonical.ParamMessage("input", false, false)
	if err != nil || !present || !bytes.Equal(message, want) {
		t.Fatalf("input = %v, %v, %v; want %v", message, present, err, want)
	}
	messages, present, err := canonical.ParamMessageArray("inputs", false, false)
	if err != nil || !present || len(messages) != 1 || !bytes.Equal(messages[0], want) {
		t.Fatalf("inputs = %v, %v, %v; want [%v]", messages, present, err, want)
	}
}

func TestPrepareJSONRequestParamsRejectsInvalidInput(t *testing.T) {
	rt := NewRouter()
	rt.Registry.Register("watch", 42)
	rt.Registry.RegisterParams("watch", []ParamMeta{{Name: "id", Type: "Int", FieldID: 1}})
	rt.Schema.RegisterAPI(&schema.API{
		ID: 42, Name: "watch", Stream: true,
		Params: []schema.Param{{ID: 1, Name: "id", Type: schema.FieldInt}},
	})

	tests := []map[string]json.RawMessage{
		{"$api": json.RawMessage(`"watch"`)},
		{"$api": json.RawMessage(`"watch"`), "id": json.RawMessage(`1.5`)},
		{"$api": json.RawMessage(`"watch"`), "id": json.RawMessage(`1`), "extra": json.RawMessage(`true`)},
	}
	for _, raw := range tests {
		req, err := parseRawRequest(raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := rt.prepareRequest(req, false); err == nil {
			t.Fatalf("expected invalid params to fail: %v", raw)
		}
	}
}

func TestJSONParamValueCanonicalDurationAndBytes(t *testing.T) {
	tests := []struct {
		name string
		meta ParamMeta
		raw  json.RawMessage
		want any
	}{
		{name: "duration", meta: ParamMeta{Name: "ttl", Type: "Duration"}, raw: json.RawMessage(`10`), want: int64(10)},
		{name: "duration list", meta: ParamMeta{Name: "ttls", Type: "Duration", IsList: true}, raw: json.RawMessage(`[10,20]`), want: []int64{10, 20}},
		{name: "bytes", meta: ParamMeta{Name: "blob", Type: "Bytes"}, raw: json.RawMessage(`"AQI="`), want: []byte{1, 2}},
		{name: "bytes list", meta: ParamMeta{Name: "blobs", Type: "Bytes", IsList: true}, raw: json.RawMessage(`["AQI=","Aw=="]`), want: [][]byte{{1, 2}, {3}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := &Request{Params: map[string]json.RawMessage{tt.meta.Name: tt.raw}}
			got, present, err := (&APIRegistry{}).jsonParamValue(req, tt.meta)
			if err != nil {
				t.Fatal(err)
			}
			if !present || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("value = %#v, present = %v, want %#v", got, present, tt.want)
			}
		})
	}
}

func TestJSONParamValuePreservesFullWidthIntegers(t *testing.T) {
	for _, kind := range []string{"Int", "Duration"} {
		for _, value := range []int64{0, -1, 9007199254740993, -9007199254740993, 9223372036854775807, -9223372036854775808} {
			for _, list := range []bool{false, true} {
				raw := fmt.Sprint(value)
				var want any = value
				if list {
					raw, want = "[ "+raw+" ]", []int64{value}
				}
				req := &Request{Params: map[string]json.RawMessage{"value": []byte(raw)}}
				got, present, err := (&APIRegistry{}).jsonParamValue(req, ParamMeta{Name: "value", Type: kind, IsList: list})
				if err != nil || !present || !reflect.DeepEqual(got, want) {
					t.Fatalf("%s %s = %#v, %t, %v; want %#v", kind, raw, got, present, err, want)
				}
			}
		}
	}
}

func TestJSONParamValueRejectsNonIntegerTokens(t *testing.T) {
	for _, kind := range []string{"Int", "Duration"} {
		for _, token := range []string{"true", "1.0", "1e0", "9223372036854775808", "-9223372036854775809", `"1"`, "", "+1", "01", "-01", "-", "1 2"} {
			for _, list := range []bool{false, true} {
				raw := token
				if list {
					raw = "[0," + token + "]"
				}
				req := &Request{Params: map[string]json.RawMessage{"value": []byte(raw)}}
				if _, _, err := (&APIRegistry{}).jsonParamValue(req, ParamMeta{Name: "value", Type: kind, IsList: list}); err == nil {
					t.Errorf("%s accepted %q", kind, raw)
				}
			}
		}
	}
}

func TestJSONIntegerArrayBoundsAndWhitespace(t *testing.T) {
	meta := ParamMeta{Name: "values", Type: "Int", IsList: true}
	for _, raw := range []string{"[]", " \n[ \t] \r"} {
		got, err := decodeJSONIntegerParam([]byte(raw), meta)
		if err != nil || len(got.([]int64)) != 0 {
			t.Fatalf("empty array %q = %v, %v", raw, got, err)
		}
	}
	if value, err := jsonutil.ParseInt64([]byte(" \n-0\t")); value != 0 || err != nil {
		t.Fatalf("negative zero = %v, %v", value, err)
	}
	for _, raw := range []string{"", "1", "{}", "[1", "1]", "[null]", "[1,]", "[,1]"} {
		if _, err := decodeJSONIntegerParam([]byte(raw), meta); err == nil {
			t.Errorf("accepted invalid array %q", raw)
		}
	}
	boundary := "[" + strings.Repeat("0,", codec.MaxArrayElements-1) + "0]"
	got, err := decodeJSONIntegerParam([]byte(boundary), meta)
	if err != nil || len(got.([]int64)) != codec.MaxArrayElements {
		t.Fatalf("maximum array = %v", err)
	}
	if _, err := decodeJSONIntegerParam([]byte("[0,"+boundary[1:]), meta); err == nil {
		t.Fatal("accepted oversized array")
	}
}

func TestJSONParamValueRejectsInvalidDurationAndBytes(t *testing.T) {
	tests := []struct {
		name string
		meta ParamMeta
		raw  json.RawMessage
	}{
		{name: "duration type", meta: ParamMeta{Name: "ttl", Type: "Duration"}, raw: json.RawMessage(`"bad"`)},
		{name: "duration list type", meta: ParamMeta{Name: "ttls", Type: "Duration", IsList: true}, raw: json.RawMessage(`10`)},
		{name: "duration list item", meta: ParamMeta{Name: "ttls", Type: "Duration", IsList: true}, raw: json.RawMessage(`[10,"bad"]`)},
		{name: "bytes", meta: ParamMeta{Name: "blob", Type: "Bytes"}, raw: json.RawMessage(`"***"`)},
		{name: "bytes list", meta: ParamMeta{Name: "blobs", Type: "Bytes", IsList: true}, raw: json.RawMessage(`["***"]`)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := &Request{Params: map[string]json.RawMessage{tt.meta.Name: tt.raw}}
			if _, _, err := (&APIRegistry{}).jsonParamValue(req, tt.meta); err == nil {
				t.Fatal("expected invalid parameter to fail")
			}
		})
	}
}

func TestBinaryRequestRetainsCanonicalWireBytes(t *testing.T) {
	rt := NewRouter()
	rt.Registry.Register("get", 43)
	meta := []ParamMeta{{Name: "id", Type: "Int", FieldID: 1}}
	rt.Registry.RegisterParams("get", meta)
	body, err := EncodeBinaryRequest(43, nil, map[string]any{"id": int64(9)}, meta)
	if err != nil {
		t.Fatal(err)
	}
	req, err := rt.Registry.ParseBinaryRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(req.BinaryRequest(), body) {
		t.Fatalf("binary request changed: got %x want %x", req.BinaryRequest(), body)
	}
}

func TestBinaryDecimalRequestCompactOutput(t *testing.T) {
	registry := NewAPIRegistry()
	if err := registry.Register("decimal", 1); err != nil {
		t.Fatal(err)
	}
	metadata := []ParamMeta{{Name: "value", Type: "Decimal", FieldID: 1}, {Name: "values", Type: "Decimal", IsList: true, FieldID: 2}}
	if err := registry.RegisterParams("decimal", metadata); err != nil {
		t.Fatal(err)
	}
	for _, value := range []decimal.Decimal{decimal.New(123, -2147483648), decimal.New(123, 2147483647), decimal.New(1234567890123456789, -16383)} {
		exponent, coefficient := value.Exponent(), value.Coefficient().Int64()
		body := mustEncodeBinaryRequest(t, 1, nil, map[string]any{"value": lux.FormatDecimal(value), "values": []decimal.Decimal{value}}, metadata)
		if len(body) > 128 {
			t.Fatal("decimal request expanded", len(body))
		}
		request, err := registry.ParseBinaryRequest(body)
		if err != nil {
			t.Fatal(err)
		}
		scalar, err := request.ParamDecimal("value")
		if err != nil || scalar.Exponent() != exponent || scalar.Coefficient().Int64() != coefficient {
			t.Fatal("scalar representation changed", err)
		}
		items, err := request.ParamDecimalArray("values")
		if err != nil || len(items) != 1 || items[0].Exponent() != exponent || items[0].Coefficient().Int64() != coefficient {
			t.Fatal("list representation changed", err)
		}
	}
}

func TestBinaryDecimalListPreservesCoefficientAndExponent(t *testing.T) {
	registry := NewAPIRegistry()
	registry.Register("amounts", 1)
	registry.RegisterParams("amounts", []ParamMeta{
		{Name: "values", Type: "Decimal", FieldID: 1, IsList: true},
		{Name: "next", Type: "Boolean", FieldID: 2},
	})
	texts := []string{
		"42", "+42", "-42", "0", "-0.000", ".42", "+.42", "-.42", "42.", "01.2300",
		"999999999999999999", "-99999999999999999", "9999999999999999999",
		"12345678901234567890.123456789", "1.20e3", "-7.50E-8", ".7E+09", "1e2147483647", "1e-2147483648",
	}
	body := codec.AppendVarint([]byte{1, 0, 1}, uint64(len(texts)))
	for _, text := range texts {
		body = codec.AppendBytes(body, []byte(text))
	}
	body = append(body, 2, 1, 0)

	request, err := registry.ParseBinaryRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	clear(body)
	values, err := request.ParamDecimalArray("values")
	if err != nil || len(values) != len(texts) {
		t.Fatalf("decoded %d values: %v", len(values), err)
	}
	for index, text := range texts {
		want, err := lux.ParseDecimal(text)
		if err != nil {
			t.Fatalf("invalid test input %q: %v", text, err)
		}
		got := values[index]
		if got.Exponent() != want.Exponent() || got.Coefficient().Cmp(want.Coefficient()) != 0 {
			t.Fatalf("%q: coefficient %v, exponent %d, want %v, %d",
				text, got.Coefficient(), got.Exponent(), want.Coefficient(), want.Exponent())
		}
	}
	if next, err := request.ParamBool("next"); err != nil || !next {
		t.Fatalf("following parameter = %t, %v; want true, nil", next, err)
	}
}

func TestBinaryDecimalListPreservesErrorClassification(t *testing.T) {
	registry := NewAPIRegistry()
	registry.Register("amounts", 1)
	registry.RegisterParams("amounts", []ParamMeta{
		{Name: "values", Type: "Decimal", FieldID: 1, IsList: true},
	})
	for _, test := range []struct {
		name string
		item []byte
		want string
	}{
		{"empty", []byte{0}, "param values[1]: invalid decimal"},
		{"sign-only", codec.AppendBytes(nil, []byte("+")), "param values[1]: invalid decimal"},
		{"point-only", codec.AppendBytes(nil, []byte("-.")), "param values[1]: invalid decimal"},
		{"two-points", codec.AppendBytes(nil, []byte("1.2.3")), "param values[1]: invalid decimal"},
		{"whitespace", codec.AppendBytes(nil, []byte(" 42")), "param values[1]: invalid decimal"},
		{"exponent-overflow", codec.AppendBytes(nil, []byte("1e2147483648")), "param values[1]: invalid decimal"},
		{"adjusted-exponent-overflow", codec.AppendBytes(nil, []byte("1.0e-2147483648")), "param values[1]: invalid decimal"},
		{"missing-exponent", codec.AppendBytes(nil, []byte("1e")), "param values[1]: invalid decimal"},
		{"exponent-sign-only", codec.AppendBytes(nil, []byte("1e+")), "param values[1]: invalid decimal"},
		{"duplicate-exponent", codec.AppendBytes(nil, []byte("1e2e3")), "param values[1]: invalid decimal"},
		{"missing-mantissa", codec.AppendBytes(nil, []byte("e3")), "param values[1]: invalid decimal"},
		{"only-point-mantissa", codec.AppendBytes(nil, []byte("+.e3")), "param values[1]: invalid decimal"},
		{"valid-unicode", codec.AppendBytes(nil, []byte("４２")), "param values[1]: invalid decimal"},
		{"invalid-utf8", codec.AppendBytes(nil, []byte{0xc0, 0xaf}), "param values: truncated decimal array"},
		{"truncated", []byte{2, '4'}, "param values: truncated decimal array"},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := codec.AppendBytes([]byte{1, 0, 1, 2}, []byte("42"))
			body = append(body, test.item...)
			request, err := registry.ParseBinaryRequest(body)
			if request != nil || err == nil || err.Error() != test.want {
				t.Fatalf("request = %v, error = %v; want nil, %q", request, err, test.want)
			}
		})
	}
}

func FuzzBinaryDecimalListElement(f *testing.F) {
	for _, seed := range []string{"", "42", "-.42", "1.2.3", "+", "1e-3", "9999999999999999999", "1e-16383", "1.2e-2147483648", "1234567890123456789e131071", ".-5e10001", "\xff"} {
		f.Add([]byte(seed))
	}
	meta := ParamMeta{Name: "values", Type: "Decimal", IsList: true}
	f.Fuzz(func(t *testing.T, text []byte) {
		if len(text) > 256 {
			t.Skip()
		}
		wire := codec.AppendBytes([]byte{1}, text)
		value, consumed, err := readBinaryListParam(wire, 0, meta)
		expectedText, n := codec.ReadString(wire, 1)
		if n == 0 {
			if value != nil || consumed != 0 || err == nil || err.Error() != "param values: truncated decimal array" {
				t.Fatalf("expected truncated decimal array for %x, got consumed=%d err=%v", text, consumed, err)
			}
			return
		}
		expected, parseErr := decimal.NewFromString(expectedText)
		if parseErr != nil {
			expected, parseErr = lux.ParseDecimal(expectedText)
		}
		if parseErr != nil {
			if value != nil || consumed != 0 || err == nil || err.Error() != "param values[0]: invalid decimal" {
				t.Fatalf("expected invalid decimal for %q, got consumed=%d err=%v", expectedText, consumed, err)
			}
			return
		}
		got, ok := value.([]decimal.Decimal)
		if !ok || len(got) != 1 || consumed != len(wire) || err != nil ||
			got[0].Exponent() != expected.Exponent() || got[0].Coefficient().Cmp(expected.Coefficient()) != 0 {
			t.Fatalf("changed Decimal value or extent for %q, consumed=%d err=%v", expectedText, consumed, err)
		}
	})
}

func TestEncodeBinaryRequestPreservesMaskBytesAndBinaryTypes(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("upload", 7)
	meta := []ParamMeta{
		{Name: "chunks", Type: "Bytes", FieldID: 1, IsList: true},
		{Name: "metadata", Type: "JSON", FieldID: 2},
	}
	reg.RegisterParams("upload", meta)
	selectionMask := testSelectionMask([]byte{0x12, 0x80})
	body := mustEncodeBinaryRequest(t, 7, selectionMask, map[string]any{
		"chunks":   [][]byte{{0xde, 0xad}, {}},
		"metadata": json.RawMessage(`{"ok":true}`),
	}, meta)

	req, err := reg.ParseBinaryRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(req.FieldMask, selectionMask) {
		t.Fatalf("FieldMask = %x", req.FieldMask)
	}
	chunks, err := req.ParamBytesArray("chunks")
	if err != nil || len(chunks) != 2 || !bytes.Equal(chunks[0], []byte{0xde, 0xad}) {
		t.Fatalf("chunks = %#v, err=%v", chunks, err)
	}
	if got := req.paramValue(1).(json.RawMessage); string(got) != `{"ok":true}` {
		t.Fatalf("metadata = %s", got)
	}
}

func TestEncodeBinaryRequestRejectsWrongParamType(t *testing.T) {
	_, err := EncodeBinaryRequest(1, nil, map[string]any{"active": "yes"}, []ParamMeta{{Name: "active", Type: "Boolean", FieldID: 1}})
	if err == nil || !strings.Contains(err.Error(), "active") {
		t.Fatalf("error = %v", err)
	}
}

func TestBinaryModeHTTP(t *testing.T) {
	rt := NewRouter()

	// Register handler
	rt.Handle("ping", func(ctx context.Context, req *Request) error {
		req.Buf.AppendString(`"pong"`)
		return nil
	})

	// Register in binary registry
	rt.Registry.Register("ping", 99)
	rt.Registry.RegisterParams("ping", nil)

	// Build binary request
	body := mustEncodeBinaryRequest(t, 99, nil, nil, nil)

	// Send as HTTP with X-Luxo-Mode: binary
	r := httptest.NewRequest(http.MethodPost, "/luvia", strings.NewReader(string(body)))
	r.Header.Set("X-Luxo-Mode", "binary")
	w := httptest.NewRecorder()

	rt.ServeHTTP(w, r)

	resp := w.Result()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if resp.Header.Get("X-Luxo-Mode") != "binary" {
		t.Fatal("response should have X-Luxo-Mode: binary")
	}
	if resp.Header.Get("Content-Type") != "application/x-luxo" {
		t.Fatalf("Content-Type = %q", resp.Header.Get("Content-Type"))
	}
	respBody, _ := io.ReadAll(resp.Body)
	if string(respBody) != `"pong"` {
		t.Fatalf("body = %q", string(respBody))
	}
}

func TestJSONRequestModeIsNotReportedAsBinary(t *testing.T) {
	rt := NewRouter()
	var binaryMode bool
	rt.Handle("ping", func(_ context.Context, req *Request) error {
		binaryMode = req.BinaryMode
		req.Buf.AppendString(`"pong"`)
		return nil
	})
	rt.Registry.Register("ping", 100)
	rt.Registry.RegisterParams("ping", nil)

	r := httptest.NewRequest(http.MethodPost, "/luvia", strings.NewReader(`{"$api":"ping"}`))
	w := httptest.NewRecorder()
	rt.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if binaryMode {
		t.Fatal("JSON request must not be exposed to handlers as binary input")
	}
}

func TestBinaryModeUnknownAPI(t *testing.T) {
	reg := NewAPIRegistry()
	// API ID 999 not registered
	body := mustEncodeBinaryRequest(t, 999, nil, nil, nil)
	_, err := reg.ParseBinaryRequest(body)
	if err == nil {
		t.Fatal("should error on unknown API ID")
	}
}

func TestBinaryRequestEmpty(t *testing.T) {
	reg := NewAPIRegistry()
	_, err := reg.ParseBinaryRequest(nil)
	if err == nil {
		t.Fatal("should error on empty body")
	}
}

func TestTypedParamsInt(t *testing.T) {
	req := manualParamRequest("id", int64(42))
	v, err := req.ParamInt("id")
	if err != nil || v != 42 {
		t.Fatalf("got %d, err=%v", v, err)
	}
	_, err = req.ParamInt("missing")
	if err == nil {
		t.Fatal("should error on missing")
	}
}

func TestTypedParamsString(t *testing.T) {
	req := manualParamRequest("name", "alice")
	v, err := req.ParamString("name")
	if err != nil || v != "alice" {
		t.Fatalf("got %q, err=%v", v, err)
	}
}

func TestTypedParamsFloat(t *testing.T) {
	req := manualParamRequest("amount", 99.5)
	v, err := req.ParamFloat("amount")
	if err != nil || v != 99.5 {
		t.Fatalf("got %f, err=%v", v, err)
	}
}

func TestTypedParamsBool(t *testing.T) {
	req := manualParamRequest("active", true)
	v, err := req.ParamBool("active")
	if err != nil || !v {
		t.Fatalf("got %v, err=%v", v, err)
	}
}

func TestTypedParamsHasParam(t *testing.T) {
	req := manualParamRequest("id", int64(1))
	if !req.HasParam("id") {
		t.Error("should have id")
	}
	if req.HasParam("missing") {
		t.Error("should not have missing")
	}
}

func TestTypedParamsDateTime(t *testing.T) {
	req := manualParamRequest("date", time.Date(2026, 4, 17, 12, 0, 0, 0, time.UTC))
	v, err := req.ParamDateTime("date")
	if err != nil {
		t.Fatal(err)
	}
	if v.Year() != 2026 {
		t.Fatalf("year = %d", v.Year())
	}
}

func TestTypedParamsMissing(t *testing.T) {
	req := &Request{paramNames: []string{}}
	_, err := req.ParamFloat("x")
	if err == nil {
		t.Fatal("should error")
	}
	_, err = req.ParamBool("x")
	if err == nil {
		t.Fatal("should error")
	}
	_, err = req.ParamDateTime("x")
	if err == nil {
		t.Fatal("should error")
	}
}

func TestBinaryErrorResponse(t *testing.T) {
	rt := NewRouter()
	rt.Handle("fail", func(ctx context.Context, req *Request) error {
		return errors.NotFound
	})
	rt.Registry.Register("fail", 1)
	rt.Registry.RegisterParams("fail", nil)

	body := mustEncodeBinaryRequest(t, 1, nil, nil, nil)
	r := httptest.NewRequest(http.MethodPost, "/luvia", strings.NewReader(string(body)))
	r.Header.Set("X-Luxo-Mode", "binary")
	w := httptest.NewRecorder()
	rt.ServeHTTP(w, r)

	if w.Code != 404 {
		t.Fatalf("status = %d, want 404", w.Code)
	}
	if w.Header().Get("X-Luxo-Mode") != "binary" {
		t.Fatal("error response should be binary mode")
	}
}

// --- APIRegistry methods ---

func TestRegistryNameByID(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("getUser", 1)

	name, ok := reg.NameByID(1)
	if !ok || name != "getUser" {
		t.Fatalf("NameByID(1) = %q, %v", name, ok)
	}
	_, ok = reg.NameByID(999)
	if ok {
		t.Fatal("NameByID(999) should return false")
	}
}

func TestRegistryIDByName(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("getUser", 1)

	id, ok := reg.IDByName("getUser")
	if !ok || id != 1 {
		t.Fatalf("IDByName(getUser) = %d, %v", id, ok)
	}
	_, ok = reg.IDByName("missing")
	if ok {
		t.Fatal("IDByName(missing) should return false")
	}
}

func TestRegistryParamOrder(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("getUser", 1)
	meta := []ParamMeta{{Name: "id", Type: "Int", FieldID: 1}}
	reg.RegisterParams("getUser", meta)

	got := reg.ParamOrder("getUser")
	if len(got) != 1 || got[0].Name != "id" {
		t.Fatalf("ParamOrder wrong: %v", got)
	}
	if reg.ParamOrder("missing") != nil {
		t.Fatal("missing API should return nil")
	}
}

func TestRegistryParamNames(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("getUser", 1)
	reg.RegisterParams("getUser", []ParamMeta{
		{Name: "id", Type: "Int", FieldID: 1},
		{Name: "name", Type: "String", FieldID: 2},
	})

	names := reg.ParamNames("getUser")
	if len(names) != 2 || names[0] != "id" || names[1] != "name" {
		t.Fatalf("ParamNames wrong: %v", names)
	}
}

func TestRegistryRegisterSchemaAPIs(t *testing.T) {
	s := schema.New()
	s.RegisterAPI(&schema.API{
		ID:   17,
		Name: "createUsers",
		Params: []schema.Param{
			{ID: 1, Name: "teamId", Type: schema.FieldInt, TypeName: "Int"},
			{ID: 2, Name: "inputs", Type: schema.FieldModel, TypeName: "CreateUserInput", IsList: true},
			{ID: 3, Name: "role", Type: schema.FieldEnum, TypeName: "UserRole", Nullable: true},
		},
	})

	reg := NewAPIRegistry()
	reg.RegisterSchemaAPIs(s)

	if id, ok := reg.IDByName("createUsers"); !ok || id != 17 {
		t.Fatalf("IDByName(createUsers) = %d, %v", id, ok)
	}
	if reg.schema != s {
		t.Fatal("schema was not attached to registry")
	}
	want := []ParamMeta{
		{Name: "teamId", Type: "Int", TypeName: "Int", FieldID: 1},
		{Name: "inputs", Type: "Model", TypeName: "CreateUserInput", FieldID: 2, IsList: true},
		{Name: "role", Type: "Enum", TypeName: "UserRole", FieldID: 3, Nullable: true},
	}
	if got := reg.ParamOrder("createUsers"); !reflect.DeepEqual(got, want) {
		t.Fatalf("ParamOrder(createUsers) = %#v, want %#v", got, want)
	}
	if got := reg.ParamNames("createUsers"); !reflect.DeepEqual(got, []string{"teamId", "inputs", "role"}) {
		t.Fatalf("ParamNames(createUsers) = %v", got)
	}
}

// --- ParseBinaryRequest edge cases ---

func TestParseBinaryRequestInvalidVarint(t *testing.T) {
	reg := NewAPIRegistry()
	// Invalid varint: 0x80 without continuation
	_, err := reg.ParseBinaryRequest([]byte{0x80})
	if err == nil {
		t.Fatal("should error on invalid varint")
	}
}

func TestParseBinaryRequestIntoResetsReusedRequest(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("ping", 1)

	req := &Request{
		API:         "stale",
		Params:      map[string]json.RawMessage{"stale": json.RawMessage(`true`)},
		Filters:     []Filter{{Field: "stale"}},
		Sorters:     []Sorter{{Field: "stale"}},
		Page:        9,
		PageSize:    99,
		ClientKey:   "stale",
		Internal:    true,
		pageSizeSet: true,
		paramSlots:  [inlineObjects]any{"stale"},
		paramKinds:  [inlineParams]paramKind{paramNull},
	}
	if err := reg.ParseBinaryRequestInto([]byte{1, 0, 0}, req); err != nil {
		t.Fatalf("parse binary request: %v", err)
	}

	if req.API != "ping" || !req.BinaryMode {
		t.Fatalf("request identity = (%q, %v), want (ping, true)", req.API, req.BinaryMode)
	}
	if req.Page != 1 || req.PageSize != defaultPageSize {
		t.Fatalf("pagination = (%d, %d), want (1, %d)", req.Page, req.PageSize, defaultPageSize)
	}
	if req.Params != nil || req.Filters != nil || req.Sorters != nil {
		t.Fatalf("stale collections survived reuse: params=%v filters=%v sorters=%v", req.Params, req.Filters, req.Sorters)
	}
	if req.ClientKey != "" || req.Internal || req.pageSizeSet {
		t.Fatalf("stale transport state survived reuse: client=%q internal=%v pageSizeSet=%v", req.ClientKey, req.Internal, req.pageSizeSet)
	}
	if len(req.paramNames) != 0 || req.paramKinds != [inlineParams]paramKind{} || req.paramOverflow != nil || req.paramSlots[0] != nil {
		t.Fatalf("stale binary params survived reuse: count=%d kinds=%v overflow=%v slot=%v", len(req.paramNames), req.paramKinds, req.paramOverflow, req.paramSlots[0])
	}
}

func TestBinaryEmptyParameterSection(t *testing.T) {
	reg := NewAPIRegistry()
	meta := []ParamMeta{{Name: "page", Type: "Int", FieldID: 1}, {Name: "pageSize", Type: "Int", FieldID: 2}}
	s := schema.New()
	for id, name := range []string{"browse", "required"} {
		if err := reg.Register(name, id+1); err != nil {
			t.Fatal(err)
		}
		if err := reg.RegisterParams(name, meta); err != nil {
			t.Fatal(err)
		}
		if err := s.RegisterAPI(&schema.API{ID: id + 1, Name: name, Paginated: true, DefaultPageSize: 50, Params: []schema.Param{
			{ID: 1, Name: "page", Type: schema.FieldInt, HasDefault: id == 0},
			{ID: 2, Name: "pageSize", Type: schema.FieldInt, HasDefault: true},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.SetSchema(s); err != nil {
		t.Fatal(err)
	}
	explicit := mustEncodeBinaryRequest(t, 1, nil, map[string]any{"page": int64(3), "pageSize": int64(0)}, meta)
	omitted := []byte{1, 0, 0}
	for _, tc := range []struct {
		name  string
		parse func([]byte, *Request) error
	}{{"public", reg.ParseBinaryRequestInto}, {"rpc", reg.ParseRPCRequestInto}} {
		t.Run(tc.name, func(t *testing.T) {
			var req Request
			if err := tc.parse(explicit, &req); err != nil || req.Page != 3 || req.PageSize != 0 || !req.HasParam("pageSize") {
				t.Fatalf("explicit page = %d/%d, err = %v", req.Page, req.PageSize, err)
			}
			if err := tc.parse(omitted, &req); err != nil {
				t.Fatal(err)
			}
			if req.Page != 1 || req.PageSize != 50 || req.pageSizeSet || req.HasParam("page") || req.HasParam("pageSize") {
				t.Fatalf("expected defaults on reuse, got %d/%d", req.Page, req.PageSize)
			}
			if !bytes.Equal(req.BinaryRequest(), omitted) || !bytes.Equal(req.BinaryParams(), omitted[2:]) {
				t.Fatal("empty parameter section was not preserved")
			}
			req.SetParamSlot(1, int64(25))
			if !req.HasParam("pageSize") {
				t.Fatal("lost registered slots")
			}
			if err := tc.parse([]byte{2, 0, 0}, &req); err == nil || !strings.Contains(err.Error(), "param page: missing") {
				t.Fatalf("expected missing page, got %v", err)
			}
			for _, bad := range [][]byte{{1, 0}, {1, 0, 1}, {1, 0, 0x80}, {1, 0, 0, 0}, {1, 0, 0, 1}} {
				if err := tc.parse(bad, &req); err == nil {
					t.Errorf("accepted malformed parameters %x", bad)
				}
			}
		})
	}
}

func TestParseBinaryRequestIntoRejectsNilDestination(t *testing.T) {
	reg := NewAPIRegistry()
	if err := reg.ParseBinaryRequestInto([]byte{1, 0, 0}, nil); err == nil {
		t.Fatal("expected nil destination error")
	}
}

func TestParseBinaryRequestRejectsMissingRequiredSchemaParam(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("create", 1)
	reg.RegisterParams("create", []ParamMeta{{Name: "input", Type: "Model", TypeName: "CreateInput", FieldID: 1}})
	s := schema.New()
	s.RegisterAPI(&schema.API{ID: 1, Name: "create", Params: []schema.Param{{ID: 1, Name: "input", Type: schema.FieldModel, TypeName: "CreateInput"}}})
	if err := reg.SetSchema(s); err != nil {
		t.Fatal(err)
	}

	if _, err := reg.ParseBinaryRequest([]byte{1, 0, 0}); err == nil {
		t.Fatal("missing required structured parameter was accepted")
	}
}

func TestJSONStructuredParamRejectsInvalidShapes(t *testing.T) {
	meta := ParamMeta{Name: "input", Type: "Model", TypeName: "MissingInput"}
	if _, _, err := new(APIRegistry).jsonStructuredParam(json.RawMessage(`{}`), meta); err == nil {
		t.Fatal("structured parameter without schema was accepted")
	}

	reg := NewAPIRegistry()
	if err := reg.SetSchema(schema.New()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reg.jsonStructuredParam(json.RawMessage(`{}`), meta); err == nil {
		t.Fatal("unknown structured parameter type was accepted")
	}
	meta.IsList = true
	if _, _, err := reg.jsonStructuredParam(json.RawMessage(`{}`), meta); err == nil {
		t.Fatal("structured list object was accepted")
	}
	if _, _, err := reg.jsonStructuredParam(json.RawMessage(`[{}]`), meta); err == nil {
		t.Fatal("invalid structured list element was accepted")
	}
}

func TestJSONStructuredParamArrayLimit(t *testing.T) {
	s := schema.New()
	s.RegisterType(&schema.TypeDecl{Name: "Input", Fields: []schema.Field{{ID: 1, Name: "id", Type: schema.FieldInt}}})
	reg := NewAPIRegistry()
	if err := reg.SetSchema(s); err != nil {
		t.Fatal(err)
	}
	meta := ParamMeta{Name: "inputs", Type: "Model", TypeName: "Input", IsList: true}
	raw := []byte("[" + strings.Repeat("{},", codec.MaxArrayElements) + "{}]")
	if data, present, err := reg.jsonStructuredParam(raw, meta); err == nil || present || data != nil || !strings.Contains(err.Error(), "array size exceeds limit") {
		t.Fatalf("oversized structured input list: present=%v error=%v", present, err)
	}
}

func TestParseBinaryRequestFieldMaskOverflow(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("test", 1)

	// API ID = 1, mask length = 255 (way more than body)
	body := []byte{0x01, 0xFF, 0x01} // varint 1, varint 255
	_, err := reg.ParseBinaryRequest(body)
	if err == nil {
		t.Fatal("should error on field mask overflow")
	}
}

func TestParseBinaryRequestTruncatedParam(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("test", 1)
	reg.RegisterParams("test", []ParamMeta{
		{Name: "id", Type: "Int", FieldID: 1},
	})

	// API ID = 1, mask len = 0, then param field ID 1 but no value
	body := []byte{0x01, 0x00, 0x01}
	_, err := reg.ParseBinaryRequest(body)
	if err == nil {
		t.Fatal("should error on truncated int param")
	}
}

func TestParseBinaryRequestUnknownParamFieldID(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("test", 1)
	reg.RegisterParams("test", []ParamMeta{
		{Name: "id", Type: "Int", FieldID: 1},
	})

	// API ID = 1, mask len = 0, then unknown field ID 99
	body := []byte{0x01, 0x00, 99}
	_, err := reg.ParseBinaryRequest(body)
	if err == nil {
		t.Fatal("should error on unknown param field ID")
	}
}

// --- SetBinaryParams / SetParamSlot ---

func TestSetBinaryParamsAndSlot(t *testing.T) {
	req := &Request{}
	req.SetBinaryParams([]string{"id", "name"}, 2)
	req.SetParamSlot(0, int64(42))
	req.SetParamSlot(1, "alice")

	id, err := req.ParamInt("id")
	if err != nil || id != 42 {
		t.Fatalf("id = %d, err = %v", id, err)
	}
	name, err := req.ParamString("name")
	if err != nil || name != "alice" {
		t.Fatalf("name = %q, err = %v", name, err)
	}
}

func TestSetParamSlotOutOfRange(t *testing.T) {
	req := &Request{}
	req.SetBinaryParams([]string{"id"}, 1)
	// Should not panic with out-of-range index
	req.SetParamSlot(16, "overflow")
	req.SetParamSlot(-1, "negative")
}

// --- ParamIntArray/StringArray with paramSlots ---

func TestParamIntArrayBinary(t *testing.T) {
	req := manualParamRequest("ids", []int64{1, 2, 3})
	ids, err := req.ParamIntArray("ids")
	if err != nil || len(ids) != 3 {
		t.Fatalf("ids = %v, err = %v", ids, err)
	}
	// Missing param
	_, err = req.ParamIntArray("missing")
	if err == nil {
		t.Fatal("should error on missing")
	}
	// Wrong type
	req2 := manualParamRequest("ids", "not-array")
	_, err = req2.ParamIntArray("ids")
	if err == nil {
		t.Fatal("should error on wrong type")
	}
}

func TestParamStringArrayBinary(t *testing.T) {
	req := manualParamRequest("tags", []string{"a", "b"})
	tags, err := req.ParamStringArray("tags")
	if err != nil || len(tags) != 2 {
		t.Fatalf("tags = %v, err = %v", tags, err)
	}
	// Missing param
	_, err = req.ParamStringArray("missing")
	if err == nil {
		t.Fatal("should error on missing")
	}
}

// --- ParamJSON with paramSlots ---

func TestLegacyParamJSONBinary(t *testing.T) {
	req := manualParamRequest("data", "some-value")
	var v any
	err := req.LegacyParamJSON("data", &v)
	if err != nil {
		t.Fatal(err)
	}
	if v != "some-value" {
		t.Fatalf("got %v", v)
	}

	// Missing required params fail; callers must opt into optional semantics.
	err = req.LegacyParamJSON("missing", &v)
	if err == nil {
		t.Fatal("binary mode missing required param should error")
	}
	if err = req.LegacyParamJSONOptional("missing", &v); err != nil {
		t.Fatal("binary mode missing optional param should not error")
	}

	// Non-*any target in binary mode — legacyAssignBinaryParam handles typed assignment
	var s string
	err = req.LegacyParamJSON("data", &s)
	if err != nil {
		t.Fatal("should assign string target in binary mode")
	}
	if s != "some-value" {
		t.Fatalf("expected some-value, got %q", s)
	}
}

// --- ParamDateTime edge cases ---

func TestParamDateTimeBinaryRejectsStringRepresentation(t *testing.T) {
	req := manualParamRequest("date", "not-a-date")
	_, err := req.ParamDateTime("date")
	if err == nil {
		t.Fatal("should reject non-native DateTime representation")
	}
}

func TestParamDateTimeBinaryNotString(t *testing.T) {
	// Use a type the binary path doesn't accept (bool) to provoke the error.
	req := manualParamRequest("date", true)
	_, err := req.ParamDateTime("date")
	if err == nil {
		t.Fatal("should error when value is not time.Time")
	}
}

// --- decodeFieldMask ---

func TestDecodeFieldMask(t *testing.T) {
	s := schema.New()
	model := &schema.Model{Name: "User", Fields: []schema.Field{
		{ID: 1, Name: "id"},
		{ID: 2, Name: "name"},
		{ID: 3, Name: "posts", Relation: true},
	}}
	s.RegisterModel(model)
	result, err := decodeFieldMask(testSelectionMask([]byte{0b00000110}), model, s, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(result) != 2 || result[0].Name != "name" || result[1].Name != "posts" {
		t.Fatalf("decoded fields = %#v", result)
	}
	if result[0].Children != nil {
		t.Fatal("scalar field should be a leaf")
	}
	if result[1].Children == nil {
		t.Fatal("relation field should be marked non-leaf for SQL selection")
	}
}

func TestParseBinaryRequestDecodesFieldMaskFromSchema(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("getUser", 1)
	s := schema.New()
	s.RegisterModel(&schema.Model{Name: "User", Fields: []schema.Field{{ID: 1, Name: "id"}, {ID: 2, Name: "name"}}})
	s.RegisterAPI(&schema.API{ID: 1, Name: "getUser", ReturnType: "User"})
	if err := reg.SetSchema(s); err != nil {
		t.Fatal(err)
	}

	mask := testSelectionMask([]byte{0b00000010})
	body := append([]byte{1, byte(len(mask))}, mask...)
	body = append(body, 0)
	req, err := reg.ParseBinaryRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(req.Select) != 1 || req.Select[0].Name != "name" {
		t.Fatalf("request selection = %#v", req.Select)
	}
}

func TestDecodeSingleFieldMaskMatchesSparseIDsAndOwnsResult(t *testing.T) {
	model := &schema.Model{Name: "Record", Fields: []schema.Field{
		{ID: codec.MaxSelectionFieldID, Name: "highest"},
		{ID: 9, Name: "child", Relation: true},
		{ID: 8, Name: "variant", Type: schema.FieldSealed},
		{ID: 1, Name: "first"},
		{ID: 128, Name: "far"},
	}}
	for _, field := range model.Fields {
		t.Run(field.Name, func(t *testing.T) {
			bitmap := testutil.Bytes(t)(codec.FieldMaskSet(nil, field.ID))
			mask := testSelectionMask(bitmap)
			first, err := decodeFieldMask(mask, model, nil, 0)
			if err != nil || len(first) != 1 || first[0].Name != field.Name {
				t.Fatalf("single field %d = %#v, error = %v", field.ID, first, err)
			}
			nested := field.Relation || field.Type == schema.FieldSealed
			if (first[0].Children != nil) != nested || len(first[0].Children) != 0 {
				t.Fatalf("field %s has unexpected children: %#v", field.Name, first[0].Children)
			}
			second, err := decodeFieldMask(mask, model, nil, 0)
			if err != nil || len(second) != 1 || first[0] == second[0] {
				t.Fatalf("second decode did not produce an independent field: %#v, error = %v", second, err)
			}
			first[0].Name = "changed"
			first[0].Children = nil
			first[0] = nil
			if second[0] == nil || second[0].Name != field.Name || (second[0].Children != nil) != nested {
				t.Fatalf("second decode changed after writing the first result: %#v", second)
			}
		})
	}
}

func TestDecodeSingleFieldMaskRejectsUnknownAndDuplicateIDs(t *testing.T) {
	bitmap := testutil.Bytes(t)(codec.FieldMaskSet(nil, 128))
	mask := testSelectionMask(bitmap)
	model := &schema.Model{Name: "Record", Fields: []schema.Field{
		{ID: 9, Name: "near"},
		{ID: 1, Name: "first"},
	}}
	fields, err := decodeFieldMask(mask, model, nil, 0)
	if fields != nil || err == nil || err.Error() != "field mask for Record contains an unknown field ID" {
		t.Fatalf("unknown selected ID: %#v, %v", fields, err)
	}
	model.Fields = append(model.Fields, schema.Field{ID: 128, Name: "one"},
		schema.Field{ID: 2, Name: "unselected"}, schema.Field{ID: 128, Name: "duplicate"})
	fields, err = decodeFieldMask(mask, model, nil, 0)
	if fields != nil || err == nil || err.Error() != "field mask for Record matches duplicate schema field IDs" {
		t.Fatalf("duplicate selected ID: %#v, %v", fields, err)
	}
	bitmap = testutil.Bytes(t)(codec.FieldMaskSet(nil, 9))
	fields, err = decodeFieldMask(testSelectionMask(bitmap), model, nil, 0)
	if err != nil || len(fields) != 1 || fields[0].Name != "near" {
		t.Fatalf("unselected duplicates changed the selection: %#v, %v", fields, err)
	}
}

func TestDecodeSingleFieldMaskStillRejectsNoncanonicalBitmap(t *testing.T) {
	model := &schema.Model{Name: "Record", Fields: []schema.Field{{ID: 1, Name: "first"}}}
	for _, mask := range [][]byte{{2, 0x01}, {2, 0x01, 0}} {
		fields, err := decodeFieldMask(mask, model, nil, 0)
		if fields != nil || err == nil || err.Error() != "invalid field mask for Record" {
			t.Fatalf("noncanonical single selection %x: %#v, %v", mask, fields, err)
		}
	}
}

func TestDecodeSingleFieldMaskKeepsNestedSelection(t *testing.T) {
	schemas := schema.New()
	model := &schema.Model{Name: "Record", Fields: []schema.Field{
		{ID: 9, Name: "child", Relation: true, TypeName: "Record"},
		{ID: 1, Name: "first"},
	}}
	schemas.RegisterModel(model)
	bitmap := testutil.Bytes(t)(codec.FieldMaskSet(nil, 9))
	mask := testSelectionMask(bitmap, codec.SelectionMaskChild{FieldID: 9, Mask: testSelectionMask([]byte{1})})
	fields, err := decodeFieldMask(mask, model, schemas, 0)
	if err != nil || len(fields) != 1 || fields[0].Name != "child" ||
		len(fields[0].Children) != 1 || fields[0].Children[0].Name != "first" ||
		fields[0].Children[0].Children != nil {
		t.Fatalf("nested single selection changed: %#v, %v", fields, err)
	}
}

func TestDecodeFieldMaskMissingMetadata(t *testing.T) {
	reg := NewAPIRegistry()
	if fields, err := reg.decodeFieldMask("missing", testSelectionMask([]byte{1})); err != nil || fields != nil {
		t.Fatalf("nil schema fields = %#v, want nil", fields)
	}

	s := schema.New()
	if err := reg.SetSchema(s); err != nil {
		t.Fatal(err)
	}
	if fields, err := reg.decodeFieldMask("missing", testSelectionMask([]byte{1})); err != nil || fields != nil {
		t.Fatalf("missing API fields = %#v, want nil", fields)
	}
	s.RegisterAPI(&schema.API{ID: 1, Name: "scalar"})
	if fields, err := reg.decodeFieldMask("scalar", testSelectionMask([]byte{1})); err != nil || fields != nil {
		t.Fatalf("scalar API fields = %#v, want nil", fields)
	}
	s.RegisterAPI(&schema.API{ID: 2, Name: "unknown", ReturnType: "Missing"})
	if fields, err := reg.decodeFieldMask("unknown", testSelectionMask([]byte{1})); err != nil || fields != nil {
		t.Fatalf("missing return type fields = %#v, want nil", fields)
	}
}

func TestDecodeFieldMaskTypeDeclaration(t *testing.T) {
	reg := NewAPIRegistry()
	s := schema.New()
	s.RegisterType(&schema.TypeDecl{Name: "Payload", Fields: []schema.Field{{ID: 1, Name: "id"}}})
	s.RegisterAPI(&schema.API{ID: 1, Name: "payload", ReturnType: "Payload"})
	if err := reg.SetSchema(s); err != nil {
		t.Fatal(err)
	}

	fields, err := reg.decodeFieldMask("payload", testSelectionMask([]byte{0b00000001}))
	if err != nil {
		t.Fatal(err)
	}
	if len(fields) != 1 || fields[0].Name != "id" {
		t.Fatalf("type declaration fields = %#v", fields)
	}
}

// --- ExportHandlers ---

func TestExportHandlers(t *testing.T) {
	rt := NewRouter()
	rt.Handle("ping", func(ctx context.Context, req *Request) error {
		return nil
	})
	handlers := rt.ExportHandlers()
	if _, ok := handlers["ping"]; !ok {
		t.Fatal("ExportHandlers should include registered handlers")
	}
}

// --- ParseBinaryRequest: truncated Float param ---

func TestParseBinaryRequestTruncatedFloat(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("calc", 1)
	reg.RegisterParams("calc", []ParamMeta{
		{Name: "amount", Type: "Float", FieldID: 1},
	})
	// API ID=1, mask=0, param field ID=1, then only 2 bytes (need 8 for float)
	body := []byte{0x01, 0x00, 0x01, 0xAA, 0xBB}
	_, err := reg.ParseBinaryRequest(body)
	if err == nil {
		t.Fatal("should error on truncated float param")
	}
}

// --- ParseBinaryRequest: truncated String param ---

func TestParseBinaryRequestTruncatedString(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("search", 1)
	reg.RegisterParams("search", []ParamMeta{
		{Name: "query", Type: "String", FieldID: 1},
	})
	// API ID=1, mask=0, param field ID=1, string len=100 but no data
	var body []byte
	body = append(body, 0x01, 0x00, 0x01) // api, mask, param field
	body = append(body, 0x64)             // string length=100
	_, err := reg.ParseBinaryRequest(body)
	if err == nil {
		t.Fatal("should error on truncated string param")
	}
}

// --- ParseBinaryRequest: truncated Boolean param ---

func TestParseBinaryRequestTruncatedBool(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("toggle", 1)
	reg.RegisterParams("toggle", []ParamMeta{
		{Name: "active", Type: "Boolean", FieldID: 1},
	})
	// API ID=1, mask=0, param field ID=1, no bool byte
	body := []byte{0x01, 0x00, 0x01}
	_, err := reg.ParseBinaryRequest(body)
	if err == nil {
		t.Fatal("should error on truncated bool param")
	}
}

func TestParseBinaryRequestRejectsNonCanonicalBool(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("toggle", 1)
	reg.RegisterParams("toggle", []ParamMeta{{Name: "active", Type: "Boolean", FieldID: 1}})
	if _, err := reg.ParseBinaryRequest([]byte{1, 0, 1, 2, 0}); err == nil {
		t.Fatal("non-canonical bool must fail")
	}
}

func TestParseBinaryRequestRejectsNonCanonicalBoolArray(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("toggle", 1)
	reg.RegisterParams("toggle", []ParamMeta{{Name: "active", Type: "Boolean", FieldID: 1, IsList: true}})
	if _, err := reg.ParseBinaryRequest([]byte{1, 0, 1, 1, 2, 0}); err == nil {
		t.Fatal("non-canonical bool array item must fail")
	}
}

func TestBinaryRequestsRejectUnsignedArrayCountOverflow(t *testing.T) {
	for _, typeName := range []string{"Int", "Duration", "Float", "DateTime", "String", "Enum", "Decimal", "Boolean", "UUID", "Bytes", "JSON", "Model"} {
		for _, count := range []uint64{codec.MaxArrayElements + 1, 1 << 31, 1 << 32, 1 << 63, math.MaxUint64} {
			t.Run(fmt.Sprintf("%s/%d", typeName, count), func(t *testing.T) {
				defer func() {
					if failure := recover(); failure != nil {
						t.Errorf("untrusted array count caused a panic: %v", failure)
					}
				}()
				registry := NewAPIRegistry()
				registry.Register("test", 1)
				registry.RegisterParams("test", []ParamMeta{{Name: "values", Type: typeName, IsList: true, FieldID: 1}})
				body := codec.AppendVarint([]byte{1, 0, 1}, count)
				body = append(body, 0)
				if _, err := registry.ParseBinaryRequest(body); err == nil {
					t.Fatal("oversized array count accepted")
				}
			})
		}
	}
}

func TestBinaryArrayOverflowReturnsBadRequestBeforeHandler(t *testing.T) {
	router := NewRouterWithOptions(RouterOptions{})
	router.Registry.Register("inspect", 1)
	router.Registry.RegisterParams("inspect", []ParamMeta{{Name: "values", Type: "Int", IsList: true, FieldID: 1}})
	called := false
	router.Handle("inspect", func(context.Context, *Request) error {
		called = true
		return nil
	})
	for _, count := range []uint64{1 << 63, math.MaxUint64} {
		body := codec.AppendVarint([]byte{1, 0, 1}, count)
		body = append(body, 0)
		request := httptest.NewRequest(http.MethodPost, "/luvia", bytes.NewReader(body))
		request.Header.Set("X-Luxo-Mode", "binary")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest || called {
			t.Fatalf("overflow reached handler or wrong status: %d, called=%v", response.Code, called)
		}
	}
}

func TestBinaryListPreflightsElementPayload(t *testing.T) {
	for _, kind := range []string{"Int", "Duration", "Float", "DateTime", "String", "Enum", "Decimal", "Boolean", "UUID", "Bytes", "JSON", "Model"} {
		t.Run(kind, func(t *testing.T) {
			width := 1
			if kind == "Float" {
				width = 8
			} else if kind == "UUID" {
				width = 16
			}
			for end := range 3 * width {
				data := append(codec.AppendVarint([]byte{42}, uint64(3)), make([]byte, end)...)
				value, consumed, err := readBinaryListParam(data, 1, ParamMeta{Name: "values", Type: kind})
				if value != nil || consumed != 0 || err == nil || !strings.Contains(err.Error(), "insufficient element bytes") {
					t.Fatalf("short payload not rejected before decoding: end=%d consumed=%d err=%v", end, consumed, err)
				}
			}
		})
	}
}

func TestBinaryListPreflightKeepsItemValidation(t *testing.T) {
	for _, kind := range []string{"Int", "Duration", "DateTime", "String", "Enum", "Decimal", "Boolean", "Bytes", "JSON", "Model"} {
		wire := []byte{1, 0x80}
		if kind == "DateTime" {
			wire = append(wire, 0x80)
		}
		_, _, err := readBinaryListParam(wire, 0, ParamMeta{Name: "values", Type: kind})
		if err == nil || strings.Contains(err.Error(), "insufficient element bytes") {
			t.Errorf("%s did not validate its encoded element: %v", kind, err)
		}
	}
}

// --- ParseBinaryRequest: field mask exceeds body ---

func TestParseBinaryRequestFieldMaskExceedsBody(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("test", 1)
	// API ID=1, mask length=5 but only 2 bytes remaining
	body := []byte{0x01, 0x05, 0xAA, 0xBB}
	_, err := reg.ParseBinaryRequest(body)
	if err == nil {
		t.Fatal("should error when field mask exceeds body")
	}
}

// --- ParseBinaryRequest: with actual field mask ---

func TestParseBinaryRequestWithFieldMask(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("getUser", 1)
	reg.RegisterParams("getUser", []ParamMeta{
		{Name: "id", Type: "Int", FieldID: 1},
	})
	// Build: API ID=1, recursive selection mask, params
	mask := testSelectionMask([]byte{0xFF})
	var body []byte
	body = append(body, 0x01) // API ID=1
	body = append(body, byte(len(mask)))
	body = append(body, mask...)
	body = append(body, 0x01) // param field ID=1
	body = append(body, 0x54) // svarint 42 (zigzag: 84 = 0x54)
	body = append(body, 0x00) // terminator

	req, err := reg.ParseBinaryRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	if !req.BinaryMode {
		t.Fatal("should be binary mode")
	}
	if !bytes.Equal(req.FieldMask, mask) {
		t.Fatalf("field mask = %v, want %v", req.FieldMask, mask)
	}
}

func TestParseBinaryRequestDecodesNestedFieldMask(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("getUser", 1)
	s := schema.New()
	s.RegisterModel(&schema.Model{Name: "Post", Fields: []schema.Field{{ID: 1, Name: "id"}, {ID: 2, Name: "title"}}})
	s.RegisterModel(&schema.Model{Name: "User", Fields: []schema.Field{
		{ID: 1, Name: "id"},
		{ID: 3, Name: "posts", Type: schema.FieldModel, TypeName: "Post", IsList: true, Relation: true},
	}})
	s.RegisterAPI(&schema.API{ID: 1, Name: "getUser", ReturnType: "User"})
	if err := reg.SetSchema(s); err != nil {
		t.Fatal(err)
	}
	child := testSelectionMask(testutil.Bytes(t)(codec.FieldMaskSet(nil, 2)))
	rootFields := testutil.Bytes(t)(codec.FieldMaskSet(nil, 1))
	rootFields = testutil.Bytes(t)(codec.FieldMaskSet(rootFields, 3))
	mask := testSelectionMask(rootFields, codec.SelectionMaskChild{FieldID: 3, Mask: child})

	req, err := reg.ParseBinaryRequest(mustEncodeBinaryRequest(t, 1, mask, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(req.Select) != 2 || req.Select[1].Name != "posts" || len(req.Select[1].Children) != 1 || req.Select[1].Children[0].Name != "title" {
		t.Fatalf("nested selection = %#v", req.Select)
	}
}

func TestParseBinaryRequestRejectsInvalidSelectionTree(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("getUser", 1)
	s := schema.New()
	s.RegisterModel(&schema.Model{Name: "User", Fields: []schema.Field{{ID: 1, Name: "id"}}})
	s.RegisterAPI(&schema.API{ID: 1, Name: "getUser", ReturnType: "User"})
	if err := reg.SetSchema(s); err != nil {
		t.Fatal(err)
	}

	unknown := testSelectionMask(testutil.Bytes(t)(codec.FieldMaskSet(nil, 2)))
	body := append([]byte{1, byte(len(unknown))}, unknown...)
	body = append(body, 0)
	if _, err := reg.ParseBinaryRequest(body); err == nil {
		t.Fatal("unknown selected field ID must fail")
	}
	malformed := []byte{1, 1, 0}
	body = append([]byte{1, byte(len(malformed))}, malformed...)
	body = append(body, 0)
	if _, err := reg.ParseBinaryRequest(body); err == nil {
		t.Fatal("malformed recursive mask must fail")
	}
}

func TestParseBinaryRequestAppliesPaginationParams(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("listUsers", 1)
	meta := []ParamMeta{{Name: "page", Type: "Int", FieldID: 1}, {Name: "pageSize", Type: "Int", FieldID: 2}}
	reg.RegisterParams("listUsers", meta)
	s := schema.New()
	if err := s.RegisterAPI(&schema.API{ID: 1, Name: "listUsers", Paginated: true, DefaultPageSize: defaultPageSize}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetSchema(s); err != nil {
		t.Fatal(err)
	}
	req, err := reg.ParseBinaryRequest(mustEncodeBinaryRequest(t, 1, nil, map[string]any{"page": 3, "pageSize": 40}, meta))
	if err != nil {
		t.Fatal(err)
	}
	if req.Page != 3 || req.PageSize != 40 {
		t.Fatalf("pagination = %d/%d, want 3/40", req.Page, req.PageSize)
	}
}

func TestAPIRegistryAppliesSchemaPaginationDefaults(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("browseUsers", 1)
	meta := []ParamMeta{{Name: "page", Type: "Int", FieldID: 1}, {Name: "pageSize", Type: "Int", FieldID: 2}}
	reg.RegisterParams("browseUsers", meta)
	s := schema.New()
	s.RegisterAPI(&schema.API{
		ID: 1, Name: "browseUsers", Paginated: true, DefaultPageSize: 50,
		Params: []schema.Param{
			{ID: 1, Name: "page", Type: schema.FieldInt, HasDefault: true},
			{ID: 2, Name: "pageSize", Type: schema.FieldInt, HasDefault: true},
		},
	})
	if err := reg.SetSchema(s); err != nil {
		t.Fatal(err)
	}

	binaryReq, err := reg.ParseBinaryRequest(mustEncodeBinaryRequest(t, 1, nil, nil, meta))
	if err != nil {
		t.Fatal(err)
	}
	if binaryReq.Page != 1 || binaryReq.PageSize != 50 {
		t.Fatalf("binary defaults = %d/%d, want 1/50", binaryReq.Page, binaryReq.PageSize)
	}

	jsonReq, err := ParseRequest(httptest.NewRequest(http.MethodPost, "/luvia", strings.NewReader(`{"$api":"browseUsers"}`)))
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.prepareJSONRequest(jsonReq); err != nil {
		t.Fatal(err)
	}
	if jsonReq.Page != 1 || jsonReq.PageSize != 50 {
		t.Fatalf("JSON defaults = %d/%d, want 1/50", jsonReq.Page, jsonReq.PageSize)
	}
	canonical, err := reg.ParseBinaryRequest(jsonReq.BinaryRequest())
	if err != nil {
		t.Fatal(err)
	}
	if canonical.Page != 1 || canonical.PageSize != 50 {
		t.Fatalf("canonical JSON request defaults = %d/%d, want 1/50", canonical.Page, canonical.PageSize)
	}
}

func TestAPIRegistryPreservesExplicitPagination(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("browseUsers", 1)
	meta := []ParamMeta{{Name: "page", Type: "Int", FieldID: 1}, {Name: "pageSize", Type: "Int", FieldID: 2}}
	reg.RegisterParams("browseUsers", meta)
	s := schema.New()
	s.RegisterAPI(&schema.API{ID: 1, Name: "browseUsers", Paginated: true, DefaultPageSize: 50})
	if err := reg.SetSchema(s); err != nil {
		t.Fatal(err)
	}

	binaryReq, err := reg.ParseBinaryRequest(mustEncodeBinaryRequest(t, 1, nil, map[string]any{"page": 3, "pageSize": 7}, meta))
	if err != nil {
		t.Fatal(err)
	}
	if binaryReq.Page != 3 || binaryReq.PageSize != 7 {
		t.Fatalf("binary pagination = %d/%d, want 3/7", binaryReq.Page, binaryReq.PageSize)
	}

	jsonReq, err := ParseRequest(httptest.NewRequest(http.MethodPost, "/luvia", strings.NewReader(`{"$api":"browseUsers","page":3,"pageSize":7}`)))
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.prepareJSONRequest(jsonReq); err != nil {
		t.Fatal(err)
	}
	if jsonReq.Page != 3 || jsonReq.PageSize != 7 {
		t.Fatalf("JSON pagination = %d/%d, want 3/7", jsonReq.Page, jsonReq.PageSize)
	}
	canonical, err := reg.ParseBinaryRequest(jsonReq.BinaryRequest())
	if err != nil {
		t.Fatal(err)
	}
	if canonical.Page != 3 || canonical.PageSize != 7 {
		t.Fatalf("canonical JSON pagination = %d/%d, want 3/7", canonical.Page, canonical.PageSize)
	}
}

func TestAPIRegistryRejectsInvalidSchemaPaginationDefaults(t *testing.T) {
	for _, invalid := range []int{0, 101} {
		reg := NewAPIRegistry()
		reg.Register("browseUsers", 1)
		s := schema.New()
		s.RegisterAPI(&schema.API{ID: 1, Name: "browseUsers", Paginated: true, DefaultPageSize: invalid})
		if err := reg.SetSchema(s); err != nil {
			t.Fatal(err)
		}
		req, err := reg.ParseBinaryRequest([]byte{1, 0, 0})
		if err != nil {
			t.Fatal(err)
		}
		if req.PageSize != defaultPageSize {
			t.Fatalf("default %d produced page size %d, want %d", invalid, req.PageSize, defaultPageSize)
		}
	}
}

func TestRequestControlsRespectQueryCapabilities(t *testing.T) {
	filters := []schema.QueryFilter{{Field: "label", Type: "String", Operators: []string{"eq"}}}
	sorters := []string{"rank"}
	for _, tc := range []struct {
		name             string
		query            *schema.QueryCapabilities
		filters, sorters bool
	}{
		{"custom", nil, false, false},
		{"empty", &schema.QueryCapabilities{}, false, false},
		{"filter", &schema.QueryCapabilities{Filters: filters}, true, false},
		{"sort", &schema.QueryCapabilities{Sorters: sorters}, false, true},
		{"both", &schema.QueryCapabilities{Filters: filters, Sorters: sorters}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := NewAPIRegistry()
			reg.Register("listParcels", 1)
			s := schema.New()
			s.RegisterAPI(&schema.API{ID: 1, Name: "listParcels", Paginated: true, Query: tc.query})
			if err := reg.SetSchema(s); err != nil {
				t.Fatal(err)
			}
			for _, test := range []struct {
				name     string
				params   map[string]any
				accepted bool
			}{
				{"plain", nil, true},
				{"empty", map[string]any{"$filters": []Filter{}, "$sorters": []Sorter{}}, true},
				{"filters", map[string]any{"$filters": []Filter{{Field: "label", Operator: "eq", Value: "red"}}}, tc.filters},
				{"sorters", map[string]any{"$sorters": []Sorter{{Field: "rank", Order: "asc"}}}, tc.sorters},
			} {
				t.Run(test.name, func(t *testing.T) { checkQueryControls(t, reg, test.params, test.accepted) })
			}
		})
	}
}

func checkQueryControls(t *testing.T, reg *APIRegistry, params map[string]any, accepted bool) {
	t.Helper()
	binary := mustEncodeBinaryRequest(t, 1, nil, params, nil)
	_, err := reg.ParseBinaryRequest(binary)
	if (err == nil) != accepted {
		t.Errorf("Binary: want accepted=%v, got %v", accepted, err)
	}
	data := map[string]any{"$api": "listParcels"}
	for key, value := range params {
		data[key] = value
	}
	body, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []struct {
		name    string
		prepare func(*Request) error
	}{
		{"local JSON", reg.prepareLocalJSONRequest},
		{"forwarded JSON", reg.prepareJSONRequest},
	} {
		req, err := ParseRequest(makeReq(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		if err := path.prepare(req); (err == nil) != accepted {
			t.Errorf("%s: want accepted=%v, got %v", path.name, accepted, err)
		}
		if !accepted && (req.BinaryRequest() != nil || req.BinaryParams() != nil) {
			t.Errorf("%s: unsupported request was prepared", path.name)
		}
		if accepted && req.BinaryRequest() != nil {
			if _, err := reg.ParseBinaryRequest(req.BinaryRequest()); err != nil {
				t.Fatalf("forwarding: %v", err)
			}
		}
	}
}

func TestBinaryRequestRoundTripsFiltersAndSorters(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("listUsers", 1)
	params := map[string]any{
		"$filters": []Filter{
			{Field: "age", Operator: "gte", Value: "18"},
			{Field: "name", Operator: "contains", Value: "lin"},
		},
		"$sorters": []Sorter{{Field: "createdAt", Order: "desc"}},
	}
	req, err := reg.ParseBinaryRequest(mustEncodeBinaryRequest(t, 1, nil, params, nil))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(req.Filters, params["$filters"]) {
		t.Fatalf("filters = %#v", req.Filters)
	}
	if !reflect.DeepEqual(req.Sorters, params["$sorters"]) {
		t.Fatalf("sorters = %#v", req.Sorters)
	}
}

func TestJSONListControlsPreserveValuesThroughCanonicalRequest(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("listUsers", 1)
	reg.RegisterParams("listUsers", []ParamMeta{{Name: "page", Type: "Int", FieldID: 1}, {Name: "pageSize", Type: "Int", FieldID: 2}})
	for _, token := range []string{"9223372036854775807", "123456789012345678901234567890", "0.123456789012345678901", "1e9999", "-0", "true", `"\u6771\u4eac"`} {
		body := `{"$api":"listUsers","$filters":[{"FIELD":"name","Op":"eq","VALUE":` + token + `}],` +
			`"$sorters":[{"Field":"name","ORDER":"desc"}],"page":2,"pageSize":7}`
		original, err := ParseRequest(makeReq(body))
		if err != nil {
			t.Fatal(err)
		}
		if err := reg.prepareJSONRequest(original); err != nil {
			t.Fatal(err)
		}
		forwarded, err := reg.ParseBinaryRequest(original.BinaryRequest())
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(forwarded.Filters, original.Filters) || !reflect.DeepEqual(forwarded.Sorters, original.Sorters) ||
			forwarded.Page != original.Page || forwarded.PageSize != original.PageSize {
			t.Fatalf("list controls changed during forwarding: %s / %+v", token, forwarded)
		}
	}
}

func TestBinaryRequestRejectsInvalidListControls(t *testing.T) {
	invalid := []map[string]any{
		{"$filters": []Filter{{Field: "name", Operator: "unknown", Value: "x"}}},
		{"$filters": []Filter{{Field: "", Operator: "eq", Value: "x"}}},
		{"$sorters": []Sorter{{Field: "name", Order: "sideways"}}},
		{"$sorters": []Sorter{{Field: "", Order: "asc"}}},
	}
	for _, params := range invalid {
		if _, err := EncodeBinaryRequest(1, nil, params, nil); err == nil {
			t.Fatalf("invalid controls unexpectedly encoded: %#v", params)
		}
	}
	if _, err := EncodeBinaryRequest(1, nil, map[string]any{"$filters": []any{}}, nil); err == nil {
		t.Fatal("untyped filters must be rejected")
	}
}

func TestParseBinaryRequestRejectsMalformedListControls(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("listUsers", 1)
	var body []byte
	body = codec.AppendVarint(body, 1)
	body = codec.AppendVarint(body, 0)
	body = codec.AppendVarint(body, BinarySortersFieldID)
	body = codec.AppendVarint(body, 1)
	body = codec.AppendBytes(body, []byte("name"))
	body = codec.AppendVarint(body, 2)
	body = append(body, 0)
	if _, err := reg.ParseBinaryRequest(body); err == nil {
		t.Fatal("non-canonical sorter order must fail")
	}
}

func TestParseBinaryRequestRejectsAllMalformedListControlShapes(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("listUsers", 1)
	request := func(fieldID int, payload []byte) []byte {
		body := []byte{1, 0}
		body = codec.AppendVarint(body, uint64(fieldID))
		body = append(body, payload...)
		return append(body, 0)
	}
	filter := func(field string, operator uint64, value string) []byte {
		payload := codec.AppendVarint(nil, 1)
		payload = codec.AppendBytes(payload, []byte(field))
		payload = codec.AppendVarint(payload, operator)
		return codec.AppendBytes(payload, []byte(value))
	}
	sorter := func(field string, descending byte) []byte {
		payload := codec.AppendVarint(nil, 1)
		payload = codec.AppendBytes(payload, []byte(field))
		return append(payload, descending)
	}
	tests := [][]byte{
		request(BinaryFiltersFieldID, codec.AppendVarint(nil, 1001)),
		request(BinaryFiltersFieldID, filter("", 1, "x")),
		request(BinaryFiltersFieldID, filter("name", 11, "x")),
		request(BinaryFiltersFieldID, []byte{1, 4, 'n'}),
		request(BinaryFiltersFieldID, []byte{1, 1, 'n', 1, 3, 'x'}),
		request(BinarySortersFieldID, codec.AppendVarint(nil, 101)),
		request(BinarySortersFieldID, sorter("", 0)),
		request(BinarySortersFieldID, sorter("name", 2)),
	}
	for _, body := range tests {
		if _, err := reg.ParseBinaryRequest(body); err == nil {
			t.Fatalf("malformed controls accepted: %v", body)
		}
	}

	duplicateFilters := []byte{1, 0}
	duplicateFilters = codec.AppendVarint(duplicateFilters, BinaryFiltersFieldID)
	duplicateFilters = codec.AppendVarint(duplicateFilters, 0)
	duplicateFilters = codec.AppendVarint(duplicateFilters, BinaryFiltersFieldID)
	duplicateFilters = codec.AppendVarint(duplicateFilters, 0)
	duplicateFilters = append(duplicateFilters, 0)
	if _, err := reg.ParseBinaryRequest(duplicateFilters); err == nil {
		t.Fatal("duplicate filters accepted")
	}

	duplicateSorters := []byte{1, 0}
	duplicateSorters = codec.AppendVarint(duplicateSorters, BinarySortersFieldID)
	duplicateSorters = codec.AppendVarint(duplicateSorters, 0)
	duplicateSorters = codec.AppendVarint(duplicateSorters, BinarySortersFieldID)
	duplicateSorters = codec.AppendVarint(duplicateSorters, 0)
	duplicateSorters = append(duplicateSorters, 0)
	if _, err := reg.ParseBinaryRequest(duplicateSorters); err == nil {
		t.Fatal("duplicate sorters accepted")
	}
}

// --- EncodeBinaryRequest: int type coercion ---

func TestEncodeBinaryRequestIntCoercion(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("test", 1)
	meta := []ParamMeta{
		{Name: "id", Type: "Int", FieldID: 1},
	}
	reg.RegisterParams("test", meta)

	// Test with plain int (not int64)
	body := mustEncodeBinaryRequest(t, 1, nil, map[string]any{"id": 42}, meta)
	req, err := reg.ParseBinaryRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := req.ParamInt("id")
	if id != 42 {
		t.Fatalf("id = %d, want 42", id)
	}
}

// --- EncodeBinaryRequest: missing param skipped ---

func TestEncodeBinaryRequestMissingParam(t *testing.T) {
	meta := []ParamMeta{
		{Name: "id", Type: "Int", FieldID: 1},
		{Name: "name", Type: "String", FieldID: 2},
	}
	// Only provide "id", not "name"
	body := mustEncodeBinaryRequest(t, 1, nil, map[string]any{"id": int64(1)}, meta)
	if len(body) == 0 {
		t.Fatal("should produce encoded body")
	}
}

func TestEncodeBinaryRequestFloat(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("calc", 1)
	meta := []ParamMeta{
		{Name: "amount", Type: "Float", FieldID: 1},
		{Name: "active", Type: "Boolean", FieldID: 2},
	}
	reg.RegisterParams("calc", meta)

	body := mustEncodeBinaryRequest(t, 1, nil, map[string]any{
		"amount": 99.5,
		"active": true,
	}, meta)

	req, err := reg.ParseBinaryRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	amount, _ := req.ParamFloat("amount")
	if amount != 99.5 {
		t.Fatalf("amount = %f", amount)
	}
	active, _ := req.ParamBool("active")
	if !active {
		t.Fatal("active should be true")
	}
}

// --- readBinaryParam: DateTime, Enum, Duration, UUID, Decimal ---

func TestReadBinaryParamDateTime(t *testing.T) {
	unixSec := int64(1776427200) // 2026-04-17T12:00:00Z
	var buf []byte
	buf = testutil.Bytes(t)(codec.AppendDateTime(buf, time.Unix(unixSec, 0)))

	val, n, err := readBinaryParam(buf, 0, ParamMeta{Name: "date", Type: "DateTime"})
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("should consume bytes")
	}
	if val != time.Unix(unixSec, 0).UTC() {
		t.Fatalf("got %v, want native time.Time", val)
	}
}

func TestReadBinaryParamEnum(t *testing.T) {
	var buf []byte
	buf = codec.AppendBytes(buf, []byte("admin"))

	val, n, err := readBinaryParam(buf, 0, ParamMeta{Name: "role", Type: "Enum"})
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("should consume bytes")
	}
	if val != "admin" {
		t.Fatalf("got %v, want admin", val)
	}
}

func TestReadBinaryParamDuration(t *testing.T) {
	var buf []byte
	buf = codec.AppendSvarint(buf, 3600)

	val, n, err := readBinaryParam(buf, 0, ParamMeta{Name: "dur", Type: "Duration"})
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("should consume bytes")
	}
	if val != time.Duration(3600) {
		t.Fatalf("got %v, want 3600", val)
	}
}

func TestReadBinaryParamUUID(t *testing.T) {
	var buf []byte
	buf = codec.AppendUUID(buf, [16]byte{0x55, 0x0e, 0x84, 0x00, 0xe2, 0x9b, 0x41, 0xd4, 0xa7, 0x16, 0x44, 0x66, 0x55, 0x44, 0x00, 0x00})

	val, n, err := readBinaryParam(buf, 0, ParamMeta{Name: "id", Type: "UUID"})
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("should consume bytes")
	}
	if val != uuid.MustParse("550e8400-e29b-41d4-a716-446655440000") {
		t.Fatalf("got %v", val)
	}
}

func TestReadBinaryParamJSONPreservesRawJSON(t *testing.T) {
	var buf []byte
	buf = codec.AppendBytes(buf, []byte(`{"name":"luxo"}`))
	val, _, err := readBinaryParam(buf, 0, ParamMeta{Name: "input", Type: "JSON"})
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := val.(json.RawMessage); !ok || string(got) != `{"name":"luxo"}` {
		t.Fatalf("JSON param = %#v", val)
	}
}

func TestStructuredBinaryParamsPreserveNativeMessages(t *testing.T) {
	message := BinaryMessage{0, 1, 4, 'l', 'u', 'x', 'o', 0}
	messages := BinaryMessages{message, BinaryMessage{0, 1, 2, 'g', 'o', 0}}
	meta := []ParamMeta{
		{Name: "input", Type: "Model", TypeName: "CreateInput", FieldID: 1},
		{Name: "inputs", Type: "Model", TypeName: "CreateInput", FieldID: 2, IsList: true},
	}
	body := mustEncodeBinaryRequest(t, 9, nil, map[string]any{
		"input":  message,
		"inputs": messages,
	}, meta)
	registry := NewAPIRegistry()
	registry.Register("create", 9)
	registry.RegisterParams("create", meta)
	req, err := registry.ParseBinaryRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	got, present, err := req.ParamMessage("input", false, false)
	if err != nil || !present || !bytes.Equal(got, message) {
		t.Fatalf("message = %v, %v, %v", got, present, err)
	}
	gotList, present, err := req.ParamMessageArray("inputs", false, false)
	if err != nil || !present || !reflect.DeepEqual(gotList, messages) {
		t.Fatalf("messages = %v, %v, %v", gotList, present, err)
	}
}

func TestStructuredBinaryParamsRejectInvalidMessageContainers(t *testing.T) {
	listMeta := []ParamMeta{{Name: "inputs", Type: "Model", TypeName: "CreateInput", FieldID: 1, IsList: true}}
	if _, err := EncodeBinaryRequest(9, nil, map[string]any{"inputs": []any{BinaryMessage{0}}}, listMeta); err == nil {
		t.Fatal("non-canonical structured message list was encoded")
	}
	if _, _, err := readBinaryParam(nil, 0, ParamMeta{Name: "input", Type: "Model", TypeName: "CreateInput"}); err == nil {
		t.Fatal("truncated structured message was decoded")
	}
	body := codec.AppendVarint(nil, uint64(1))
	if _, _, err := readBinaryParam(body, 0, ParamMeta{Name: "inputs", Type: "Model", TypeName: "CreateInput", IsList: true}); err == nil {
		t.Fatal("truncated structured message list was decoded")
	}
}

func TestJSONParamsRoundTripPreservesRawDocuments(t *testing.T) {
	meta := []ParamMeta{
		{Name: "input", Type: "JSON", FieldID: 1},
		{Name: "inputs", Type: "JSON", FieldID: 2, IsList: true},
	}
	body := mustEncodeBinaryRequest(t, 9, nil, map[string]any{
		"input":  json.RawMessage(`{"name":"one"}`),
		"inputs": []json.RawMessage{json.RawMessage(`{"name":"two"}`), json.RawMessage(`{"name":"three"}`)},
	}, meta)
	registry := NewAPIRegistry()
	registry.Register("create", 9)
	registry.RegisterParams("create", meta)
	req, err := registry.ParseBinaryRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	one, err := req.ParamRawJSON("input")
	if err != nil {
		t.Fatal(err)
	}
	many, err := req.ParamRawJSONArray("inputs")
	if err != nil {
		t.Fatal(err)
	}
	if string(one) != `{"name":"one"}` || !reflect.DeepEqual(many, []json.RawMessage{json.RawMessage(`{"name":"two"}`), json.RawMessage(`{"name":"three"}`)}) {
		t.Fatalf("round trip = %#v / %#v", one, many)
	}
}

func TestTypedJSONListEncoding(t *testing.T) {
	meta := []ParamMeta{{Name: "values", Type: "JSON", FieldID: 1, IsList: true}}
	registry := NewAPIRegistry()
	registry.Register("read", 9)
	registry.RegisterParams("read", meta)
	for _, documents := range [][]json.RawMessage{
		{}, {[]byte("null")}, {[]byte(`123456789012345678901234567890`), []byte(`1.234567890123456789`), []byte(`{"text":"東京"}`)},
	} {
		body := mustEncodeBinaryRequest(t, 9, nil, map[string]any{"values": documents}, meta)
		req, err := registry.ParseBinaryRequest(body)
		if err != nil {
			t.Fatal(err)
		}
		got, err := req.ParamRawJSONArray("values")
		if err != nil || !reflect.DeepEqual(got, documents) {
			t.Fatalf("documents changed: %q, %v", got, err)
		}
	}
	for _, invalid := range [][]json.RawMessage{
		{nil}, {[]byte(`1 2`)}, {[]byte(`"\uD800"`)}, {[]byte{'"', 0xff, '"'}}, make([]json.RawMessage, codec.MaxArrayElements+1),
	} {
		body, err := EncodeBinaryRequest(9, nil, map[string]any{"values": invalid}, meta)
		if err == nil || body != nil {
			t.Fatal("invalid JSON list published a request")
		}
	}
}

func TestNullableBinaryParamsDistinguishNullPresentAndAbsent(t *testing.T) {
	meta := []ParamMeta{
		{Name: "nickname", Type: "String", FieldID: 1, Nullable: true},
		{Name: "age", Type: "Int", FieldID: 2, Nullable: true},
		{Name: "bio", Type: "String", FieldID: 3, Nullable: true},
	}
	body := mustEncodeBinaryRequest(t, 10, nil, map[string]any{
		"nickname": nil,
		"age":      int64(42),
	}, meta)
	registry := NewAPIRegistry()
	registry.Register("update", 10)
	registry.RegisterParams("update", meta)
	req, err := registry.ParseBinaryRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	if !req.HasParam("nickname") || !req.ParamIsNull("nickname") {
		t.Fatal("explicit null was not preserved")
	}
	if !req.HasParam("age") || req.ParamIsNull("age") {
		t.Fatal("present value marker was not preserved")
	}
	if req.HasParam("bio") || req.ParamIsNull("bio") {
		t.Fatal("absent param must remain absent")
	}
	if req.ParamIsNull("unregistered") {
		t.Fatal("unregistered parameter was treated as explicit null")
	}
	if _, err := req.ParamString("nickname"); err == nil {
		t.Fatal("explicit null was accepted by the non-null string getter")
	}
	age, err := req.ParamInt("age")
	if err != nil || age != 42 {
		t.Fatalf("age = %v, err = %v", age, err)
	}
}

func TestNullableBinaryParamRequiresMarker(t *testing.T) {
	registry := NewAPIRegistry()
	registry.Register("update", 10)
	registry.RegisterParams("update", []ParamMeta{{Name: "name", Type: "String", FieldID: 1, Nullable: true}})
	if _, err := registry.ParseBinaryRequest([]byte{10, 0, 1}); err == nil {
		t.Fatal("missing nullable marker should fail")
	}
}

func TestNullableJSONBinaryParamsNormalizeNull(t *testing.T) {
	meta := []ParamMeta{{Name: "document", Type: "JSON", FieldID: 1, Nullable: true}, {Name: "missing", Type: "JSON", FieldID: 2, Nullable: true}}
	registry := NewAPIRegistry()
	registry.Register("update", 10)
	registry.RegisterParams("update", meta)
	for _, text := range []string{"null", " \t\r\nnull \t\r\n"} {
		wire := mustEncodeBinaryRequest(t, 10, nil, map[string]any{"document": json.RawMessage(text)}, meta)
		if !bytes.Equal(wire, []byte{10, 0, 1, 0, 0}) {
			t.Fatalf("nullable JSON wire: %x", wire)
		}
		legacy := append(append([]byte{10, 0, 1, 1}, codec.AppendBytes(nil, []byte(text))...), 0)
		for _, input := range [][]byte{wire, legacy} {
			req, err := registry.ParseBinaryRequest(input)
			if err != nil {
				t.Fatal(err)
			}
			if !req.HasParam("document") || !req.ParamIsNull("document") || req.HasParam("missing") || req.ParamIsNull("missing") {
				t.Fatal("explicit null, present null and missing were confused")
			}
		}
	}
	legacy := append(append([]byte{10, 0, 1, 1}, codec.AppendBytes(nil, []byte("null false"))...), 0)
	if _, err := registry.ParseBinaryRequest(legacy); err == nil {
		t.Fatal("malformed former null payload accepted")
	}
}

func TestParseBinaryRequestRejectsMalformedParamEnvelope(t *testing.T) {
	registry := NewAPIRegistry()
	registry.Register("update", 10)
	registry.RegisterParams("update", []ParamMeta{{Name: "name", Type: "String", FieldID: 1, Nullable: true}})

	tests := []struct {
		name string
		body []byte
	}{
		{name: "missing terminator", body: []byte{10, 0}},
		{name: "truncated field id", body: []byte{10, 0, 0x80}},
		{name: "trailing bytes", body: []byte{10, 0, 0, 0}},
		{name: "invalid nullable marker", body: []byte{10, 0, 1, 2, 0}},
		{name: "duplicate field", body: []byte{10, 0, 1, 0, 1, 0, 0}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := registry.ParseBinaryRequest(tt.body); err == nil {
				t.Fatal("malformed request should fail")
			}
		})
	}
}

func TestReadBinaryParamDecimal(t *testing.T) {
	var buf []byte
	buf = codec.AppendBytes(buf, []byte("123.456"))

	val, n, err := readBinaryParam(buf, 0, ParamMeta{Name: "price", Type: "Decimal"})
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("should consume bytes")
	}
	if !val.(decimal.Decimal).Equal(decimal.RequireFromString("123.456")) {
		t.Fatalf("got %v", val)
	}
}

func TestReadBinaryParamUnknownType(t *testing.T) {
	_, _, err := readBinaryParam([]byte{0x01}, 0, ParamMeta{Name: "x", Type: "UnknownType"})
	if err == nil {
		t.Fatal("should error on unknown type")
	}
}

func TestParseBinaryRequestListParams(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("allLists", 7)
	reg.RegisterParams("allLists", []ParamMeta{
		{Name: "ints", Type: "Int", FieldID: 1, IsList: true},
		{Name: "floats", Type: "Float", FieldID: 2, IsList: true},
		{Name: "strings", Type: "String", FieldID: 3, IsList: true},
		{Name: "bools", Type: "Boolean", FieldID: 4, IsList: true},
		{Name: "dates", Type: "DateTime", FieldID: 5, IsList: true},
		{Name: "durations", Type: "Duration", FieldID: 6, IsList: true},
		{Name: "uuids", Type: "UUID", FieldID: 7, IsList: true},
		{Name: "decimals", Type: "Decimal", FieldID: 8, IsList: true},
		{Name: "bytes", Type: "Bytes", FieldID: 9, IsList: true},
	})

	var enc codec.Encoder
	enc.WriteFieldIntArray(1, []int64{1, -2})
	enc.WriteFieldFloatArray(2, []float64{1.5, -2.25})
	enc.WriteFieldStringArray(3, []string{"a", "bb"})
	enc.WriteFieldBoolArray(4, []bool{true, false})
	enc.WriteFieldDateTimeArray(5, []time.Time{time.Unix(0, 0), time.Unix(1_700_000_000, 0)})
	enc.WriteFieldIntArray(6, []int64{10, 20})
	uuidA := [16]byte{0x55, 0x0e, 0x84, 0x00, 0xe2, 0x9b, 0x41, 0xd4, 0xa7, 0x16, 0x44, 0x66, 0x55, 0x44, 0x00, 0x00}
	enc.WriteFieldUUIDArray(7, [][16]byte{uuidA})
	enc.WriteFieldStringArray(8, []string{"1.25", "2.50"})
	enc.WriteFieldBytesArray(9, [][]byte{{1, 2}, {3}})
	enc.WriteEnd()
	body := []byte{7, 0}
	body = append(body, enc.Bytes()...)

	req, err := reg.ParseBinaryRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	wants := map[string]any{
		"ints":      []int64{1, -2},
		"floats":    []float64{1.5, -2.25},
		"strings":   []string{"a", "bb"},
		"bools":     []bool{true, false},
		"durations": []time.Duration{10, 20},
		"decimals":  []decimal.Decimal{decimal.RequireFromString("1.25"), decimal.RequireFromString("2.50")},
		"bytes":     [][]byte{{1, 2}, {3}},
	}
	for name, want := range wants {
		got, ok := req.findParam(name)
		if !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v, want %#v", name, got, want)
		}
	}
	if got, _ := req.findParam("dates"); !reflect.DeepEqual(got, []time.Time{time.Unix(0, 0).UTC(), time.Unix(1_700_000_000, 0).UTC()}) {
		t.Errorf("dates = %#v", got)
	}
	if got, _ := req.findParam("uuids"); !reflect.DeepEqual(got, []uuid.UUID{uuid.MustParse("550e8400-e29b-41d4-a716-446655440000")}) {
		t.Errorf("uuids = %#v", got)
	}
}

// --- legacyAssignBinaryParam ---

func TestLegacyAssignBinaryParamStringPtr(t *testing.T) {
	var s *string
	err := legacyAssignBinaryParam("hello", &s)
	if err != nil {
		t.Fatal(err)
	}
	if s == nil || *s != "hello" {
		t.Fatalf("got %v", s)
	}
}

func TestLegacyAssignBinaryParamInt64Ptr(t *testing.T) {
	var i *int64
	err := legacyAssignBinaryParam(int64(42), &i)
	if err != nil {
		t.Fatal(err)
	}
	if i == nil || *i != 42 {
		t.Fatalf("got %v", i)
	}
}

func TestLegacyAssignBinaryParamFloat64Ptr(t *testing.T) {
	var f *float64
	err := legacyAssignBinaryParam(float64(3.14), &f)
	if err != nil {
		t.Fatal(err)
	}
	if f == nil || *f != 3.14 {
		t.Fatalf("got %v", f)
	}
}

func TestLegacyAssignBinaryParamBoolPtr(t *testing.T) {
	var b *bool
	err := legacyAssignBinaryParam(true, &b)
	if err != nil {
		t.Fatal(err)
	}
	if b == nil || !*b {
		t.Fatalf("got %v", b)
	}
}

func TestLegacyAssignBinaryParamStringDirect(t *testing.T) {
	var s string
	err := legacyAssignBinaryParam("world", &s)
	if err != nil {
		t.Fatal(err)
	}
	if s != "world" {
		t.Fatalf("got %q", s)
	}
}

func TestLegacyAssignBinaryParamInt64Direct(t *testing.T) {
	var i int64
	err := legacyAssignBinaryParam(int64(99), &i)
	if err != nil {
		t.Fatal(err)
	}
	if i != 99 {
		t.Fatalf("got %d", i)
	}
}

func TestLegacyAssignBinaryParamFloat64Direct(t *testing.T) {
	var f float64
	err := legacyAssignBinaryParam(float64(2.71), &f)
	if err != nil {
		t.Fatal(err)
	}
	if f != 2.71 {
		t.Fatalf("got %f", f)
	}
}

func TestLegacyAssignBinaryParamBoolDirect(t *testing.T) {
	var b bool
	err := legacyAssignBinaryParam(true, &b)
	if err != nil {
		t.Fatal(err)
	}
	if !b {
		t.Fatal("should be true")
	}
}

func TestLegacyAssignBinaryParamTypeMismatch(t *testing.T) {
	// Assigning int64 to *string should silently return nil (no error, no assignment)
	var s string
	err := legacyAssignBinaryParam(int64(42), &s)
	if err != nil {
		t.Fatal("should not error on type mismatch")
	}
	if s != "" {
		t.Fatalf("should not assign, got %q", s)
	}
}

// --- EncodeBinaryRequest: Duration, DateTime, Enum, UUID, Decimal types ---

func TestEncodeBinaryRequestDuration(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("setTimer", 1)
	meta := []ParamMeta{
		{Name: "dur", Type: "Duration", FieldID: 1},
	}
	reg.RegisterParams("setTimer", meta)

	body := mustEncodeBinaryRequest(t, 1, nil, map[string]any{"dur": int64(3600)}, meta)
	req, err := reg.ParseBinaryRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	v, err := req.ParamDuration("dur")
	if err != nil {
		t.Fatal(err)
	}
	if v != 3600 {
		t.Fatalf("dur = %d, want 3600", v)
	}
}

func TestEncodeBinaryRequestDateTime(t *testing.T) {
	meta := []ParamMeta{
		{Name: "date", Type: "DateTime", FieldID: 1},
	}
	body := mustEncodeBinaryRequest(t, 1, nil, map[string]any{"date": "2026-01-01T00:00:00Z"}, meta)
	if len(body) == 0 {
		t.Fatal("should encode DateTime")
	}
}

func TestEncodeBinaryRequestEnum(t *testing.T) {
	meta := []ParamMeta{
		{Name: "role", Type: "Enum", FieldID: 1},
	}
	body := mustEncodeBinaryRequest(t, 1, nil, map[string]any{"role": "ADMIN"}, meta)
	if len(body) == 0 {
		t.Fatal("should encode Enum")
	}
}

func TestEncodeBinaryRequestUUID(t *testing.T) {
	meta := []ParamMeta{
		{Name: "id", Type: "UUID", FieldID: 1},
	}
	body := mustEncodeBinaryRequest(t, 1, nil, map[string]any{"id": "550e8400-e29b-41d4-a716-446655440000"}, meta)
	if len(body) == 0 {
		t.Fatal("should encode UUID")
	}
}

func TestEncodeBinaryRequestDecimal(t *testing.T) {
	meta := []ParamMeta{
		{Name: "price", Type: "Decimal", FieldID: 1},
	}
	body := mustEncodeBinaryRequest(t, 1, nil, map[string]any{"price": "99.99"}, meta)
	if len(body) == 0 {
		t.Fatal("should encode Decimal")
	}
}

func TestEncodeBinaryRequestIntFloat64(t *testing.T) {
	// float64 coercion for Int type (common from JSON)
	reg := NewAPIRegistry()
	reg.Register("test", 1)
	meta := []ParamMeta{
		{Name: "id", Type: "Int", FieldID: 1},
	}
	reg.RegisterParams("test", meta)

	body := mustEncodeBinaryRequest(t, 1, nil, map[string]any{"id": float64(42)}, meta)
	req, err := reg.ParseBinaryRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := req.ParamInt("id")
	if id != 42 {
		t.Fatalf("id = %d, want 42", id)
	}
}

func TestEncodeBinaryRequestDurationInt(t *testing.T) {
	// Duration with plain int
	meta := []ParamMeta{
		{Name: "dur", Type: "Duration", FieldID: 1},
	}
	body := mustEncodeBinaryRequest(t, 1, nil, map[string]any{"dur": 100}, meta)
	if len(body) == 0 {
		t.Fatal("should encode Duration with plain int")
	}
}

func TestEncodeBinaryRequestRejectsDurationFloat64(t *testing.T) {
	meta := []ParamMeta{
		{Name: "dur", Type: "Duration", FieldID: 1},
	}
	if _, err := EncodeBinaryRequest(1, nil, map[string]any{"dur": float64(500)}, meta); err == nil {
		t.Fatal("should reject lossy Duration representation")
	}
}

// --- ParseBinaryRequest: field mask size exceeds limit ---

func TestParseBinaryRequestFieldMaskSizeLimit(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("test", 1)

	// Build body: API ID=1, mask length = maxFieldMaskSize+1
	var body []byte
	body = codec.AppendVarint(body, 1)     // API ID
	body = codec.AppendVarint(body, 10241) // mask length > 10*1024
	// Append enough bytes to make it valid
	body = append(body, make([]byte, 10241)...)

	_, err := reg.ParseBinaryRequest(body)
	if err == nil {
		t.Fatal("should error on field mask size exceeding limit")
	}
	if !strings.Contains(err.Error(), "exceeds limit") {
		t.Errorf("unexpected error: %v", err)
	}
}

// --- ParseBinaryRequest: field mask length > body length ---

func TestParseBinaryRequestFieldMaskLenOverflow(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("test", 1)

	// mask length > remaining body
	var body []byte
	body = codec.AppendVarint(body, 1)    // API ID
	body = codec.AppendVarint(body, 5000) // mask length = 5000 but body is small

	_, err := reg.ParseBinaryRequest(body)
	if err == nil {
		t.Fatal("should error on mask length overflow")
	}
}

// --- ParseBinaryRequest: extended parameter storage ---

func TestParseBinaryRequestExtendedParams(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("test", 1)

	// Register one parameter beyond the inline storage.
	var params []ParamMeta
	for i := 0; i < 17; i++ {
		params = append(params, ParamMeta{
			Name:    fmt.Sprintf("p%d", i),
			Type:    "Int",
			FieldID: i + 1,
		})
	}
	reg.RegisterParams("test", params)

	// The last registered parameter must remain readable.
	var body []byte
	body = codec.AppendVarint(body, 1) // API ID
	body = codec.AppendVarint(body, 0) // mask=0
	// Write param with field ID 17 (index 16)
	body = codec.AppendVarint(body, 17)        // field ID 17
	body = codec.AppendSvarint(body, int64(1)) // value
	body = append(body, 0x00)                  // end

	req, err := reg.ParseBinaryRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	if value, err := req.ParamInt("p16"); err != nil || value != 1 {
		t.Fatal(value, err)
	}
}

func TestEncodeBinaryRequestAllScalarTypesRoundTrip(t *testing.T) {
	instant := time.Date(2026, 9, 1, 1, 2, 3, 0, time.UTC)
	id := uuid.MustParse("550e8400-e29b-41d4-a716-446655440000")
	meta := []ParamMeta{
		{Name: "integer", Type: "Int", FieldID: 1},
		{Name: "float", Type: "Float", FieldID: 2},
		{Name: "text", Type: "String", FieldID: 3},
		{Name: "active", Type: "Boolean", FieldID: 4},
		{Name: "createdAt", Type: "DateTime", FieldID: 5},
		{Name: "ttl", Type: "Duration", FieldID: 6},
		{Name: "id", Type: "UUID", FieldID: 7},
		{Name: "price", Type: "Decimal", FieldID: 8},
		{Name: "blob", Type: "Bytes", FieldID: 9},
		{Name: "role", Type: "Enum", FieldID: 10},
		{Name: "metadata", Type: "JSON", FieldID: 11},
	}
	params := map[string]any{
		"integer": int(42), "float": float32(1.5), "text": "luxo", "active": true,
		"createdAt": instant, "ttl": 3 * time.Second, "id": id,
		"price": decimal.RequireFromString("12.50"), "blob": []byte{0, 255},
		"role": "ADMIN", "metadata": json.RawMessage(`{"ok":true}`),
	}
	reg := NewAPIRegistry()
	reg.Register("allScalars", 1)
	reg.RegisterParams("allScalars", meta)
	req, err := reg.ParseBinaryRequest(mustEncodeBinaryRequest(t, 1, nil, params, meta))
	if err != nil {
		t.Fatal(err)
	}
	wants := []any{
		int64(42), 1.5, "luxo", true, instant, 3 * time.Second, id,
		decimal.RequireFromString("12.5"), []byte{0, 255}, "ADMIN", json.RawMessage(`{"ok":true}`),
	}
	for i, want := range wants {
		if !reflect.DeepEqual(req.paramValue(i), want) {
			t.Errorf("param %s = %#v, want %#v", meta[i].Name, req.paramValue(i), want)
		}
	}
}

func TestEncodeBinaryRequestAllListTypesRoundTrip(t *testing.T) {
	instant := time.Date(2026, 9, 1, 1, 2, 3, 0, time.UTC)
	id := uuid.MustParse("550e8400-e29b-41d4-a716-446655440000")
	meta := []ParamMeta{
		{Name: "integers", Type: "Int", FieldID: 1, IsList: true},
		{Name: "floats", Type: "Float", FieldID: 2, IsList: true},
		{Name: "texts", Type: "String", FieldID: 3, IsList: true},
		{Name: "flags", Type: "Boolean", FieldID: 4, IsList: true},
		{Name: "dates", Type: "DateTime", FieldID: 5, IsList: true},
		{Name: "durations", Type: "Duration", FieldID: 6, IsList: true},
		{Name: "ids", Type: "UUID", FieldID: 7, IsList: true},
		{Name: "prices", Type: "Decimal", FieldID: 8, IsList: true},
		{Name: "blobs", Type: "Bytes", FieldID: 9, IsList: true},
		{Name: "roles", Type: "Enum", FieldID: 10, IsList: true},
		{Name: "metadata", Type: "JSON", FieldID: 11, IsList: true},
	}
	params := map[string]any{
		"integers": []int{1, -2}, "floats": []float64{1.5}, "texts": []string{"a"},
		"flags": []bool{true, false}, "dates": []time.Time{instant},
		"durations": []time.Duration{time.Second}, "ids": []uuid.UUID{id},
		"prices": []decimal.Decimal{decimal.RequireFromString("1.25")},
		"blobs":  [][]byte{{1, 2}}, "roles": []string{"ADMIN"},
		"metadata": []json.RawMessage{json.RawMessage(`{"ok":true}`)},
	}
	reg := NewAPIRegistry()
	reg.Register("allLists", 1)
	reg.RegisterParams("allLists", meta)
	req, err := reg.ParseBinaryRequest(mustEncodeBinaryRequest(t, 1, nil, params, meta))
	if err != nil {
		t.Fatal(err)
	}
	wants := []any{
		[]int64{1, -2}, []float64{1.5}, []string{"a"}, []bool{true, false},
		[]time.Time{instant}, []time.Duration{time.Second}, []uuid.UUID{id},
		[]decimal.Decimal{decimal.RequireFromString("1.25")}, [][]byte{{1, 2}},
		[]string{"ADMIN"}, []json.RawMessage{json.RawMessage(`{"ok":true}`)},
	}
	for i, want := range wants {
		if !reflect.DeepEqual(req.paramValue(i), want) {
			t.Errorf("param %s = %#v, want %#v", meta[i].Name, req.paramValue(i), want)
		}
	}
}

func TestEncodeBinaryRequestRejectsInvalidListElements(t *testing.T) {
	tests := []struct {
		typeName string
		value    any
	}{
		{typeName: "Int", value: []any{"x"}},
		{typeName: "Duration", value: []any{"x"}},
		{typeName: "Float", value: []any{"x"}},
		{typeName: "String", value: []any{1}},
		{typeName: "Decimal", value: []any{"invalid"}},
		{typeName: "Boolean", value: []any{1}},
		{typeName: "DateTime", value: []any{"invalid"}},
		{typeName: "UUID", value: []any{"invalid"}},
		{typeName: "Bytes", value: []any{"invalid"}},
		{typeName: "Unknown", value: []any{"value"}},
	}
	for _, tt := range tests {
		meta := []ParamMeta{{Name: "values", Type: tt.typeName, FieldID: 1, IsList: true}}
		if _, err := EncodeBinaryRequest(1, nil, map[string]any{"values": tt.value}, meta); err == nil {
			t.Errorf("invalid %s list encoded", tt.typeName)
		}
	}
	if _, err := EncodeBinaryRequest(1, nil, map[string]any{"values": 1}, []ParamMeta{{Name: "values", Type: "Int", FieldID: 1, IsList: true}}); err == nil {
		t.Fatal("non-list value encoded")
	}
}

func TestLegacyAssignBinaryParamUnknownTarget(t *testing.T) {
	// Unknown target type — should return nil
	var x struct{ Name string }
	err := legacyAssignBinaryParam("val", &x)
	if err != nil {
		t.Fatal("should not error for unknown target type")
	}
}

func TestEncodeBinaryRequestRejectsInvalidEnvelope(t *testing.T) {
	tests := []struct {
		name   string
		apiID  int
		mask   []byte
		params map[string]any
		meta   []ParamMeta
	}{
		{name: "invalid API ID", apiID: 0},
		{name: "oversized field mask", apiID: 1, mask: make([]byte, maxFieldMaskSize+1)},
		{name: "malformed recursive field mask", apiID: 1, mask: []byte{0}},
		{name: "reserved parameter field ID", apiID: 1, meta: []ParamMeta{{Name: "value", Type: "Int", FieldID: BinaryFiltersFieldID}}},
		{name: "invalid parameter field ID", apiID: 1, params: map[string]any{"value": 1}, meta: []ParamMeta{{Name: "value", Type: "Int"}}},
		{name: "untyped sorters", apiID: 1, params: map[string]any{"$sorters": []any{}}},
		{name: "unknown parameter", apiID: 1, params: map[string]any{"unknown": 1}},
		{name: "too many filters", apiID: 1, params: map[string]any{"$filters": make([]Filter, 1001)}},
		{name: "too many sorters", apiID: 1, params: map[string]any{"$sorters": make([]Sorter, 101)}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := EncodeBinaryRequest(test.apiID, test.mask, test.params, test.meta); err == nil {
				t.Fatal("invalid binary request was encoded")
			}
		})
	}
}

func TestBinaryScalarCoercionVariants(t *testing.T) {
	validJSON := json.RawMessage(`{"ok":true}`)
	invalidJSON := json.RawMessage(`{"ok":`)
	uuidValue := [16]byte{0x55, 0x0e, 0x84, 0x00, 0xe2, 0x9b, 0x41, 0xd4, 0xa7, 0x16, 0x44, 0x66, 0x55, 0x44, 0x00, 0x00}

	if value, ok := binaryFloat(2); !ok || value != 2 {
		t.Fatalf("int float coercion = %v, %v", value, ok)
	}
	if value, ok := binaryFloat(int64(3)); !ok || value != 3 {
		t.Fatalf("int64 float coercion = %v, %v", value, ok)
	}
	if value, ok := binaryJSON(validJSON); !ok || !bytes.Equal(value, validJSON) {
		t.Fatalf("raw JSON coercion = %q, %v", value, ok)
	}
	if _, ok := binaryJSON(invalidJSON); ok {
		t.Fatal("invalid raw JSON was accepted")
	}
	if value, ok := binaryDateTime(int64(4)); !ok || !value.Equal(time.Unix(4, 0)) {
		t.Fatalf("int64 datetime coercion = %v, %v", value, ok)
	}
	if value, ok := binaryDateTime(float64(5)); !ok || !value.Equal(time.Unix(5, 0)) {
		t.Fatalf("float datetime coercion = %v, %v", value, ok)
	}
	if _, ok := binaryDateTime(5.5); ok {
		t.Fatal("fractional datetime was accepted")
	}
	if value, ok := binaryUUID(uuidValue); !ok || value != uuidValue {
		t.Fatalf("fixed UUID coercion = %v, %v", value, ok)
	}
	if values, ok := binaryListValues([]int64{1, 2}); !ok || !reflect.DeepEqual(values, []any{int64(1), int64(2)}) {
		t.Fatalf("int64 list coercion = %#v, %v", values, ok)
	}
	if values, ok := binaryListValues([][16]byte{uuidValue}); !ok || !reflect.DeepEqual(values, []any{uuidValue}) {
		t.Fatalf("fixed UUID list coercion = %#v, %v", values, ok)
	}
}

func TestReadBinaryParamRejectsMalformedWireValues(t *testing.T) {
	invalidDecimal := codec.AppendBytes(nil, []byte("invalid"))
	invalidJSON := codec.AppendBytes(nil, []byte(`{"ok":`))
	tests := []struct {
		name     string
		typeName string
		data     []byte
	}{
		{name: "int", typeName: "Int"},
		{name: "duration", typeName: "Duration"},
		{name: "float", typeName: "Float"},
		{name: "datetime", typeName: "DateTime"},
		{name: "UUID", typeName: "UUID"},
		{name: "string", typeName: "String"},
		{name: "decimal", typeName: "Decimal"},
		{name: "invalid decimal", typeName: "Decimal", data: invalidDecimal},
		{name: "boolean", typeName: "Boolean"},
		{name: "bytes", typeName: "Bytes"},
		{name: "JSON", typeName: "JSON"},
		{name: "invalid JSON", typeName: "JSON", data: invalidJSON},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, _, err := readBinaryParam(test.data, 0, ParamMeta{Name: "value", Type: test.typeName}); err == nil {
				t.Fatal("malformed binary parameter was accepted")
			}
		})
	}
}

func TestReadBinaryListParamRejectsMalformedWireValues(t *testing.T) {
	truncatedElement := codec.AppendVarint(nil, uint64(1))
	invalidDecimal := codec.AppendVarint(nil, uint64(1))
	invalidDecimal = codec.AppendBytes(invalidDecimal, []byte("invalid"))
	invalidJSON := codec.AppendVarint(nil, uint64(1))
	invalidJSON = codec.AppendBytes(invalidJSON, []byte(`{"ok":`))
	overLimit := codec.AppendVarint(nil, uint64(codec.MaxArrayElements+1))
	tests := []struct {
		name     string
		typeName string
		data     []byte
	}{
		{name: "array header", typeName: "Int"},
		{name: "array limit", typeName: "Int", data: overLimit},
		{name: "int", typeName: "Int", data: truncatedElement},
		{name: "duration", typeName: "Duration", data: truncatedElement},
		{name: "float", typeName: "Float", data: truncatedElement},
		{name: "datetime", typeName: "DateTime", data: truncatedElement},
		{name: "string", typeName: "String", data: truncatedElement},
		{name: "decimal", typeName: "Decimal", data: truncatedElement},
		{name: "invalid decimal", typeName: "Decimal", data: invalidDecimal},
		{name: "boolean", typeName: "Boolean", data: truncatedElement},
		{name: "UUID", typeName: "UUID", data: truncatedElement},
		{name: "bytes", typeName: "Bytes", data: truncatedElement},
		{name: "JSON", typeName: "JSON", data: truncatedElement},
		{name: "invalid JSON", typeName: "JSON", data: invalidJSON},
		{name: "unknown", typeName: "Unknown", data: codec.AppendVarint(nil, uint64(0))},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			meta := ParamMeta{Name: "values", Type: test.typeName, IsList: true}
			if _, _, err := readBinaryListParam(test.data, 0, meta); err == nil {
				t.Fatal("malformed binary list parameter was accepted")
			}
		})
	}
}

func TestBinaryParameterCapacityPreservesStates(t *testing.T) {
	for _, count := range []int{17, 32, 65} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			registry := NewAPIRegistry()
			if err := registry.Register("wide", 1); err != nil {
				t.Fatal(err)
			}
			meta := make([]ParamMeta, count)
			for i := range meta {
				meta[i] = ParamMeta{Name: fmt.Sprintf("p%d", i), Type: "Int", Nullable: true, FieldID: i + 1}
			}
			if err := registry.RegisterParams("wide", meta); err != nil {
				t.Fatal(err)
			}
			values := map[string]any{"p0": int64(math.MaxInt64), "p15": int64(math.MinInt64), "p16": nil}
			if count > 17 {
				values[meta[count-1].Name] = int64(42)
			}
			body, err := EncodeBinaryRequest(1, nil, values, meta)
			if err != nil {
				t.Fatal(err)
			}
			req, err := registry.ParseBinaryRequest(body)
			if err != nil {
				t.Fatal(err)
			}
			for i := range meta {
				name := meta[i].Name
				want, present := values[name]
				got, found := req.findParam(name)
				if found != present || got != want || req.ParamIsNull(name) != (present && want == nil) {
					t.Fatalf("%s value=%v present=%v null=%v want=%v present=%v", name, got, found, req.ParamIsNull(name), want, present)
				}
			}
			duplicate := append([]byte(nil), body[:len(body)-1]...)
			duplicate = codec.AppendVarint(duplicate, 17)
			duplicate = append(duplicate, 0, 0) // Explicit null followed by the parameter terminator.
			if _, err := registry.ParseBinaryRequest(duplicate); err == nil || !strings.Contains(err.Error(), "duplicate param") {
				t.Fatalf("duplicate overflow parameter accepted: %v", err)
			}
		})
	}
}

func TestExtendedParameterRequestReuseAndStreamSnapshot(t *testing.T) {
	registry := NewAPIRegistry()
	for id, name := range []string{"wide", "small"} {
		if err := registry.Register(name, id+1); err != nil {
			t.Fatal(err)
		}
	}
	meta := make([]ParamMeta, 65)
	for i := range meta {
		meta[i] = ParamMeta{Name: fmt.Sprintf("p%d", i), Type: "Int", Nullable: true, FieldID: i + 1}
	}
	if err := registry.RegisterParams("wide", meta); err != nil {
		t.Fatal(err)
	}
	if err := registry.RegisterParams("small", meta[:1]); err != nil {
		t.Fatal(err)
	}
	body, err := EncodeBinaryRequest(1, nil, map[string]any{"p16": nil, "p64": int64(42)}, meta)
	if err != nil {
		t.Fatal(err)
	}
	var req Request
	if err := registry.ParseBinaryRequestInto(body, &req); err != nil {
		t.Fatal(err)
	}
	params := binaryStreamParams(&req)
	if value, present := params["p16"]; !present || value != nil || params["p64"] != int64(42) || len(params) != 2 {
		t.Fatal(params)
	}
	small, err := EncodeBinaryRequest(2, nil, map[string]any{"p0": int64(7)}, meta[:1])
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.ParseBinaryRequestInto(small, &req); err != nil {
		t.Fatal(err)
	}
	if req.HasParam("p16") || req.HasParam("p64") || req.ParamIsNull("p16") {
		t.Fatal("previous request state retained")
	}
	if value, err := req.ParamInt("p0"); err != nil || value != 7 {
		t.Fatal(value, err)
	}
	if params["p64"] != int64(42) {
		t.Fatal("stream parameter snapshot changed after reuse")
	}
}

func TestStaticDecimalExponentCompatibility(t *testing.T) {
	expected := decimal.New(1, -16383)
	testStaticParam(t, "scalar", `"1e-16383"`, expected, (*Request).ParamDecimal, `"1.2e-2147483648"`, `".-1e10001"`)
	testStaticParam(t, "array", `["1e-16383","\u0031e-16383"]`, []decimal.Decimal{expected, expected}, (*Request).ParamDecimalArray, `["1e99999999999"]`)
}

// Inspect the actual decoder's result through the dynamic stream boundary.
func readBinaryParam(buf []byte, off int, meta ParamMeta) (any, int, error) {
	r := Request{binaryParams: buf}
	d := binaryParamDecoder{buf: buf, off: off}
	n, err := d.readParam(&r, 0, &meta)
	return r.paramValue(0), n, err
}

// The frozen payload fixture measures one list, returning a heterogeneous
// result without building a Request. Use the production preflight and typed
// readers. BenchmarkBinaryTypedLists covers the full request and its storage.
func readBinaryListParam(buf []byte, off int, meta ParamMeta) (any, int, error) {
	start := off
	count, off, err := binaryListHeader(buf, off, &meta)
	if err != nil {
		return nil, 0, err
	}
	var value any
	var end int
	switch meta.Type {
	case "Int":
		value, end, err = readBinarySignedArray[int64](buf, off, count, meta.Name, "int")
	case "Duration":
		value, end, err = readBinarySignedArray[time.Duration](buf, off, count, meta.Name, "duration")
	case "Float":
		value, end, err = readBinaryFloatArray(buf, off, count, meta)
	case "DateTime":
		value, end, err = readBinaryDateTimeArray(buf, off, count, meta)
	case "String", "Enum":
		value, end, err = readBinaryTextArray(buf, off, count, meta)
	case "Decimal":
		value, end, err = readBinaryDecimalArray(buf, off, count, meta)
	case "Boolean":
		value, end, err = readBinaryBoolArray(buf, off, count, meta)
	case "UUID":
		value, end, err = readBinaryUUIDArray(buf, off, count)
	case "Bytes":
		value, end, err = readBinaryBlobArray(buf, off, count, meta)
	case "JSON":
		value, end, err = readBinaryJSONArray(buf, off, count, meta)
	case "Model", "Sealed":
		value, end, err = readBinaryMessageArray(buf, off, count, meta)
	default:
		return nil, 0, fmt.Errorf("param %s: unknown list type %s", meta.Name, meta.Type)
	}
	if err != nil {
		return nil, 0, err
	}
	return value, end - start, nil
}

// These three adapters let the frozen list benchmark use its old signatures.
func readBinaryIntArray(buf []byte, off, count int, meta ParamMeta, duration bool) (any, int, error) {
	if duration {
		return readBinarySignedArray[time.Duration](buf, off, count, meta.Name, "duration")
	}
	return readBinarySignedArray[int64](buf, off, count, meta.Name, "int")
}

func readBinaryStringArray(buf []byte, off, count int, meta ParamMeta, decimalType bool) (any, int, error) {
	if decimalType {
		return readBinaryDecimalArray(buf, off, count, meta)
	}
	return readBinaryTextArray(buf, off, count, meta)
}

func readBinaryBytesArray(buf []byte, off, count int, meta ParamMeta, jsonType bool) (any, int, error) {
	if jsonType {
		return readBinaryJSONArray(buf, off, count, meta)
	}
	return readBinaryBlobArray(buf, off, count, meta)
}

// Exercise the public setter independently of the Binary parser.
func manualParamRequest(name string, value any) *Request {
	req := new(Request)
	req.SetBinaryParams([]string{name}, 1)
	req.SetParamSlot(0, value)
	return req
}

// Test-only inspection also serves the legacy decoder reference.
func (r *Request) findParam(name string) (any, bool) {
	if index := r.paramIndex(name); index >= 0 {
		return r.paramValue(index), true
	}
	return nil, false
}
