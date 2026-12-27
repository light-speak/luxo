package inferred

import (
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestColumnKeyDirectives(t *testing.T) {
	for _, sample := range []struct {
		name                       string
		primary, serial, automatic bool
	}{
		{"auto", false, false, true},
		{"id", true, false, false},
		{"serial", true, true, true},
		{"unique", false, false, false},
	} {
		primary, serial, automatic := ColumnKeyDirectives([]*ast.Directive{{Name: sample.name}})
		if primary != sample.primary || serial != sample.serial || automatic != sample.automatic {
			t.Errorf("@%s: primary=%t serial=%t automatic=%t", sample.name, primary, serial, automatic)
		}
	}
}

func TestDeclaredPrimaryKeyField(t *testing.T) {
	implicit := &ast.FieldDecl{Name: "id", Type: &ast.TypeRef{Name: "Int"}}
	id := &ast.FieldDecl{Name: "key", Type: &ast.TypeRef{Name: "UUID"}, Directives: []*ast.Directive{{Name: "id"}}}
	serial := &ast.FieldDecl{Name: "sequence", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: "serial"}}}
	for _, tc := range []struct {
		fields []*ast.FieldDecl
		want   *ast.FieldDecl
	}{
		{[]*ast.FieldDecl{implicit}, nil},
		{[]*ast.FieldDecl{implicit, id}, id},
		{[]*ast.FieldDecl{serial}, serial},
		{[]*ast.FieldDecl{serial, id}, nil},
		{[]*ast.FieldDecl{{}, {Type: &ast.TypeRef{Name: "Int", IsList: true}, Directives: id.Directives}}, nil},
	} {
		if got := DeclaredPrimaryKeyField(tc.fields); got != tc.want {
			t.Errorf("declared key=%v want=%v", got, tc.want)
		}
	}
}

func TestPrimaryKeyField(t *testing.T) {
	plain := &ast.FieldDecl{Name: "id", Type: &ast.TypeRef{Name: "Int"}}
	serial := &ast.FieldDecl{Name: "jobKey", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: "serial"}}}
	custom := &ast.FieldDecl{Name: "key", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "id"}}}
	for _, sample := range []struct {
		model *ast.ModelDecl
		want  *ast.FieldDecl
	}{
		{nil, nil}, {&ast.ModelDecl{}, nil},
		{&ast.ModelDecl{Fields: []*ast.FieldDecl{{Name: "id"}}}, nil},
		{&ast.ModelDecl{Fields: []*ast.FieldDecl{plain}}, plain},
		{&ast.ModelDecl{Fields: []*ast.FieldDecl{plain, serial}}, serial},
		{&ast.ModelDecl{Fields: []*ast.FieldDecl{plain, custom}}, custom},
		{&ast.ModelDecl{Fields: []*ast.FieldDecl{{Name: "name", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "unique"}}}}}, nil},
	} {
		if got := PrimaryKeyField(sample.model); got != sample.want {
			t.Fatalf("key=%v want=%v", got, sample.want)
		}
		want := "id"
		if sample.want != nil {
			want = sample.want.Name
		}
		if got := PrimaryKeyName(sample.model); got != want {
			t.Fatalf("name=%s want=%s", got, want)
		}
	}
}

func TestImplicitRelationKeys(t *testing.T) {
	owner := &ast.ModelDecl{Name: "Source", Fields: []*ast.FieldDecl{
		{Name: "key", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "id"}}},
		{Name: "targetUuid", Type: &ast.TypeRef{Name: "UUID"}},
	}}
	for _, sample := range []struct {
		list                     bool
		targetKey, local, remote string
		belongs                  bool
	}{
		{false, "uuid", "targetUuid", "uuid", true},
		{true, "uuid", "key", "sourceKey", false},
		{false, "id", "key", "sourceKey", false},
	} {
		local, remote, belongs := ImplicitRelationKeys(owner, &ast.FieldDecl{Type: &ast.TypeRef{Name: "Target", IsList: sample.list}}, sample.targetKey)
		if local != sample.local || remote != sample.remote || belongs != sample.belongs {
			t.Fatalf("keys=%s/%s/%v want=%+v", local, remote, belongs, sample)
		}
	}
	for _, field := range []*ast.FieldDecl{nil, {}} {
		local, remote, belongs := ImplicitRelationKeys(owner, field, "id")
		if local != "" || remote != "" || belongs {
			t.Fatal("incomplete field inferred a relation")
		}
	}
	if local, _, _ := ImplicitRelationKeys(nil, nil, "id"); local != "" {
		t.Fatal("nil owner inferred a key")
	}
	if got := ForeignKeyName("Équipe", "clé"); got != "équipeClé" {
		t.Fatal(got)
	}
}

func TestConflictingProjectionKey(t *testing.T) {
	by := func(local, remote string) *ast.Directive {
		return &ast.Directive{Name: "by", Args: []*ast.NamedArg{
			{Value: &ast.Ident{Name: local}}, {Value: &ast.Ident{Name: remote}},
		}}
	}
	hidden := &ast.Directive{Name: "hidden"}
	owner := &ast.FieldDecl{Directives: []*ast.Directive{hidden, by("authorId", "id")}}
	for _, test := range []struct {
		name     string
		key      *ast.Directive
		conflict bool
	}{
		{"implicit", nil, false},
		{"same", by("authorId", "id"), false},
		{"changed source", by("editorId", "id"), true},
		{"changed target", by("authorId", "accountId"), true},
		{"malformed", by("authorId", ""), true},
	} {
		projection := &ast.FieldDecl{Directives: []*ast.Directive{hidden}}
		var want *ast.Directive
		if test.key != nil {
			projection.Directives = append(projection.Directives, test.key)
			if test.conflict {
				want = test.key
			}
		}
		if got := ConflictingProjectionKey(owner, projection); got != want {
			t.Errorf("%s: got %p, want %p", test.name, got, want)
		}
	}
	projection := &ast.FieldDecl{Directives: []*ast.Directive{by("authorId", "id")}}
	if got := ConflictingProjectionKey(&ast.FieldDecl{}, projection); got != projection.Directives[0] {
		t.Fatal("a projection cannot establish an implicit owner's key")
	}
}

func TestForeignKeyNameBoundaries(t *testing.T) {
	for _, sample := range []struct{ model, key, want string }{
		{"", "", ""}, {"", "id", "Id"}, {"Source", "", "source"},
		{"Équipe", "clé", "équipeClé"}, {"Source", "ȿ", "sourceⱾ"},
	} {
		if got := ForeignKeyName(sample.model, sample.key); got != sample.want {
			t.Fatalf("%q/%q = %q want %q", sample.model, sample.key, got, sample.want)
		}
	}
}

func TestRelationDirectiveRules(t *testing.T) {
	for _, name := range []string{"String", "Int", "UUID"} {
		if !RelationKeyType(name) {
			t.Fatal(name)
		}
	}
	if RelationKeyType("Boolean") {
		t.Fatal("Boolean key")
	}
	for _, name := range []string{"via", "hidden", "visible", "internal"} {
		if !BlocksViaHop(name) {
			t.Fatal(name)
		}
	}
	if BlocksViaHop("by") {
		t.Fatal("direct key remapping blocks selection")
	}
}
