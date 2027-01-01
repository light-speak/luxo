package api

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

// The wire order is independent of both schema order and the locked field IDs.
func requiredFixture(t testing.TB, count int, reordered bool) (*APIRegistry, []ParamMeta, []byte) {
	t.Helper()
	s, names, all := registryBenchmarkCatalog(t, 1, count, 0)
	meta := all[0]
	for i := range meta {
		meta[i].FieldID = (i + 1) * 9
		s.APIs[names[0]].Params[i].ID = meta[i].FieldID
	}
	r := NewAPIRegistry()
	if reordered {
		if err := r.Register(names[0], 1); err != nil {
			t.Fatal(err)
		}
		reverse := slices.Clone(meta)
		slices.Reverse(reverse)
		if err := r.RegisterParams(names[0], reverse); err != nil {
			t.Fatal(err)
		}
		if err := r.SetSchema(s); err != nil {
			t.Fatal(err)
		}
	} else if err := r.RegisterSchemaAPIs(s); err != nil {
		t.Fatal(err)
	}
	return r, meta, requiredWire(meta, -1)
}

func requiredWire(meta []ParamMeta, missing int) []byte {
	body := []byte{1, 0}
	for i := len(meta) - 1; i >= 0; i-- {
		if i == missing {
			continue
		}
		body = codec.AppendVarint(body, uint64(meta[i].FieldID))
		body = codec.AppendSvarint(body, int64(i+1000))
	}
	return append(body, 0)
}

func TestRequiredParametersFollowSchema(t *testing.T) {
	for _, count := range []int{1, 16, 17, 256} {
		for _, reversed := range []bool{false, true} {
			r, meta, wire := requiredFixture(t, count, reversed)
			var req Request
			if err := r.ParseBinaryRequestInto(wire, &req); err != nil {
				t.Fatal(err)
			}
			for i, param := range meta {
				if value, err := req.ParamInt(param.Name); err != nil || value != int64(1000+i) {
					t.Fatal(i, err)
				}
			}
			for _, i := range []int{0, count / 2, count - 1} {
				err := r.ParseBinaryRequestInto(requiredWire(meta, i), &req)
				if err == nil || !strings.Contains(err.Error(), meta[i].Name+": missing") {
					t.Fatalf("lost required argument %d, reversed=%v: %v", i, reversed, err)
				}
			}
		}
	}
}

func TestRequiredParamsDifferentRegistration(t *testing.T) {
	r := slotRegistry(t, ParamMeta{Name: "unrelated", Type: "Int", FieldID: 1})
	s := schema.New()
	if err := s.RegisterAPI(&schema.API{Name: "read", ID: 1, ReturnType: "Int", Params: []schema.Param{{ID: 1, Name: "id", Type: schema.FieldInt}}}); err != nil {
		t.Fatal(err)
	}
	if err := r.SetSchema(s); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ParseBinaryRequest([]byte{1, 0, 1, 42, 0}); err == nil || !strings.Contains(err.Error(), "id: missing") {
		t.Fatal(err)
	}
}

func BenchmarkBinaryRequired(b *testing.B) {
	for _, count := range []int{1, 16, 17, 64, 256} {
		r, meta, wire := requiredFixture(b, count, false)
		b.Run(fmt.Sprint(count)+"/decode", func(b *testing.B) {
			var req Request
			b.ReportAllocs()
			for b.Loop() {
				if err := r.ParseBinaryRequestInto(wire, &req); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(fmt.Sprint(count)+"/arguments", func(b *testing.B) {
			req, err := r.ParseBinaryRequest(wire)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				for i := range meta {
					if v, err := req.ParamInt(meta[i].Name); err != nil || v != int64(i+1000) {
						b.Fatal(i, v, err)
					}
				}
			}
		})
	}
}

func TestWideNamesSurvivePlanReplacement(t *testing.T) {
	r, meta, wire := requiredFixture(t, 33, true)
	meta[0].Name = "changed"
	var req Request
	if err := r.ParseBinaryRequestInto(wire, &req); err != nil {
		t.Fatal(err)
	}
	if req.HasParam("changed") || req.ParamIsNull("changed") {
		t.Fatal("unregistered name resolved")
	}
	r2 := slotRegistry(t, ParamMeta{Name: "id", Type: "Int", FieldID: 1})
	if err := r2.ParseBinaryRequestInto([]byte{1, 0, 1, 42, 0}, &req); err != nil {
		t.Fatal(err)
	}
	if req.HasParam("p0") || !req.HasParam("id") {
		t.Fatal("reused stale names")
	}
}

func BenchmarkBinaryRegisterArguments(b *testing.B) {
	for _, count := range []int{1, 16, 17, 64, 256} {
		meta := wideParameters(count, 1, 1)
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				r := NewAPIRegistry()
				if err := r.Register("read", 1); err != nil {
					b.Fatal(err)
				}
				if err := r.RegisterParams("read", meta); err != nil {
					b.Fatal(err)
				}
				registryBenchmarkSink = r
			}
		})
	}
}
