package lockfile

import (
	"bytes"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

func TestDecodeRequiresValidContract(t *testing.T) {
	raw, err := New().Encode()
	if err != nil {
		t.Fatal(err)
	}
	current, err := Decode(raw)
	if err != nil || current == nil || current.Version != currentVersion || current.NextAPIID != 1 {
		t.Fatalf("decoded %v / %v", current, err)
	}
	for _, tc := range []struct {
		input   string
		invalid bool
	}{
		{`{"version":3,"models":{},"apis":{},"next_api_id":0}`, true},
		{`{"version":3,"models":{},"apis":{},"next_api_id":1,"events":null}`, false},
		{`{"version":3,"version":3}`, false},
		{`{"version":2}`, false},
	} {
		lf, err := Decode([]byte(tc.input))
		if lf != nil || err == nil || errors.Is(err, ErrInvalidContract) != tc.invalid {
			t.Errorf("invalid lock %q produced %v / %v", tc.input, lf, err)
		}
	}
}

func TestV3EffectiveSurfaceChanges(t *testing.T) {
	previous := snapshotFixture()
	previous.Models["Retired"] = &ModelLock{Fields: map[string]Field{}, NextID: 3}
	previous.Models["M"].Fields["v"] = Field{ID: 1, Type: "Int", FieldOptions: &FieldOptions{Role: wire.Key}}
	previous.Types["T"].Fields["v"] = Field{ID: 1, Type: "State"}
	previous.APIs["read"].Result = "T"
	before := previous.APIs["read"]
	after := snapshotFixture()
	after.Models["M"].Fields["v"] = Field{ID: 1, Type: "Int", FieldOptions: &FieldOptions{Access: wire.Conditional, Source: "other"}}
	after.Types["T"].Service = "other"
	after.Enums["State"] = []string{"NEW", "OLD", "THIRD"}
	m := after.APIs["read"]
	m.Mode = "stream"
	m.Filters["v"] = []string{"eq"}
	m.Sorters = nil
	if changes := previous.BreakingChanges(previous.Catalog); len(changes) != 0 {
		t.Fatal("same definition changed", changes)
	}
	changes := previous.BreakingChanges(after.Catalog)
	for _, path := range []string{"model M.v", "type T service", "enum State", "api read", "api read return", "api read filter v", "api read sorters"} {
		if !hasBreakingPath(changes, path) {
			t.Fatal("missing", path, changes)
		}
	}
	before.Result = "Int"
	before.Params["p"] = Field{ID: 1, Type: "State"}
	if changes := previous.BreakingChanges(after.Catalog); hasBreakingPath(changes, "enum State") {
		t.Fatal("new input member blocked", changes)
	}
	after.Enums["State"] = []string{"OLD"}
	if changes := previous.BreakingChanges(after.Catalog); !hasBreakingPath(changes, "enum State") {
		t.Fatal("lost input member ignored")
	}
}

func TestFieldMetadataIsIndependentAcrossSnapshots(t *testing.T) {
	source := snapshotFixture()
	source.APIs["read"].Params["p"] = Field{ID: 1, Type: "Int", FieldOptions: &FieldOptions{Missing: wire.IntegerDefault(1)}}
	source.Models["M"].Fields["v"] = Field{ID: 1, Type: "Int", FieldOptions: &FieldOptions{Source: "origin", Access: wire.Conditional, Role: wire.Key}}
	out := New()
	if err := out.Update(source.Catalog); err != nil {
		t.Fatal(err)
	}
	original, err := out.Encode()
	if err != nil {
		t.Fatal(err)
	}
	before := *out
	if err := out.Update(source.Catalog); err != nil {
		t.Fatal(err)
	}
	for _, view := range []*LockFile{source, &before} {
		view.APIs["read"].Params["p"].FieldOptions.Missing.Default = "99"
		view.Models["M"].Fields["v"].FieldOptions.Source = "moved"
	}
	if encoded, err := out.Encode(); err != nil || !bytes.Equal(original, encoded) {
		t.Fatalf("catalog or previous snapshot mutated the new lock: %s, %v", encoded, err)
	}
	restored, err := readLock(original)
	if err != nil {
		t.Fatal(err)
	}
	if diff := out.BreakingChanges(restored.Catalog); len(diff) != 0 {
		t.Fatalf("round trip changed field details: %v", diff)
	}
	if encoded, err := restored.Encode(); err != nil || !bytes.Equal(original, encoded) {
		t.Fatalf("round trip changed lock bytes: %s, %v", encoded, err)
	}
}

func TestBreakingChangesKeepsSortedFieldPaths(t *testing.T) {
	previous, current := snapshotFixture(), snapshotFixture()
	previous.APIs["read"].Params["p"] = Field{ID: 1, Type: "Int", FieldOptions: &FieldOptions{Missing: wire.IntegerDefault(1)}}
	current.APIs["read"].Params["p"] = Field{ID: 1, Type: "Int", FieldOptions: &FieldOptions{Missing: wire.IntegerDefault(2)}}
	current.Models["M"].Fields["v"] = Field{ID: 1, Type: "String"}
	current.Events["E"].Fields["item"] = Field{ID: 2, Type: "Int"}
	changes := previous.BreakingChanges(current.Catalog)
	want := []BreakingChange{
		{"api read.p default", "default 1", "default 2"},
		{Path: "event E.item", After: "Int"},
		{"model M.v", "Int", "String"},
	}
	if !slices.Equal(changes, want) {
		t.Fatalf("breaking changes = %v, want %v", changes, want)
	}
}

func TestBreakingChangesChecksReplacedParameters(t *testing.T) {
	previous, current := snapshotFixture(), snapshotFixture()
	old := previous.APIs["read"]
	old.NextID = 4
	old.Params["old"] = Field{ID: 2, Type: "Int"}
	old.Params["oldOptional"] = Field{ID: 3, Type: "Int", FieldOptions: &FieldOptions{Missing: wire.IntegerDefault(1)}}
	next := current.APIs["read"]
	next.NextID = 6
	next.Params["required"] = Field{ID: 4, Type: "Int"}
	next.Params["optional"] = Field{ID: 5, Type: "Int", FieldOptions: &FieldOptions{Missing: wire.IntegerDefault(1)}}

	want := []BreakingChange{
		{Path: "api read.old", Before: "Int"},
		{Path: "api read.oldOptional", Before: "Int"},
		{Path: "api read.required", After: "Int"},
	}
	if got := previous.BreakingChanges(current.Catalog); !slices.Equal(got, want) {
		t.Fatalf("breaking changes = %v, want %v", got, want)
	}
}

func TestV3CheckPreviousRejectsInputFailures(t *testing.T) {
	lf := New()
	if err := lf.checkPrevious(iotest.ErrReader(io.ErrUnexpectedEOF)); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	if err := lf.checkPrevious(strings.NewReader(`{"version":3}`)); err == nil {
		t.Fatal("accepted incomplete previous file")
	}
}

func TestV3EncodeCannotSilentlyRewriteNames(t *testing.T) {
	lf := snapshotFixture()
	m := lf.APIs["read"]
	delete(lf.APIs, "read")
	lf.APIs["r\xff"] = m
	if data, err := lf.Encode(); err == nil || data != nil {
		t.Fatalf("invalid name was rewritten instead of rejected: %q", data)
	}
}

func TestV3CanonicalColdAndIncrementalIDs(t *testing.T) {
	input := files([]*ast.ModelDecl{model("Ledger", field("z", "Int"), field("a", "String"))}, []*ast.ApiDecl{api("z"), api("a")})
	input[0].APIs[1].Params = []*ast.ParamDecl{{Name: "units", Type: &ast.TypeRef{Name: "Int"}}, {Name: "account", Type: &ast.TypeRef{Name: "String"}}}
	saved := New()
	mustUpdate(t, saved, input)
	if saved.Version != 3 || saved.APIID("a") != 1 || saved.APIID("z") != 2 || saved.APIParamID("a", "account") != 1 || saved.FieldID("Ledger", "a") != 1 {
		t.Fatal("cold numbering depends on source order")
	}
	first, err := saved.Encode()
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(input[0].APIs[1].Params)
	slices.Reverse(input[0].APIs)
	slices.Reverse(input[0].Models[0].Fields)
	other := New()
	mustUpdate(t, other, input)
	if got, err := other.Encode(); err != nil || !bytes.Equal(first, got) {
		t.Fatalf("reorder changed contract: %s %v", got, err)
	}
	mustUpdate(t, saved, files([]*ast.ModelDecl{model("Ledger")}, []*ast.ApiDecl{api("a")}))
	path := lockValidationPath(t)
	if err := saved.Save(path); err != nil {
		t.Fatal(err)
	}
	saved, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	mustUpdate(t, saved, input)
	if saved.APIID("a") != 1 || saved.APIID("z") != 3 || saved.APIParamID("a", "account") != 3 || saved.FieldID("Ledger", "a") != 3 {
		t.Fatal("retired IDs reused")
	}
}
func TestV3NestedDefaultsAndReachability(t *testing.T) {
	ref := &ast.TypeRef{Name: "Item", IsList: true}
	input := files(nil, []*ast.ApiDecl{{Name: "submit", Params: []*ast.ParamDecl{{Name: "items", Type: ref}}, ReturnType: &ast.TypeRef{Name: "Receipt"}}})
	value := field("value", "Int")
	value.Default = &ast.Literal{Kind: token.Int, Value: "1"}
	item := &ast.TypeDecl{Name: "Item", Fields: []*ast.FieldDecl{value}}
	receipt := &ast.TypeDecl{Name: "Receipt", Fields: []*ast.FieldDecl{field("ok", "Boolean")}}
	input[0].Types = []*ast.TypeDecl{item, receipt}
	saved := New()
	mustUpdate(t, saved, input)
	receipt.Fields = append(receipt.Fields, field("extra", "String"))
	if changes := breaking(t, saved, input); len(changes) != 0 {
		t.Fatalf("output-only addition blocked: %v", changes)
	}
	item.Fields = append(item.Fields, field("extra", "String"))
	value.Default = &ast.Literal{Kind: token.Int, Value: "9"}
	changes := breaking(t, saved, input)
	if !hasBreakingPath(changes, "type Item.value default") || !hasBreakingPath(changes, "type Item.extra") {
		t.Fatalf("changed default or required input lost: %v", changes)
	}
}
func TestV3RejectsVersionBeforeRewriting(t *testing.T) {
	for _, raw := range []string{`{}`, `{"version":2,"models":{},"apis":{}}`, `{"version":1,"models":{},"apis":{}}`, `{"version":4}`} {
		path := lockValidationPath(t)
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if lf, err := Load(path); lf != nil || err == nil || !strings.Contains(err.Error(), "version") {
			t.Fatalf("accepted %s: %v", raw, err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != raw {
			t.Fatal("old lock overwritten")
		}
	}
}

func TestBreakingChangesPreservesScalarDefaultDiagnostics(t *testing.T) {
	previous := New()
	previous.APIs["read"] = methodWithID(1)
	previous.APIs["read"].Params["p"] = Field{ID: 1, Type: "Int", FieldOptions: &FieldOptions{Missing: Missing{Default: "1"}}}
	current := New()
	current.APIs["read"] = methodWithID(1)
	current.APIs["read"].Params["p"] = Field{Type: "Int", FieldOptions: &FieldOptions{Missing: Missing{Default: "2"}}}
	want := []BreakingChange{{"api read.p default", "default 1", "default 2"}}
	if got := previous.BreakingChanges(current.Catalog); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
