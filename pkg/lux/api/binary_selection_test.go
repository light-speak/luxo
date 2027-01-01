package api

import (
	"bytes"
	"fmt"
	"reflect"
	"testing"

	"github.com/light-speak/luxo/internal/testutil"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/lux/selection"
)

func TestPreparePublicModelRelationProjection(t *testing.T) {
	router, model := publicProjectionFixture(t)
	for input, want := range map[string]string{
		"id,title": "id,title", "owner": "owner{name,id}", "id,owner": "id,owner{name,id}", "id,owner{id}": "id,owner{id}",
		"owner{related}": "owner{related{id,title}}", "unregistered": "",
	} {
		t.Run(input, func(t *testing.T) {
			t.Parallel()
			checkPublicProjection(t, router, model, input, want)
		})
	}
}

func TestBareObjectProjectionInHandwrittenSchema(t *testing.T) {
	router, model := publicProjectionFixture(t)
	// Handwritten schemas can attach a plain return object to a model.
	// A bare object keeps its full value; it has no stored projection.
	if err := router.Schema.RegisterType(&schema.TypeDecl{
		Name: "Unavailable", Fields: []schema.Field{{ID: 1, Name: "value", Type: schema.FieldString}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := router.Registry.SetSchema(router.Schema); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"unregistered", "id,unregistered", "unregistered{value}"} {
		checkPublicProjection(t, router, model, query, query)
	}
}

func checkPublicProjection(t *testing.T, router *Router, model *schema.Model, input, want string) {
	t.Helper()
	fields, err := selection.Parse(input)
	if err != nil {
		t.Fatal(err)
	}
	body := publicProjectionBody(t, router, model, fields)
	wireMask := testutil.Bytes(t)(schema.SelectToFieldMask(fields, model, router.Schema))
	jsonRequest := Request{API: "read", Select: fields}
	jsonErr := router.prepareCallRequest(&jsonRequest, false, false)
	var binaryRequest Request
	binaryErr := router.Registry.ParseBinaryRequestInto(body, &binaryRequest)
	if want == "" {
		if jsonErr == nil || binaryErr == nil {
			t.Fatal("unregistered relation was accepted", jsonErr, binaryErr)
		}
		return
	}
	if jsonErr != nil || binaryErr != nil {
		t.Fatal(jsonErr, binaryErr)
	}
	if got := selection.Format(jsonRequest.Select); got != want {
		t.Fatalf("JSON projection = %q, want %q", got, want)
	}
	if got := selection.Format(binaryRequest.Select); got != want || !bytes.Equal(jsonRequest.FieldMask, binaryRequest.FieldMask) {
		t.Fatalf("Binary projection = %q / %x, want %q / %x", got, binaryRequest.FieldMask, want, jsonRequest.FieldMask)
	}
	for _, request := range []*Request{&jsonRequest, &binaryRequest} {
		if !bytes.Equal(request.WireFieldMask(), wireMask) || !bytes.Equal(request.BinaryRequest(), body) {
			t.Fatalf("wire selection changed: %x / %x, want %x / %x", request.WireFieldMask(), request.BinaryRequest(), wireMask, body)
		}
	}
}

func TestPrepareBinaryBareRelationPrefersModelOverSameNamedDTO(t *testing.T) {
	router, model := publicProjectionFixture(t)
	if err := router.Schema.RegisterType(&schema.TypeDecl{
		Name:   model.Name,
		Fields: []schema.Field{{ID: 1, Name: "dtoOnly", Type: schema.FieldString}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := router.Registry.SetSchema(router.Schema); err != nil {
		t.Fatal(err)
	}
	for _, sample := range []struct{ query, want string }{
		{"owner", "owner{name,id}"},
		{"id,owner", "id,owner{name,id}"},
	} {
		t.Run(sample.query, func(t *testing.T) {
			fields, err := selection.Parse(sample.query)
			if err != nil {
				t.Fatal(err)
			}
			wire := testutil.Bytes(t)(schema.SelectToFieldMask(fields, model, router.Schema))
			body := testutil.Bytes(t)(EncodeBinaryRequest(1, wire, nil, nil))
			var request Request
			if err := router.Registry.ParseBinaryRequestInto(body, &request); err != nil {
				t.Fatal(err)
			}
			if got := selection.Format(request.Select); got != sample.want {
				t.Fatalf("selection = %q, want %q", got, sample.want)
			}
			effective := testutil.Bytes(t)(schema.SelectToFieldMask(request.Select, model, router.Schema))
			if !bytes.Equal(request.FieldMask, effective) || !bytes.Equal(request.WireFieldMask(), wire) {
				t.Fatalf("effective and wire masks = %x / %x, want %x / %x", request.FieldMask, request.WireFieldMask(), effective, wire)
			}
		})
	}
}

// A local handler never forwards a canonical request. Compute the complete
// projection once and make sure the unused wire representation is not built.
func TestLocalBareRelationProjection(t *testing.T) {
	router, model := publicProjectionFixture(t)
	request := Request{API: "read", Select: []*selection.Field{{Name: "owner"}}}
	field := request.Select[0]
	direct := testing.AllocsPerRun(50, func() {
		field.Children = nil
		mask, err := router.Schema.PrepareRequestFieldMask(request.Select, model)
		if err != nil {
			t.Fatal(err)
		}
		request.FieldMask = mask
		if err := router.Registry.prepareLocalJSONRequest(&request); err != nil {
			t.Fatal(err)
		}
	})
	want := request.FieldMask
	prepared := testing.AllocsPerRun(50, func() {
		field.Children = nil
		request.FieldMask = nil
		if err := router.prepareCallRequest(&request, false, true); err != nil {
			t.Fatal(err)
		}
	})
	if !bytes.Equal(request.FieldMask, want) || len(request.BinaryRequest()) != 0 || selection.Format(request.Select) != "owner{name,id}" {
		t.Fatalf("unexpected local projection: %x %v", request.FieldMask, request.Select)
	}
	if prepared > direct {
		t.Fatalf("local route allocated %g times, direct preparation allocated %g", prepared, direct)
	}
}

func selectionFixture(t testing.TB, width, selected, branches int) (*schema.Schema, *schema.Model, []byte) {
	s := schema.New()
	model := &schema.Model{Name: "Record"}
	var bitmap []byte
	for i := range width {
		model.Fields = append(model.Fields, schema.Field{ID: i + 1, Name: fmt.Sprintf("field%d", i+1)})
		if i < selected {
			bitmap = testutil.Bytes(t)(codec.FieldMaskSet(bitmap, i+1))
		}
	}
	s.RegisterModel(model)
	mask := testSelectionMask(bitmap)
	if branches == 0 {
		return s, model, mask
	}
	parent := &schema.Model{Name: "Parent"}
	var parentBitmap []byte
	var children []codec.SelectionMaskChild
	for i := range branches {
		id := 2*i + 1
		parent.Fields = append(parent.Fields, schema.Field{ID: id, Name: fmt.Sprintf("child%d", id), Relation: true, TypeName: model.Name})
		parentBitmap = testutil.Bytes(t)(codec.FieldMaskSet(parentBitmap, id))
		children = append(children, codec.SelectionMaskChild{FieldID: id, Mask: mask})
	}
	s.RegisterModel(parent)
	return s, parent, testSelectionMask(parentBitmap, children...)
}

func TestDecodeBinaryDTOBareSubtree(t *testing.T) {
	s := schema.New()
	if err := s.RegisterModel(&schema.Model{Name: "Record", Fields: []schema.Field{{ID: 1, Name: "id", Type: schema.FieldInt}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterSealed(&schema.Sealed{Name: "State", Variants: []schema.Variant{{ID: 1, Name: "Pending"}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterType(&schema.TypeDecl{Name: "Box", Fields: []schema.Field{
		{ID: 1, Name: "label", Type: schema.FieldString},
		{ID: 2, Name: "value", Type: schema.FieldModel, TypeName: "Record", Relation: true},
		{ID: 3, Name: "state", Type: schema.FieldSealed, TypeName: "State", Relation: true},
	}}); err != nil {
		t.Fatal(err)
	}
	box := s.SelectionModel("Box")
	for _, input := range []string{"value", "label,value", "label,value{id}"} {
		t.Run(input, func(t *testing.T) {
			want, err := selection.Parse(input)
			if err != nil {
				t.Fatal(err)
			}
			mask := testutil.Bytes(t)(schema.SelectToFieldMask(want, box, s))
			got, err := decodeFieldMask(mask, box, s, 0)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("binary selection differs from parsed selection: %v, err %v", selection.Format(got), err)
			}
			if roundTrip := testutil.Bytes(t)(schema.SelectToFieldMask(got, box, s)); !reflect.DeepEqual(roundTrip, mask) {
				t.Fatalf("round-trip mask = %x, want %x", roundTrip, mask)
			}
			if input == "value" || input == "label,value" {
				if selection.At(got, "value") != nil || selection.At(got, "missing") == nil {
					t.Fatal("bare subtree and absent path must remain distinct")
				}
				if allocations := testing.AllocsPerRun(100, func() { _, _ = decodeFieldMask(mask, box, s, 0) }); allocations > 2 {
					t.Fatalf("bare subtree decode requires %.0f allocations, want at most 2", allocations)
				}
			}
		})
	}

	bitmap := testutil.Bytes(t)(codec.FieldMaskSet(nil, 3))
	fields, err := decodeFieldMask(testSelectionMask(bitmap), box, s, 0)
	if err != nil || len(fields) != 1 || fields[0].Children == nil || len(fields[0].Children) != 0 {
		t.Fatalf("bare sealed field lost its tag-only selection: %#v, err %v", fields, err)
	}
}

func TestBinarySealedBarePayload(t *testing.T) {
	s := schema.New()
	if err := s.RegisterModel(&schema.Model{Name: "Item", Fields: []schema.Field{{Name: "id", ID: 1, Type: schema.FieldInt}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterSealed(&schema.Sealed{Name: "Response", Variants: []schema.Variant{
		{ID: 1, Name: "Present", Fields: []schema.Param{{ID: 1, Name: "item", Type: schema.FieldModel, TypeName: "Item"}}},
	}}); err != nil {
		t.Fatal(err)
	}
	model := s.SelectionModel("Response")
	for _, input := range []string{"Present{item}", "Present{item{id}}"} {
		want, err := selection.Parse(input)
		if err != nil {
			t.Fatal(err)
		}
		mask := testutil.Bytes(t)(schema.SelectToFieldMask(want, model, s))
		got, err := decodeFieldMask(mask, model, s, 0)
		if err != nil || !reflect.DeepEqual(want, got) {
			t.Fatalf("selection %q lost the payload subtree, err %v", input, err)
		}
	}
}

func TestDecodeFieldMaskCompactAllocation(t *testing.T) {
	for _, count := range []int{1, 16, 128} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			s, model, mask := selectionFixture(t, 128, count, 0)
			var fields []*selection.Field
			allocs := testing.AllocsPerRun(100, func() {
				var err error
				fields, err = decodeFieldMask(mask, model, s, 0)
				if err != nil {
					t.Fatal(err)
				}
			})
			if len(fields) != count || allocs > 2 {
				t.Fatalf("selection has %d fields, %.0f allocations; want %d fields and at most two allocations", len(fields), allocs, count)
			}
		})
	}
}

func TestBinarySingleFieldRequestStorage(t *testing.T) {
	router, model := publicProjectionFixture(t)
	body := publicProjectionBody(t, router, model, []*selection.Field{{Name: "title"}})
	var req Request
	parse := func() {
		if err := router.Registry.ParseBinaryRequestInto(body, &req); err != nil {
			t.Fatal(err)
		}
	}
	parse()
	first := req.Select
	if len(first) != 1 || first[0].Name != "title" || first[0].Children != nil {
		t.Fatalf("unexpected decoded field: %+v", first)
	}
	allocs := testing.AllocsPerRun(100, parse)
	first[0].Name = "old request"
	first[0] = nil
	if len(req.Select) != 1 || req.Select[0] == nil || req.Select[0].Name != "title" || model.Fields[1].Name != "title" {
		t.Fatal("request reuse shared a writable field or its pointer slice")
	}
	if allocs > 1 {
		t.Fatalf("single-field request allocated %.0f times, want at most one", allocs)
	}
}

func TestBinarySingleFieldAfterAPIReplacement(t *testing.T) {
	s := schema.New()
	for _, name := range []string{"Draft", "Published"} {
		model := &schema.Model{Name: name, Fields: []schema.Field{{ID: 1, Name: name + "Title", Type: schema.FieldString}}}
		if err := s.RegisterModel(model); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RegisterAPI(&schema.API{ID: 1, Name: "read", ReturnType: "Draft"}); err != nil {
		t.Fatal(err)
	}
	reg := NewAPIRegistry()
	if err := reg.SetSchema(s); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register("read", 1); err != nil {
		t.Fatal(err)
	}
	// Startup may replace an API in the same schema without replacing the registry.
	if err := s.RegisterAPI(&schema.API{ID: 1, Name: "read", ReturnType: "Published"}); err != nil {
		t.Fatal(err)
	}
	body := testutil.Bytes(t)(EncodeBinaryRequest(1, testSelectionMask([]byte{1}), nil, nil))
	for _, parse := range []func([]byte, *Request) error{reg.ParseBinaryRequestInto, reg.ParseRPCRequestInto} {
		var req Request
		if err := parse(body, &req); err != nil || selection.Format(req.Select) != "PublishedTitle" {
			t.Errorf("replaced API selected %q, error %v", selection.Format(req.Select), err)
		}
	}
}

func TestBinarySingleFieldUsesCurrentSchema(t *testing.T) {
	reg := NewAPIRegistry()
	if err := reg.Register("read", 1); err != nil {
		t.Fatal(err)
	}
	const fieldID = 1001
	bits := testutil.Bytes(t)(codec.FieldMaskSet(nil, fieldID))
	mask := testSelectionMask(bits)
	body := testutil.Bytes(t)(EncodeBinaryRequest(1, mask, nil, nil))
	var req Request
	if err := reg.ParseBinaryRequestInto(body, &req); err != nil || req.Select != nil || !bytes.Equal(req.FieldMask, mask) {
		t.Fatalf("without metadata: fields %v, mask %x, error %v", req.Select, req.FieldMask, err)
	}
	for _, name := range []string{"first", "second"} {
		s := schema.New()
		model := &schema.Model{Name: "Record", Fields: []schema.Field{
			{ID: fieldID, Name: name, Type: schema.FieldString},
			{ID: 1, Name: "id", Type: schema.FieldInt},
		}}
		if err := s.RegisterModel(model); err != nil {
			t.Fatal(err)
		}
		if err := s.RegisterAPI(&schema.API{ID: 1, Name: "read", ReturnType: model.Name}); err != nil {
			t.Fatal(err)
		}
		if err := reg.SetSchema(s); err != nil {
			t.Fatal(err)
		}
		for _, parse := range []func([]byte, *Request) error{reg.ParseBinaryRequestInto, reg.ParseRPCRequestInto} {
			if err := parse(body, &req); err != nil || selection.Format(req.Select) != name || !bytes.Equal(req.WireFieldMask(), mask) {
				t.Fatalf("schema field %q: fields %v, wire mask %x, error %v", name, req.Select, req.WireFieldMask(), err)
			}
		}
	}
}

func TestDecodeFieldMaskIndependentTrees(t *testing.T) {
	s, model, mask := selectionFixture(t, 16, 16, 3)
	first, err := decodeFieldMask(mask, model, s, 0)
	if err != nil {
		t.Fatal(err)
	}
	second, err := decodeFieldMask(mask, model, s, 0)
	if err != nil || !reflect.DeepEqual(first, second) {
		t.Fatalf("independent decode mismatch: %v", err)
	}
	first[0].Name = "changed"
	first[0].Children[0].Name = "changed child"
	first[1].Children = nil
	if second[0].Name != "child1" || second[0].Children[0].Name != "field1" || len(second[1].Children) != 16 {
		t.Fatal("selection trees share writable storage")
	}
	if first[2].Children[0].Name != "field1" || s.Models["Record"].Fields[0].Name != "field1" {
		t.Fatal("sibling or registered metadata mutated")
	}
}

func TestDecodeFieldMaskSparseSchemaOrder(t *testing.T) {
	s := schema.New()
	model := &schema.Model{Name: "Record", Fields: []schema.Field{
		{ID: 1001, Name: "child", Relation: true, TypeName: "Record"},
		{ID: 9, Name: "name"},
		{ID: 1, Name: "id"},
	}}
	s.RegisterModel(model)
	bitmap := testutil.Bytes(t)(codec.FieldMaskSet(testutil.Bytes(t)(codec.FieldMaskSet(nil, 1001)), 9))
	mask := testSelectionMask(bitmap, codec.SelectionMaskChild{FieldID: 1001, Mask: testSelectionMask(testutil.Bytes(t)(codec.FieldMaskSet(nil, 1)))})
	fields, err := decodeFieldMask(mask, model, s, 0)
	want := []*selection.Field{{Name: "child", Children: []*selection.Field{{Name: "id"}}}, {Name: "name"}}
	if err != nil || !reflect.DeepEqual(fields, want) {
		t.Fatalf("sparse unordered fields = %#v, error = %v", fields, err)
	}
}

func TestDecodeFieldMaskRejectsInvalidChildren(t *testing.T) {
	s := schema.New()
	model := &schema.Model{Name: "Record", Fields: []schema.Field{
		{ID: 1, Name: "id"},
		{ID: 3, Name: "child", Relation: true, TypeName: "Record"},
		{ID: 5, Name: "missing", Relation: true, TypeName: "Missing"},
	}}
	s.RegisterModel(model)
	valid := testSelectionMask(testutil.Bytes(t)(codec.FieldMaskSet(nil, 1)))
	for _, item := range []struct {
		name            string
		selected, child int
		mask            []byte
	}{
		{"scalar child", 1, 1, valid},
		{"unselected relation", 1, 3, valid},
		{"unknown child", 1, 2, valid},
		{"missing nested type", 5, 5, valid},
		{"unknown nested field", 3, 3, testSelectionMask(testutil.Bytes(t)(codec.FieldMaskSet(nil, 2)))},
		{"malformed nested field", 3, 3, []byte{1}},
	} {
		t.Run(item.name, func(t *testing.T) {
			mask := testSelectionMask(testutil.Bytes(t)(codec.FieldMaskSet(nil, item.selected)), codec.SelectionMaskChild{FieldID: item.child, Mask: item.mask})
			if fields, err := decodeFieldMask(mask, model, s, 0); err == nil || fields != nil {
				t.Fatalf("invalid mask accepted: fields=%#v, error=%v", fields, err)
			}
		})
	}
	for range 32 {
		valid = testSelectionMask(testutil.Bytes(t)(codec.FieldMaskSet(nil, 3)), codec.SelectionMaskChild{FieldID: 3, Mask: valid})
	}
	if _, err := decodeFieldMask(valid, model, s, 0); err == nil {
		t.Fatal("accepted selection deeper than 32 levels")
	}
}

func TestDecodeFieldMaskMultiSelectionUsesValidIDs(t *testing.T) {
	model := &schema.Model{Name: "Boundary", Fields: []schema.Field{
		{ID: -1, Name: "negative"},
		{ID: codec.MaxSelectionFieldID + 1, Name: "tooLarge"},
		{ID: 9, Name: "first"},
		{ID: 0, Name: "zero"},
		{ID: 1, Name: "second"},
		{ID: codec.MaxSelectionFieldID, Name: "last"},
	}}
	for _, includeLast := range []bool{false, true} {
		bitmap := testutil.Bytes(t)(codec.FieldMaskSet(nil, 1))
		bitmap = testutil.Bytes(t)(codec.FieldMaskSet(bitmap, 9))
		want := []*selection.Field{{Name: "first"}, {Name: "second"}}
		if includeLast {
			bitmap = testutil.Bytes(t)(codec.FieldMaskSet(bitmap, codec.MaxSelectionFieldID))
			want = append(want, &selection.Field{Name: "last"})
		}
		fields, err := decodeFieldMask(testSelectionMask(bitmap), model, nil, 0)
		if err != nil || !reflect.DeepEqual(fields, want) {
			t.Fatalf("include max ID %t: got %s, error %v", includeLast, selection.Format(fields), err)
		}
	}
}

func TestDecodeFieldMaskRejectsUnknownBits(t *testing.T) {
	s, model, _ := selectionFixture(t, 2, 2, 0)
	for _, bitmap := range [][]byte{{0xff}, {0x04}, {0x81}} {
		if fields, err := decodeFieldMask(testSelectionMask(bitmap), model, s, 0); err == nil || fields != nil {
			t.Fatalf("unknown bits accepted: %x, %#v, %v", bitmap, fields, err)
		}
	}
	if fields, err := decodeFieldMask(nil, model, s, 0); err == nil || fields != nil {
		t.Fatalf("empty mask implicitly selected fields: %#v, %v", fields, err)
	}
}

func TestDecodeFieldMaskInvalidSchemaDoesNotPanic(t *testing.T) {
	s := schema.New()
	model := &schema.Model{Name: "Duplicate", Fields: []schema.Field{{ID: 1, Name: "a"}, {ID: 1, Name: "b"}}}
	s.RegisterModel(model)
	if fields, err := decodeFieldMask(testSelectionMask([]byte{1}), model, s, 0); err == nil || fields != nil {
		t.Fatalf("duplicate schema field IDs accepted: %#v, %v", fields, err)
	}
	fields, err := decodeFieldMask(nil, &schema.Model{Name: "Empty"}, s, 0)
	if err != nil || fields == nil || len(fields) != 0 {
		t.Fatalf("empty schema changed meaning: %#v, %v", fields, err)
	}
}

// A supported longer varint prefix can consume the same number of bytes as
// the default child mask. Forwarders must use expansion state, not lengths.
func TestBareRelationExpansionIndependentOfWireLength(t *testing.T) {
	router, model := publicProjectionFixture(t)
	fields, err := selection.Parse("owner")
	if err != nil {
		t.Fatal(err)
	}
	wire := testutil.Bytes(t)(schema.SelectToFieldMask(fields, model, router.Schema))
	if len(wire) != 2 || wire[0] != 1 {
		t.Fatalf("test expects one bitmap byte, got %x", wire)
	}
	for _, extra := range []int{0, 4, 5} {
		long := wire
		if extra > 0 {
			long = append([]byte{0x81}, bytes.Repeat([]byte{0x80}, extra-1)...)
			long = append(long, 0, wire[1])
		}
		body := testutil.Bytes(t)(EncodeBinaryRequest(1, long, nil, nil))
		var request Request
		if err := router.Registry.ParseBinaryRequestInto(body, &request); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(request.WireFieldMask(), long) || len(request.FieldMask) != len(wire)+4 {
			t.Fatalf("unexpected selection %x or wire %x", request.FieldMask, request.WireFieldMask())
		}
		if !request.HasSeparateWireMask() {
			t.Fatal("the gateway must prepare the standalone child selection")
		}
		child, ok := codec.SelectionMaskNested(request.FieldMask, 7)
		if !ok || !bytes.Equal(child, []byte{1, 9}) {
			t.Fatalf("wrong child selection %x", child)
		}
		explicit := testutil.Bytes(t)(EncodeBinaryRequest(1, request.FieldMask, nil, nil))
		if err := router.Registry.ParseBinaryRequestInto(explicit, &request); err != nil {
			t.Fatal(err)
		}
		if request.HasSeparateWireMask() {
			t.Fatal("request reuse retained expansion state")
		}
	}
}

func TestBareRelationMaskScratchAllocations(t *testing.T) {
	router, model := publicProjectionFixture(t)
	fields := []*selection.Field{{Name: "owner"}}
	var mask []byte
	allocs := testing.AllocsPerRun(100, func() {
		fields[0].Children = nil
		var err error
		mask, err = router.Schema.PrepareRequestFieldMask(fields, model)
		if err != nil {
			t.Fatal(err)
		}
	})
	// Two slices for the owned child tree and one encoded mask per level.
	if len(fields[0].Children) != 2 || !bytes.Equal(mask, []byte{1, 64, 7, 2, 1, 9}) || allocs > 4 {
		t.Fatalf("children %v mask %x allocations %.0f, want 2 children, 014007020109 and at most 4 allocations", fields[0].Children, mask, allocs)
	}
}

func TestPreparedJSONKeepsOnlyDistinctWireMasks(t *testing.T) {
	router, _ := publicProjectionFixture(t)
	for _, tc := range []struct {
		name     string
		field    string
		local    bool
		separate bool
	}{
		{"local", "owner", true, false},
		{"forwardedBare", "owner", false, true},
		{"forwardedScalar", "title", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := Request{API: "read", Select: []*selection.Field{{Name: tc.field}}}
			if err := router.prepareCallRequest(&req, false, tc.local); err != nil {
				t.Fatal(err)
			}
			original := bytes.Clone(req.WireFieldMask())
			check := func() {
				t.Helper()
				if req.HasSeparateWireMask() != tc.separate || !bytes.Equal(req.WireFieldMask(), original) || bytes.Equal(req.FieldMask, original) == tc.separate {
					t.Fatalf("separate %v, effective %x, wire %x, original %x", req.HasSeparateWireMask(), req.FieldMask, req.WireFieldMask(), original)
				}
			}
			check()
			if err := router.Registry.prepareJSONRequest(&req); err != nil {
				t.Fatal(err)
			}
			check()
		})
	}
}

func TestBareForwardingDoesNotExposeParameterStorage(t *testing.T) {
	router, _ := publicProjectionFixture(t)
	req := Request{API: "read", Select: []*selection.Field{{Name: "owner"}}}
	if err := router.prepareRequest(&req, false); err != nil {
		t.Fatal(err)
	}
	frame := req.binaryRequest
	before := bytes.Clone(frame)
	if !req.HasSeparateWireMask() || len(req.BinaryParams()) == 0 {
		t.Fatalf("missing bare frame or parameters: %x", frame)
	}
	extended := append(req.WireFieldMask(), 0xfe)
	if !bytes.Equal(frame, before) {
		t.Fatalf("appending to wire mask %x overwrote request %x, want %x", extended, frame, before)
	}
	if err := router.Registry.prepareJSONRequest(&req); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(frame, before) || !bytes.Equal(req.binaryRequest, before) {
		t.Fatalf("preparation changed a borrowed frame: %x %x, want %x", frame, req.binaryRequest, before)
	}
}

func TestBareForwardingReusesOwnedMaskSpace(t *testing.T) {
	router, _ := publicProjectionFixture(t)
	wire := make([]byte, 2, 12)
	wire[0], wire[1] = 1, 64
	req := Request{API: "read"}
	if err := router.Registry.prepareJSONRequestWithMask(&req, wire); err != nil {
		t.Fatal(err)
	}
	if &req.binaryRequest[0] != &wire[0] || !bytes.Equal(req.WireFieldMask(), []byte{1, 64}) {
		t.Fatalf("owned space not reused for %x", req.binaryRequest)
	}
}

func TestBinarySelectionAppendKeepsParameters(t *testing.T) {
	router, model := publicProjectionFixture(t)
	for _, field := range []string{"title", "owner"} {
		body := publicProjectionBody(t, router, model, []*selection.Field{{Name: field}})
		want := bytes.Clone(body)
		var req Request
		if err := router.Registry.ParseBinaryRequestInto(body, &req); err != nil {
			t.Fatal(err)
		}
		for _, mask := range [][]byte{req.FieldMask, req.WireFieldMask()} {
			extended := append(mask, 0xff)
			if !bytes.Equal(want, body) {
				t.Fatalf("%s: mask %x changed frame %x to %x", field, extended, want, body)
			}
		}
	}
}

func TestDecodeProjectionHonorsExistingDepth(t *testing.T) {
	router, model := publicProjectionFixture(t)
	mask := []byte{1, 2}
	if _, err := decodeFieldMask(mask, model, router.Schema, codec.MaxSelectionDepth-1); err != nil {
		t.Fatal(err)
	}
	if _, err := decodeFieldMask(mask, model, router.Schema, codec.MaxSelectionDepth); err == nil {
		t.Fatal("accepted a selection with no depth remaining")
	}
}
