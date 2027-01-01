package api

import (
	"fmt"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/codec"
)

func TestBinaryTextDescriptors(t *testing.T) {
	for _, width := range []int{3, 16, 17, 257} {
		meta, _ := binaryIDParameters(width, false)
		meta[0].Type = "String"
		meta[1].Type = "String"
		meta[1].IsList = true
		meta[width-1].Type = "Enum"
		registry := slotRegistry(t, meta...)
		body := codec.AppendVarint([]byte{1, 0}, uint64(width))
		body, err := codec.AppendString(body, "ENABLED")
		if err != nil {
			t.Fatal(err)
		}
		body, err = codec.AppendString(append(body, 1), "保存")
		if err != nil {
			t.Fatal(err)
		}
		var req Request
		if err := registry.ParseBinaryRequestInto(append(body, 0), &req); err != nil {
			t.Fatal(err)
		}
		clear(body)
		if got, err := req.ParamString(fmt.Sprint("p", width-1)); err != nil || got != "ENABLED" {
			t.Fatal(got, err)
		}
		if got, err := req.ParamString("p0"); err != nil || got != "保存" {
			t.Fatal(got, err)
		}
		if req.native(0).ref.data == nil || req.native(width-1).ref.data == nil || req.native(1).ref.data != nil {
			t.Fatal("unexpected text storage")
		}
	}
}
