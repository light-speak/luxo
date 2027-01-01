package luvia

import (
	"bytes"
	"strconv"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

type planSelectionSample struct {
	name     string
	model    *schema.Model
	mask     []byte
	wantPlan bool
}

func planSelectionSamples(t testing.TB) []planSelectionSample {
	t.Helper()
	const localFields = 256
	const extendID = 1025
	model := &schema.Model{Name: "Page", Fields: make([]schema.Field, 0, localFields+1)}
	model.Fields = append(model.Fields, schema.Field{ID: 1, Name: "id", Type: schema.FieldInt, PrimaryKey: true})
	for id := 2; id <= localFields; id++ {
		model.Fields = append(model.Fields, schema.Field{ID: id, Name: "local" + strconv.Itoa(id), Type: schema.FieldModel, TypeName: "Child", Relation: true})
	}
	model.Fields = append(model.Fields, schema.Field{
		ID: extendID, Name: "external", Type: schema.FieldModel, TypeName: "Related", Relation: true, Module: "other", ForeignKey: "pageId",
	})
	plain := &schema.Model{Name: "Plain", Fields: append([]schema.Field(nil), model.Fields[:localFields]...)}
	owners := schema.New()
	for _, registered := range []*schema.Model{model, plain} {
		if err := owners.RegisterModel(registered); err != nil {
			t.Fatal(err)
		}
	}
	wide, err := codec.FieldMaskAll(localFields)
	if err != nil {
		t.Fatal(err)
	}
	leaf := selectionNode(t, []byte{1})
	child := selectionNode(t, []byte{2}, codec.SelectionMaskChild{FieldID: 2, Mask: leaf})
	var children []codec.SelectionMaskChild
	for id := 2; id <= localFields; id += 8 {
		children = append(children, codec.SelectionMaskChild{FieldID: id, Mask: child})
	}
	withExtend, err := codec.FieldMaskSet(bytes.Clone(wide), extendID)
	if err != nil {
		t.Fatal(err)
	}
	return []planSelectionSample{
		{"narrow", model, selectionNode(t, []byte{2}), false},
		{"wide", model, selectionNode(t, wide), false},
		{"nested-local", model, selectionNode(t, wide, children...), false},
		{"no-extension", plain, selectionNode(t, wide, children...), false},
		{"extend-hit", model, selectionNode(t, withExtend), true},
		{"nested-hit", model, selectionNode(t, withExtend, append(children, codec.SelectionMaskChild{FieldID: extendID, Mask: leaf})...), true},
		{"all", model, nil, true},
	}
}

func TestPlanLocalSelectionAllocations(t *testing.T) {
	for _, sample := range planSelectionSamples(t) {
		if sample.wantPlan {
			continue
		}
		t.Run(sample.name, func(t *testing.T) {
			allocations := testing.AllocsPerRun(20, func() {
				if plan, err := Plan(sample.model, sample.mask, "owner"); plan != nil || err != nil {
					t.Fatalf("local selection returned %v / %v", plan, err)
				}
			})
			if allocations != 0 {
				t.Fatalf("local selection allocated %g objects, want zero", allocations)
			}
		})
	}
}

func TestPlanSelectionOrder(t *testing.T) {
	model := &schema.Model{Name: "Page", Fields: []schema.Field{
		{ID: 1, Name: "id", Type: schema.FieldInt, PrimaryKey: true},
		{ID: 5, Name: "last", Type: schema.FieldModel, TypeName: "Related", Relation: true, Module: "last", ForeignKey: "pageId"},
		{ID: 3, Name: "detail", Type: schema.FieldModel, TypeName: "Child", Relation: true},
		{ID: 4, Name: "first", Type: schema.FieldModel, TypeName: "Related", Relation: true, Module: "first", ForeignKey: "pageId"},
		{ID: 2, Name: "icon", Type: schema.FieldModel, TypeName: "Child", Relation: true},
	}}
	// Keep declaration order distinct from the child masks' canonical field-ID order.
	icon, detail := selectionNode(t, []byte{1}), selectionNode(t, []byte{2})
	first, last := selectionNode(t, []byte{4}), selectionNode(t, []byte{8})
	local := []codec.SelectionMaskChild{{FieldID: 2, Mask: icon}, {FieldID: 3, Mask: detail}}
	mask := selectionNode(t, []byte{0b11110}, append(local,
		codec.SelectionMaskChild{FieldID: 4, Mask: first}, codec.SelectionMaskChild{FieldID: 5, Mask: last})...)
	wantPrimary := selectionNode(t, []byte{0b00111}, local...)
	plan, err := Plan(model, mask, "owner")
	if err != nil || plan == nil {
		t.Fatalf("expected federation plan, got %v / %v", plan, err)
	}
	if plan.PrimaryKeyField != &model.Fields[0] || plan.Primary.Module != "owner" || !bytes.Equal(plan.Primary.Mask, wantPrimary) || !bytes.Equal(plan.OriginalMask, mask) {
		t.Fatalf("primary plan changed: %+v, want %x", plan, wantPrimary)
	}
	if len(plan.Extends) != 2 || plan.Extends[0].Module != "last" || !bytes.Equal(plan.Extends[0].Mask, last) ||
		plan.Extends[1].Module != "first" || !bytes.Equal(plan.Extends[1].Mask, first) {
		t.Fatalf("extend order or masks changed: %+v", plan.Extends)
	}
}

func TestPlanSelectionErrorPriority(t *testing.T) {
	model := &schema.Model{Name: "Broken", Fields: []schema.Field{
		{ID: 1, Name: "id", Type: schema.FieldFloat, PrimaryKey: true},
		{ID: 2, Name: "local", Type: schema.FieldInt},
		{ID: 3, Name: "broken", Module: "other", Type: schema.FieldInt},
	}}
	malformed := []byte{1, 6, 2, 1, 1}
	for _, skipped := range []*schema.Model{nil, {Name: "Plain", Fields: model.Fields[:2]}} {
		if plan, err := Plan(skipped, malformed, "owner"); err != nil || plan != nil {
			t.Fatalf("irrelevant mask was validated: %v / %v", plan, err)
		}
	}
	if plan, err := Plan(model, malformed, "owner"); plan != nil || err != codec.ErrInvalidSelectionMask {
		t.Fatalf("mask error lost precedence: %v / %v", plan, err)
	}
	if plan, err := Plan(model, selectionNode(t, []byte{6}), "owner"); plan != nil || err == nil || err.Error() != "luvia: extend field Broken.broken has no executable resolver" {
		t.Fatalf("selected extend error lost precedence: %v / %v", plan, err)
	}
	if plan, err := Plan(model, selectionNode(t, []byte{2}), "owner"); plan != nil || err != nil {
		t.Fatalf("unselected extend and unused primary key affected planning: %v / %v", plan, err)
	}
	model.Fields[2].ID = codec.MaxSelectionFieldID + 1
	if plan, err := Plan(model, nil, "owner"); plan != nil || err != nil {
		t.Fatalf("invalid extend ID matched the all-fields sentinel: %v / %v", plan, err)
	}
}

func BenchmarkPlanProjection(b *testing.B) {
	for _, sample := range planSelectionSamples(b) {
		b.Run(sample.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				plan, err := Plan(sample.model, sample.mask, "owner")
				if err != nil || (plan != nil) != sample.wantPlan {
					b.Fatalf("plan = %v, error = %v, expected plan = %v", plan, err, sample.wantPlan)
				}
			}
		})
	}
}
