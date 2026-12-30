package api

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/rpcmask"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/lux/selection"
)

func TestRPCBatchSelectionMask(t *testing.T) {
	registry, root := rpcBatchMaskFixture(t)
	selected, err := selection.Parse("one{name},two{name},three{name}")
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := schema.SelectToFieldMask(selected, root, registry.schema)
	if err != nil || len(canonical) <= rpcmask.WireLimit {
		t.Fatalf("fixture mask = %d bytes, %v", len(canonical), err)
	}
	packed, err := rpcmask.Encode(canonical)
	if err != nil {
		t.Fatal(err)
	}

	var req Request
	for _, id := range []int{1, 2} {
		body := rpcMaskRequest(id, packed)
		if err := registry.ParseBinaryRequestInto(body, &req); err == nil {
			t.Fatal("public parser accepted a packed RPC mask")
		}
		if err := registry.ParseRPCRequestInto(body, &req); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(req.FieldMask, canonical) || !bytes.Equal(req.WireFieldMask(), packed) ||
			!bytes.Equal(req.BinaryParams(), []byte{0}) || selection.Format(req.Select) != selection.Format(selected) {
			t.Fatalf("decoded mask = %d bytes, selection %s", len(req.FieldMask), selection.Format(req.Select))
		}
	}
	for _, id := range []int{3, 4, 5, 6, 7} {
		if err := registry.ParseRPCRequestInto(rpcMaskRequest(id, packed), &req); err == nil {
			t.Fatalf("non-batch route %d accepted a packed mask", id)
		}
	}
	if err := registry.ParseRPCRequestInto(rpcMaskRequest(1, canonical), &req); err == nil {
		t.Fatal("internal parser accepted an oversized ordinary mask")
	}
	if err := registry.ParseRPCRequestInto(rpcMaskRequest(1, []byte{0, 0}), &req); err == nil {
		t.Fatal("internal parser accepted a malformed packed mask")
	}
	invalid := bytes.Clone(canonical)
	invalid[0] = 0
	badPacked, err := rpcmask.Encode(invalid)
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.ParseRPCRequestInto(rpcMaskRequest(1, badPacked), &req); err == nil || !strings.Contains(err.Error(), "invalid recursive field mask") {
		t.Fatalf("packed invalid recursive mask = %v", err)
	}
	childMask, ok := codec.SelectionMaskNested(canonical, 1)
	if !ok {
		t.Fatal("missing first child in fixture")
	}
	codec.SelectionMaskFields(childMask)[0] = 1 // Child field ID 1 is not registered.
	badPacked, err = rpcmask.Encode(canonical)
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.ParseRPCRequestInto(rpcMaskRequest(1, badPacked), &req); err == nil || !strings.Contains(err.Error(), "unknown field ID") {
		t.Fatalf("packed unknown field = %v", err)
	}
}

func TestRPCBatchMaskBoundsBareExpansion(t *testing.T) {
	registry, root := rpcBatchMaskFixture(t)
	fields := make([]*selection.Field, 20)
	for i := range fields {
		fields[i] = &selection.Field{Name: root.Fields[i].Name}
		if i < 3 {
			fields[i].Children = []*selection.Field{{Name: "name"}}
		}
	}
	canonical, err := schema.SelectToFieldMask(fields, root, registry.schema)
	if err != nil {
		t.Fatal(err)
	}
	packed, err := rpcmask.Encode(canonical)
	if err != nil {
		t.Fatal(err)
	}
	var req Request
	if err := registry.ParseRPCRequestInto(rpcMaskRequest(1, packed), &req); err == nil || !strings.Contains(err.Error(), "expansion exceeds") {
		t.Fatalf("oversized effective mask = %v", err)
	}
	expanded, err := schema.SelectToFieldMask(fields[:4], root, registry.schema)
	if err != nil {
		t.Fatal(err)
	}
	packed, err = rpcmask.Encode(expanded)
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.ParseRPCRequestInto(rpcMaskRequest(1, packed), &req); err != nil {
		t.Fatal(err)
	}
	if selection.Format(req.Select) != "one{name},two{name},three{name},child4{name}" || len(req.FieldMask) <= len(expanded) {
		t.Fatalf("ineffective expansion: %s, %d bytes", selection.Format(req.Select), len(req.FieldMask))
	}
}

func rpcBatchMaskFixture(t testing.TB) (*APIRegistry, *schema.Model) {
	t.Helper()
	s := schema.New()
	child := &schema.Model{Name: "Child", Fields: []schema.Field{{ID: 32768, Name: "name", Type: schema.FieldString}}}
	if err := s.RegisterModel(child); err != nil {
		t.Fatal(err)
	}
	root := &schema.Model{Name: "Root", Fields: make([]schema.Field, 20)}
	for i := range root.Fields {
		root.Fields[i] = schema.Field{ID: i + 1, Name: fmt.Sprintf("child%d", i+1), Type: schema.FieldModel, TypeName: "Child", Relation: true}
	}
	root.Fields[0].Name, root.Fields[1].Name, root.Fields[2].Name = "one", "two", "three"
	root.Fields = append(root.Fields, schema.Field{ID: 21, Name: "id", Type: schema.FieldInt})
	if err := s.RegisterModel(root); err != nil {
		t.Fatal(err)
	}
	for _, definition := range []schema.API{
		{ID: 1, Name: "svc:batchLoad:Root", ReturnType: "Root", ReturnList: true, Internal: true},
		{ID: 2, Name: "svc:load:Root:owner", ReturnType: "Root", ReturnList: true, Internal: true},
		{ID: 3, Name: "read", ReturnType: "Root", ReturnList: true},
		{ID: 4, Name: "svc:resolve:Root:id", ReturnType: "Root", ReturnList: true, Internal: true},
		{ID: 5, Name: "svc:batchLoad:Other", ReturnType: "Root", ReturnList: true, Internal: true},
		{ID: 6, Name: "svc:load:Root", ReturnType: "Root", ReturnList: true, Internal: true},
		{ID: 7, Name: "svc:batchLoad:String", ReturnType: "String", ReturnList: true, Internal: true},
	} {
		if err := s.RegisterAPI(&definition); err != nil {
			t.Fatal(err)
		}
	}
	r := NewAPIRegistry()
	if err := r.RegisterSchemaAPIs(s); err != nil {
		t.Fatal(err)
	}
	return r, s.Models[root.Name]
}

func rpcMaskRequest(apiID int, mask []byte) []byte {
	request := codec.AppendVarint(nil, uint64(apiID))
	request = codec.AppendVarint(request, uint64(len(mask)))
	request = append(request, mask...)
	return append(request, 0)
}

func BenchmarkBinaryRPCBatchSelection(b *testing.B) {
	registry, root := rpcBatchMaskFixture(b)
	selected, err := selection.Parse("one{name},two{name},three{name}")
	if err != nil {
		b.Fatal(err)
	}
	canonical, err := schema.SelectToFieldMask(selected, root, registry.schema)
	if err != nil {
		b.Fatal(err)
	}
	packed, err := rpcmask.Encode(canonical)
	if err != nil {
		b.Fatal(err)
	}
	scalarMask, err := schema.SelectToFieldMask([]*selection.Field{{Name: "id"}}, root, registry.schema)
	if err != nil {
		b.Fatal(err)
	}
	ordinary := rpcMaskRequest(1, scalarMask)
	for _, sample := range []struct {
		name  string
		body  []byte
		parse func([]byte, *Request) error
	}{
		{"public/ordinary", ordinary, registry.ParseBinaryRequestInto},
		{"rpc/ordinary", ordinary, registry.ParseRPCRequestInto},
		{"rpc/compact", rpcMaskRequest(1, packed), registry.ParseRPCRequestInto},
	} {
		b.Run(sample.name, func(b *testing.B) {
			b.ReportAllocs()
			var req Request
			for b.Loop() {
				if err := sample.parse(sample.body, &req); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
