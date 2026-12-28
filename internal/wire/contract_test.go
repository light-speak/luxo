package wire

import (
	"encoding/json"
	"errors"
	"testing"
	"unsafe"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestFieldStorageAndWireShape(t *testing.T) {
	if got := unsafe.Sizeof(Field{}); got > 4*unsafe.Sizeof(uintptr(0)) {
		t.Fatalf("field map value takes %d bytes even with no metadata", got)
	}
	for _, s := range []string{
		`{"id":1,"type":"Int"}`,
		`{"id":2,"type":"Int","missing":{"default":"0"},"source":"shop","access":"conditional","role":"key"}`,
		`{"id":3,"type":"Int?","missing":{"policy":"null"}}`,
	} {
		var f Field
		if err := json.Unmarshal([]byte(s), &f); err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(f)
		if err != nil || string(got) != s {
			t.Fatalf("field %s encoded as %s: %v", s, got, err)
		}
	}
}

func TestFieldOptionsDoNotAlias(t *testing.T) {
	var store FieldOptionsBuffer
	const n = 130
	var fields [n]Field
	if (Field{}).Options() != (FieldOptions{}) || store.Copy(FieldOptions{}, n) != nil {
		t.Fatal("ordinary field allocated additional metadata")
	}
	for i := range fields {
		fields[i].FieldOptions = store.Copy(FieldOptions{Missing: IntegerDefault(i)}, n-i)
	}
	for i, field := range fields {
		if got := field.Options().Missing; got != IntegerDefault(i) {
			t.Fatalf("field %d changed after buffer growth: %v", i, got)
		}
	}
}

func TestFieldMetadataAccessOnRequiredAndExtendedFields(t *testing.T) {
	for _, f := range []Field{
		{Type: "Int"},
		{Type: "Int", FieldOptions: &FieldOptions{Missing: IntegerDefault(7), Source: "report", Access: Conditional, Role: Key}},
	} {
		want := f.Options()
		if f.Missing() != want.Missing || f.Source() != want.Source || f.Access() != want.Access || f.Role() != want.Role {
			t.Fatalf("wrong metadata for %v", f)
		}
	}
}

func TestTypeAndMissing(t *testing.T) {
	ref := &ast.TypeRef{Name: "Box", TypeArgs: []*ast.TypeRef{{Tuple: []*ast.TypeRef{{Name: "Int"}, {Name: "String", Nullable: true}}}}, IsList: true, Nullable: true}
	if got := TypeName(ref); got != "[Box<(Int,String?)>]?" || TypeName(nil) != "Void" {
		t.Fatal(got)
	}
	for _, v := range []struct {
		m        Missing
		describe string
		optional bool
	}{{Missing{}, "required", false}, {IntegerDefault(-2), "default -2", true}, {Missing{Default: "\"private\""}, "default <redacted>", true}, {Missing{Policy: Preserve}, "preserve", true}} {
		if v.m.String() != v.describe || v.m.Optional() != v.optional {
			t.Error(v)
		}
	}
}

func TestFieldMetadataUsesTextOnDisk(t *testing.T) {
	testLabels(t, ParseAccess, []Access{Public, Conditional, Hidden, Internal}, []string{"", "conditional", "hidden", "internal"})
	testLabels(t, ParseRole, []Role{Column, Key, Computed, Relation}, []string{"", "key", "computed", "relation"})
	testLabels(t, ParsePolicy, []Policy{Required, UseNull, Preserve, Unloaded, Database}, []string{"", "null", "preserve", "unloaded", "database"})
}

func testLabels[T interface {
	~uint8
	Valid() bool
	String() string
	MarshalText() ([]byte, error)
	AppendText([]byte) ([]byte, error)
}](t *testing.T, parse func(string) (T, error), tags []T, names []string) {
	t.Helper()
	for i, tag := range tags {
		b, err := json.Marshal(tag)
		raw, textErr := tag.MarshalText()
		parsed, parseErr := parse(names[i])
		if textErr != nil || parseErr != nil || parsed != tag || string(raw) != names[i] {
			t.Fatalf("wrong field tag %q, %v, %v", names[i], textErr, parseErr)
		}
		prefixed, appendErr := tag.AppendText([]byte("field:"))
		if appendErr != nil || string(prefixed) != "field:"+names[i] {
			t.Fatalf("wrong text for %s: %s, %v", tag, prefixed, appendErr)
		}
		var decoded T
		if err != nil || !tag.Valid() || tag.String() != names[i] || string(b) != `"`+names[i]+`"` || json.Unmarshal(b, &decoded) != nil || decoded != tag {
			t.Fatalf("failed to round trip %q as text: %s, %v", names[i], b, err)
		}
	}
	unknown := T(255)
	if _, err := json.Marshal(unknown); err == nil || unknown.Valid() || unknown.String() == "" {
		t.Error("unknown field tag was accepted")
	}
	if err := json.Unmarshal([]byte(`"unknown"`), &unknown); err == nil || unknown != 255 {
		t.Error("unknown label was accepted or changed the destination")
	}
}

func TestIDsSkipRetiredSpacesAndKeepEmptyDeclarations(t *testing.T) {
	fields := map[string]Field{"unit": {ID: 3}}
	objects := map[string]*Object{"old": {NextID: 4}, "empty": {Service: "cart"}, "active": {Service: "cart", Fields: fields}}
	c := Catalog{Events: objects, Models: objects, Types: map[string]*Object{"active": {NextID: 8}}, APIs: map[string]*Method{"add": {ID: 7, Params: fields}}}
	ids := c.IDs()
	for _, group := range []map[string]map[string]int{ids.ModelFields, ids.EventFields} {
		if len(group) != 2 || group["empty"] == nil || group["active"]["unit"] != 3 {
			t.Error(group)
		}
		group["active"]["unit"] = 5
	}
	if ids.APIs["add"] != 7 || ids.APIParams["add"]["unit"] != 3 || fields["unit"].ID != 3 {
		t.Fatal(ids)
	}
}

func TestValidateSpaceChecksAllDeclarationsBeforeIdentifierErrors(t *testing.T) {
	invalid := map[string]int{"a": -1, "b": 0, "c": 11}
	id := func(i int) int { return i }
	metadata := errors.New("bad metadata")
	for _, want := range []error{nil, metadata} {
		seen := map[string]bool{}
		check := func(name string, value int) error {
			if v, ok := invalid[name]; !ok || v != value || seen[name] {
				t.Fatalf("unexpected declaration %q=%d", name, value)
			}
			seen[name] = true
			if len(seen) == len(invalid) {
				return want
			}
			return nil
		}
		n, err := ValidateSpace("test", invalid, id, 10, check)
		if n != 0 || len(seen) != len(invalid) || err == nil || (want != nil && !errors.Is(err, want)) {
			t.Fatalf("max=%d checked=%v error=%v, expected metadata error %v or the invalid ID", n, seen, err, want)
		}
	}
}

func TestValidateSpace(t *testing.T) {
	id := func(i int) int { return i }
	for _, v := range []map[string]int{{"": 1}, {"a": -1}, {"a": 0, "b": -1}, {"a": 11}, {"a": 1, "b": 1}} {
		if _, err := ValidateSpace("test", v, id, 10, nil); err == nil {
			t.Error(v)
		}
	}
	if n, err := ValidateSpace("test", map[string]int{"a": 10, "b": 2}, id, 10, nil); err != nil || n != 10 {
		t.Fatal(n, err)
	}
	const maxID = 1<<31 - 1
	all := map[string]int{"first": 1, "word": 64, "next": 65, "last": 256, "spill": 257, "sparse": maxID}
	if n, err := ValidateSpace("test", all, id, maxID, nil); err != nil || n != maxID {
		t.Fatal(n, err)
	}
	for _, i := range []int{1, 64, 65, 256, 257, maxID} {
		all["duplicate"] = i
		if _, err := ValidateSpace("test", all, id, maxID, nil); err == nil {
			t.Fatal("missed duplicate", i)
		}
	}
}

func TestValidateSpaceSingleDeclaration(t *testing.T) {
	const maxID = 1<<31 - 1
	id := func(i int) int { return i }
	for _, n := range []int{1, maxID} {
		items := map[string]int{"field": n}
		seen := 0
		check := func(name string, v int) error {
			if name != "field" || v != n {
				t.Fatalf("unexpected declaration %q=%d", name, v)
			}
			seen++
			return nil
		}
		if got, err := ValidateSpace("single", items, id, maxID, check); err != nil || got != n || seen != 1 {
			t.Fatalf("max=%d, err=%v, checks=%d", got, err, seen)
		}
		if allocs := testing.AllocsPerRun(100, func() {
			_, _ = ValidateSpace("single", items, id, maxID, nil)
		}); allocs != 0 {
			t.Errorf("checking a single ID %d allocated %g times", n, allocs)
		}
	}
}
