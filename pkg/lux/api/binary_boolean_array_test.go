package api

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/codec"
)

func TestParseBinaryRequestBooleanArray(t *testing.T) {
	reg := NewAPIRegistry()
	reg.Register("toggle", 1)
	reg.RegisterParams("toggle", []ParamMeta{
		{Name: "active", Type: "Boolean", FieldID: 1, IsList: true},
		{Name: "next", Type: "Boolean", FieldID: 2},
	})
	for _, test := range []struct {
		name string
		wire []byte
		want []bool
	}{
		{"empty", []byte{0}, []bool{}},
		{"mixed", []byte{3, 1, 0, 1}, []bool{true, false, true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := append([]byte{1, 0, 1}, test.wire...)
			body = append(body, 2, 1, 0)
			req, err := reg.ParseBinaryRequest(body)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := req.ParamBoolArray("active"); err != nil || !reflect.DeepEqual(got, test.want) {
				t.Fatalf("active = %#v, %v; want %#v, nil", got, err, test.want)
			}
			if next, err := req.ParamBool("next"); err != nil || !next {
				t.Fatalf("following parameter = %v, %v; want true, nil", next, err)
			}
		})
	}
	for _, test := range []struct {
		name string
		wire []byte
		want string
	}{
		{"noncanonical", []byte{2, 1, 2, 0}, "param active: truncated bool array"},
		{"short", []byte{2, 1}, "param active: insufficient element bytes for 2 Boolean values"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if req, err := reg.ParseBinaryRequest(append([]byte{1, 0, 1}, test.wire...)); req != nil ||
				err == nil || err.Error() != test.want {
				t.Fatalf("request = %v, error = %v; want nil, %q", req, err, test.want)
			}
		})
	}
}

func TestBinaryBooleanArrayDispatchers(t *testing.T) {
	meta := ParamMeta{Name: "active", Type: "Boolean", IsList: true}
	for _, dispatcher := range []struct {
		name  string
		read  func([]byte, int, ParamMeta) (any, int, error)
		short string
	}{
		{"before payload preflight", readBinaryListParamBeforePayload, "param active: truncated bool array"},
		{"with payload preflight", readBinaryListParam, "param active: insufficient element bytes for 3 Boolean values"},
	} {
		t.Run(dispatcher.name, func(t *testing.T) {
			value, consumed, err := dispatcher.read([]byte{0xff, 0}, 1, meta)
			if err != nil || consumed != 1 || !reflect.DeepEqual(value, []bool{}) {
				t.Fatalf("empty value = %#v, consumed = %d, error = %v; want []bool{}, 1, nil", value, consumed, err)
			}
			for _, offset := range []int{-1, 1, 2} {
				value, consumed, err := dispatcher.read([]byte{0}, offset, meta)
				want := fmt.Sprintf("param active: invalid array header (limit %d)", codec.MaxArrayElements)
				if value != nil || consumed != 0 || err == nil || err.Error() != want {
					t.Fatalf("offset %d: value = %v, consumed = %d, error = %v; want nil, 0, %q", offset, value, consumed, err, want)
				}
			}

			wire := append(codec.AppendVarint([]byte{0xff}, 128), make([]byte, 128)...)
			wire[len(wire)-1] = 1
			wire = append(wire, 0xff)
			want := make([]bool, 128)
			want[127] = true
			value, consumed, err = dispatcher.read(wire, 1, meta)
			if err != nil || consumed != len(wire)-2 || !reflect.DeepEqual(value, want) {
				t.Fatalf("value = %v, consumed = %d, error = %v; want %v, %d, nil", value, consumed, err, want, len(wire)-2)
			}
			for _, test := range []struct {
				wire []byte
				want string
			}{
				{[]byte{0xff, 3, 0, 1}, dispatcher.short},
				{[]byte{0xff, 2, 1, 0xff}, "param active: truncated bool array"},
			} {
				value, consumed, err := dispatcher.read(test.wire, 1, meta)
				if value != nil || consumed != 0 || err == nil || err.Error() != test.want {
					t.Fatalf("value = %v, consumed = %d, error = %v; want nil, 0, %q", value, consumed, err, test.want)
				}
			}
		})
	}
}
