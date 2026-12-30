package schema

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/rpcmask"
	"github.com/light-speak/luxo/pkg/lux/codec"
	luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
	"github.com/light-speak/luxo/pkg/lux/selection"
)

func TestBatchFieldMaskPreservesSelectionAndBoundsEncoding(t *testing.T) {
	s, root, fields := batchFieldMaskFixture(t, "provider", "reader")
	defaults := RemoteDefaults{"Member": {1, codec.MaxSelectionFieldID}}
	for _, sample := range []struct {
		name   string
		encode func([]*selection.Field, *Model, *Schema) ([]byte, error)
	}{
		{"plain", SelectToBatchFieldMask},
		{"cross-module defaults", defaults.SelectToBatchFieldMask},
	} {
		t.Run(sample.name, func(t *testing.T) {
			for _, size := range []int{1, 3} {
				want, err := SelectToFieldMask(fields[:size], root, s)
				if err != nil {
					t.Fatal(err)
				}
				mask, err := sample.encode(fields[:size], root, s)
				if err != nil || !bytes.Equal(mask, want) {
					t.Fatalf("mask for %d relations = %d bytes, want %d (%v)", size, len(mask), len(want), err)
				}
			}
			// The extra unknown field would fail after an oversized projection
			// if the encoder consumed the entire selection before rejecting it.
			oversized := append(fields[:len(fields):len(fields)], &selection.Field{Name: "unregistered"})
			mask, err := sample.encode(oversized, root, s)
			var failure *luxerrors.AppError
			if mask != nil || !errors.As(err, &failure) || failure.Code != http.StatusBadRequest ||
				failure.Name != "BadRequest" || !strings.Contains(failure.Message, "65536") {
				t.Fatalf("oversized model projection = %d bytes, %#v, %v", len(mask), failure, err)
			}
			_, err = sample.encode(oversized[len(fields):], root, s)
			if err == nil || !strings.Contains(err.Error(), "unknown selected field") {
				t.Fatalf("invalid field = %v", err)
			}
		})
	}
}

func TestBatchFieldMaskCompactsOnlyMatchingOwnerDefaults(t *testing.T) {
	s, root, fields := batchFieldMaskFixture(t, "provider", "provider")
	defaults := RemoteDefaults{"Member": {1, codec.MaxSelectionFieldID}}
	want, err := defaults.SelectToFieldMask(fields, root, s)
	if err != nil {
		t.Fatal(err)
	}
	mask, err := defaults.SelectToBatchFieldMask(fields, root, s)
	if err != nil || !bytes.Equal(mask, want) || len(mask) >= rpcmask.WireLimit {
		t.Fatalf("exact default selection = %x, want %x (%v)", mask, want, err)
	}
}

func TestPrepareBoundedRequestFieldMaskBoundsBeforeAppending(t *testing.T) {
	s, root, fields := batchFieldMaskFixture(t, "provider", "reader")
	selected := fields[:1]
	mask, err := SelectToFieldMask(selected, root, s)
	if err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int{math.MinInt, 0, len(mask) - 1} {
		if _, err := s.PrepareBoundedRequestFieldMask(selected, root, limit); !errors.Is(err, errSelectionMaskBudget) {
			t.Fatalf("limit %d = %v", limit, err)
		}
	}
	actual, err := s.PrepareBoundedRequestFieldMask(selected, root, len(mask))
	if err != nil || !bytes.Equal(actual, mask) {
		t.Fatalf("exact limit returned %d bytes, want %d (%v)", len(actual), len(mask), err)
	}
}

func TestBatchFieldMaskBoundsExtensionBranches(t *testing.T) {
	s, root, fields := batchFieldMaskFixture(t, "provider", "provider")
	extended := *root
	extended.Fields = append([]Field(nil), root.Fields...)
	for i := range extended.Fields {
		extended.Fields[i].Module = "addon"
	}
	if err := s.RegisterModel(&extended); err != nil {
		t.Fatal(err)
	}
	defaults := RemoteDefaults{"Member": {1, codec.MaxSelectionFieldID}}
	_, err := defaults.SelectToBatchFieldMask(fields, s.Models[root.Name], s)
	var failure *luxerrors.AppError
	if !errors.As(err, &failure) || failure.Code != http.StatusBadRequest {
		t.Fatalf("oversized module extension = %#v, %v", failure, err)
	}
}

func TestPrepareBoundedRequestFieldMaskBoundsBareDefaults(t *testing.T) {
	s, root, fields := batchFieldMaskFixture(t, "provider", "provider")
	bare := []*selection.Field{{Name: fields[0].Name}}
	if _, err := s.PrepareBoundedRequestFieldMask(bare, root, codec.MaxSelectionMaskBytes-1); !errors.Is(err, errSelectionMaskBudget) {
		t.Fatalf("oversized default projection = %v", err)
	}
	if bare[0].Children != nil {
		t.Fatal("default children were allocated before the budget rejection")
	}
}

func BenchmarkBoundedBatchFieldMask(b *testing.B) {
	s, root, fields := batchFieldMaskFixture(b, "provider", "provider")
	defaults := RemoteDefaults{"Member": {1, codec.MaxSelectionFieldID}}
	for _, sample := range []struct {
		name   string
		encode func([]*selection.Field, *Model, *Schema) ([]byte, error)
	}{
		{"ordinary", defaults.SelectToFieldMask},
		{"bounded", defaults.SelectToBatchFieldMask},
	} {
		b.Run(sample.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := sample.encode(fields[:1], root, s); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func batchFieldMaskFixture(t testing.TB, targetModule, parentModule string) (*Schema, *Model, []*selection.Field) {
	t.Helper()
	s := New()
	member := &Model{Name: "Member", Module: targetModule, Fields: []Field{
		{ID: 1, Name: "id", Type: FieldInt},
		{ID: codec.MaxSelectionFieldID, Name: "name", Type: FieldString},
	}}
	group := &Model{Name: "Group", Module: parentModule}
	selected := make([]*selection.Field, 12)
	for i := range selected {
		name := fmt.Sprintf("member%d", i+1)
		group.Fields = append(group.Fields, Field{ID: i + 1, Name: name, Type: FieldModel, TypeName: "Member", Relation: true})
		selected[i] = &selection.Field{Name: name, Children: []*selection.Field{{Name: "id"}, {Name: "name"}}}
	}
	for _, model := range []*Model{member, group} {
		if err := s.RegisterModel(model); err != nil {
			t.Fatal(err)
		}
	}
	return s, s.Models[group.Name], selected
}

func TestBareSelectionReservesChildLengthBeforeExpansion(t *testing.T) {
	s, root, fields := batchFieldMaskFixture(t, "provider", "provider")
	bare := []*selection.Field{{Name: fields[0].Name}}
	if _, err := s.PrepareBoundedRequestFieldMask(bare, root, codec.MaxSelectionMaskBytes+1); !errors.Is(err, errSelectionMaskBudget) || bare[0].Children != nil {
		t.Fatalf("materialized a child that cannot fit with its length prefix: err=%v, children=%d", err, len(bare[0].Children))
	}
}

func storedProjectionShape(t testing.TB, n int, sparse bool) (*Schema, *Model, []*selection.Field) {
	t.Helper()
	s := New()
	target := &Model{Name: "Post"}
	explicit := []*selection.Field{{Name: "post"}}
	for k := n; k >= 1; k-- {
		name := fmt.Sprintf("field%d", k)
		id := k
		if sparse && k == n {
			id = codec.MaxSelectionFieldID
		}
		target.Fields = append(target.Fields, Field{Name: name, Type: FieldInt, ID: id})
		explicit[0].Children = append(explicit[0].Children, &selection.Field{Name: name})
	}
	target.Fields = append(target.Fields, Field{Name: "score", ID: n + 1, Type: FieldInt, Computed: true})
	parent := &Model{Name: "Recent", Fields: []Field{{Name: "post", ID: 1, Type: FieldModel, TypeName: "Post", Relation: true}}}
	for _, v := range []*Model{target, parent} {
		if err := s.RegisterModel(v); err != nil {
			t.Fatal(err)
		}
	}
	return s, parent, explicit
}

func TestStoredFieldProjectionMatchesExplicitSelection(t *testing.T) {
	for _, n := range []int{1, 2, 16, 129, 512} {
		for _, sparse := range []bool{false, true} {
			s, root, explicit := storedProjectionShape(t, n, sparse)
			want, err := SelectToFieldMask(explicit, root, s)
			if err != nil {
				t.Fatal(err)
			}
			fields := []*selection.Field{{Name: "post"}}
			got, err := s.PrepareBoundedRequestFieldMask(fields, root, len(want))
			if err != nil || !bytes.Equal(got, want) || len(fields[0].Children) != n {
				t.Fatalf("width %d sparse %t: %v, %d children", n, sparse, err, len(fields[0].Children))
			}
			for i, f := range fields[0].Children {
				if f.Name != explicit[0].Children[i].Name {
					t.Fatalf("child %d: %s", i, f.Name)
				}
			}
			if _, err = s.PrepareBoundedRequestFieldMask([]*selection.Field{{Name: "post"}}, root, len(want)-1); !errors.Is(err, errSelectionMaskBudget) {
				t.Fatalf("short budget: %v", err)
			}
		}
	}
}

func BenchmarkStoredRelationProjection(b *testing.B) {
	for _, n := range []int{1, 2, 16, 128} {
		for _, sparse := range []bool{false, true} {
			s, parent, _ := storedProjectionShape(b, n, sparse)
			b.Run(fmt.Sprintf("width=%d/sparse=%t", n, sparse), func(b *testing.B) {
				f := []*selection.Field{{Name: "post"}}
				b.ReportAllocs()
				for b.Loop() {
					f[0].Children = nil
					if _, err := s.PrepareRequestFieldMask(f, parent); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

func TestBareSelectionChecksStoredFieldBounds(t *testing.T) {
	for _, id := range []int{0, codec.MaxSelectionFieldID + 1} {
		s, root, _ := storedProjectionShape(t, 1, false)
		s.Models["Post"].Fields[0].ID = id
		fields := []*selection.Field{{Name: "post"}}
		if _, err := s.PrepareRequestFieldMask(fields, root); !errors.Is(err, codec.ErrInvalidSelectionField) || fields[0].Children != nil {
			t.Fatalf("invalid stored field id %d: %v, children %v", id, err, fields[0].Children)
		}
	}
}

func TestBatchMaskUsesEncodedIDsForDuplicateChecks(t *testing.T) {
	s := New()
	model := &Model{Name: "Report"}
	var fields []*selection.Field
	for id := 1; id <= 32; id++ {
		name := fmt.Sprintf("column%d", id)
		model.Fields = append(model.Fields, Field{ID: id, Name: name, Type: FieldInt})
		fields = append(fields, &selection.Field{Name: name})
	}
	if err := s.RegisterModel(model); err != nil {
		t.Fatal(err)
	}
	duplicate := append(fields, &selection.Field{Name: "column32"})
	if _, err := SelectToBatchFieldMask(duplicate, model, s); err == nil || !strings.Contains(err.Error(), "duplicate selected field") {
		t.Fatalf("duplicate after bitmap growth = %v", err)
	}
	want := []byte{4, 255, 255, 255, 255}
	allocs := testing.AllocsPerRun(100, func() {
		mask, err := SelectToBatchFieldMask(fields, model, s)
		if err != nil || !bytes.Equal(mask, want) {
			t.Fatalf("32-field mask = %x, want %x (%v)", mask, want, err)
		}
	})
	if allocs > 1 {
		t.Fatalf("32-field selection allocated %.0f times, want just the encoded mask", allocs)
	}

	// The last valid ID forces growth beyond the inline bitmap.
	sparse := &Model{Name: "Sparse", Fields: append([]Field(nil), model.Fields...)}
	sparse.Fields[31].ID = codec.MaxSelectionFieldID
	if err := s.RegisterModel(sparse); err != nil {
		t.Fatal(err)
	}
	if _, err := SelectToBatchFieldMask(duplicate, sparse, s); err == nil || !strings.Contains(err.Error(), "duplicate selected field") {
		t.Fatalf("duplicate sparse ID = %v", err)
	}
}

func TestRegisteredObjectCannotReplaceMissingStoredRelation(t *testing.T) {
	for _, metadata := range []Field{
		{RelationKind: RelationHasOne}, {TargetModule: "child"}, {Module: "extra"},
		{ForeignKey: "parentID"}, {LocalKey: "id"}, {RemoteKey: "parentID"},
	} {
		s := New()
		if err := s.RegisterType(&TypeDecl{Name: "Child", Fields: []Field{{ID: 1, Name: "text", Type: FieldString}}}); err != nil {
			t.Fatal(err)
		}
		field := metadata
		field.ID, field.Name, field.Type, field.TypeName, field.Relation = 1, "child", FieldModel, "Child", true
		parent := &Model{Name: "Parent", Fields: []Field{field}}
		if err := s.RegisterModel(parent); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PrepareRequestFieldMask([]*selection.Field{{Name: "child"}}, parent); err == nil || !strings.Contains(err.Error(), "not registered") {
			t.Fatalf("stored relation %+v resolved to a DTO: %v", metadata, err)
		}
	}
}

func TestFieldMaskScopesIDsToEachSelectionNode(t *testing.T) {
	s := New()
	if err := s.RegisterSealed(&Sealed{Name: "State", Variants: []Variant{
		{ID: 1, Name: "Draft", Fields: []Param{{ID: 1, Name: "text", Type: FieldString}}},
		{ID: 2, Name: "Published", Fields: []Param{{ID: 1, Name: "text", Type: FieldString}}},
	}}); err != nil {
		t.Fatal(err)
	}
	model := &Model{Name: "Story", Fields: []Field{
		{ID: 1, Name: "next", Type: FieldModel, TypeName: "Story", Relation: true},
		{ID: 2, Name: "state", Type: FieldSealed, TypeName: "State"},
		{ID: 3, Name: "id", Type: FieldInt},
	}}
	if err := s.RegisterModel(model); err != nil {
		t.Fatal(err)
	}
	node := func(name string, fields ...*selection.Field) *selection.Field {
		return &selection.Field{Name: name, Children: fields}
	}
	for _, duplicate := range [][]*selection.Field{
		{node("next", node("id")), node("next", node("id"))},
		{node("state", node("Draft"), node("Draft"))},
		{node("state", node("Published", node("text"), node("text")))},
	} {
		if _, err := SelectToBatchFieldMask(duplicate, model, s); err == nil || !strings.Contains(err.Error(), "duplicate selected field") {
			t.Fatalf("duplicate in %s: %v", selection.Format(duplicate), err)
		}
	}
	fields := []*selection.Field{
		node("next", node("next", node("id"))),
		node("state", node("Draft", node("text")), node("Published", node("text"))),
	}
	if _, err := SelectToBatchFieldMask(fields, model, s); err != nil {
		t.Fatal(err)
	}
}

func TestBoundedRequestPreservesBareObjectField(t *testing.T) {
	s := New()
	if err := s.RegisterType(&TypeDecl{Name: "Payload", Fields: []Field{{ID: 1, Name: "value", Type: FieldString}}}); err != nil {
		t.Fatal(err)
	}
	root := &Model{Name: "Record", Fields: []Field{{ID: 1, Name: "data", Type: FieldModel, TypeName: "Payload", Relation: true}}}
	if err := s.RegisterModel(root); err != nil {
		t.Fatal(err)
	}
	fields := []*selection.Field{{Name: "data"}}
	want := []byte{1, 1}
	mask, err := s.PrepareBoundedRequestFieldMask(fields, root, len(want))
	if err != nil || !bytes.Equal(mask, want) || fields[0].Children != nil {
		t.Fatalf("bare object changed the projection: %x, %v, %v", mask, fields[0].Children, err)
	}
}
