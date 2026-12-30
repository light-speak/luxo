package api

import (
	"fmt"
	"testing"

	"github.com/light-speak/luxo/internal/testutil"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/lux/selection"
)

var selectionTreeSink []*selection.Field

func publicProjectionFixture(t testing.TB) (*Router, *schema.Model) {
	t.Helper()
	router := NewRouter()
	model := &schema.Model{Name: "Note", Fields: []schema.Field{
		{ID: 1, Name: "id", Type: schema.FieldInt},
		{ID: 2, Name: "title", Type: schema.FieldString},
		{ID: 7, Name: "owner", Type: schema.FieldModel, TypeName: "Owner", Relation: true},
		{ID: 8, Name: "unregistered", Type: schema.FieldModel, TypeName: "Unavailable", Relation: true},
	}}
	owner := &schema.Model{Name: "Owner", Fields: []schema.Field{
		{ID: 4, Name: "name", Type: schema.FieldString},
		{ID: 1, Name: "id", Type: schema.FieldInt},
		{ID: 5, Name: "count", Type: schema.FieldInt, Computed: true},
		{ID: 6, Name: "related", Type: schema.FieldModel, TypeName: "Note", Relation: true},
	}}
	for _, candidate := range []*schema.Model{model, owner} {
		if err := router.Schema.RegisterModel(candidate); err != nil {
			t.Fatal(err)
		}
	}
	if err := router.Schema.RegisterAPI(&schema.API{ID: 1, Name: "read", ReturnType: model.Name}); err != nil {
		t.Fatal(err)
	}
	if err := router.Registry.RegisterSchemaAPIs(router.Schema); err != nil {
		t.Fatal(err)
	}
	if err := router.Registry.SetSchema(router.Schema); err != nil {
		t.Fatal(err)
	}
	return router, model
}

func publicProjectionBody(t testing.TB, router *Router, model *schema.Model, fields []*selection.Field) []byte {
	t.Helper()
	mask := testutil.Bytes(t)(schema.SelectToFieldMask(fields, model, router.Schema))
	return testutil.Bytes(t)(EncodeBinaryRequest(1, mask, nil, nil))
}

func BenchmarkPublicRequestProjection(b *testing.B) {
	router, model := publicProjectionFixture(b)
	for _, sample := range []struct{ name, query string }{
		{"Scalar", "id,title"},
		{"ExplicitRelation", "id,owner{name,id}"},
	} {
		fields, err := selection.Parse(sample.query)
		if err != nil {
			b.Fatal(err)
		}
		body := publicProjectionBody(b, router, model, fields)
		b.Run(sample.name+"/JSON", func(b *testing.B) {
			request := Request{API: "read", Select: fields}
			b.ReportAllocs()
			for b.Loop() {
				if err := router.applyJSONSelection(&request, false); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(sample.name+"/JSONRequest", func(b *testing.B) {
			request := Request{API: "read", Select: fields}
			b.ReportAllocs()
			for b.Loop() {
				if err := router.prepareCallRequest(&request, false, false); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(sample.name+"/Binary", func(b *testing.B) {
			var request Request
			b.ReportAllocs()
			for b.Loop() {
				if err := router.Registry.ParseBinaryRequestInto(body, &request); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkBareRequestProjection(b *testing.B) {
	router, model := publicProjectionFixture(b)
	fields := []*selection.Field{{Name: "owner"}}
	body := publicProjectionBody(b, router, model, fields)
	for _, sample := range []struct {
		name  string
		local bool
	}{{"LocalJSON", true}, {"GatewayJSON", false}} {
		b.Run(sample.name, func(b *testing.B) {
			request := Request{API: "read", Select: fields}
			b.ReportAllocs()
			for b.Loop() {
				// Preparation owns the selection and populates its children.
				fields[0].Children = nil
				if err := router.prepareCallRequest(&request, false, sample.local); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
	b.Run("Binary", func(b *testing.B) {
		var request Request
		b.ReportAllocs()
		for b.Loop() {
			if err := router.Registry.ParseBinaryRequestInto(body, &request); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkBinarySelection(b *testing.B) {
	for _, item := range []struct{ width, selected, branches int }{
		{1, 1, 0}, {16, 1, 0}, {16, 16, 0}, {128, 1, 0}, {128, 128, 0},
		{1, 1, 2}, {16, 16, 4}, {1, 1, 16},
	} {
		s, model, mask := selectionFixture(b, item.width, item.selected, item.branches)
		reg := NewAPIRegistry()
		reg.Register("read", 1)
		s.RegisterAPI(&schema.API{ID: 1, Name: "read", ReturnType: model.Name})
		if err := reg.SetSchema(s); err != nil {
			b.Fatal(err)
		}
		body, err := EncodeBinaryRequest(1, mask, nil, nil)
		if err != nil {
			b.Fatal(err)
		}
		name := fmt.Sprintf("width=%d/selected=%d/branches=%d", item.width, item.selected, item.branches)
		b.Run(name+"/tree", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				fields, err := decodeFieldMask(mask, model, s, 0)
				if err != nil {
					b.Fatal(err)
				}
				selectionTreeSink = fields
			}
		})
		b.Run(name+"/request", func(b *testing.B) {
			var req Request
			b.ReportAllocs()
			for b.Loop() {
				if err := reg.ParseBinaryRequestInto(body, &req); err != nil {
					b.Fatal(err)
				}
				selectionTreeSink = req.Select
			}
		})
	}
}
