package inferred

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestCRUDParametersRetainFieldIdentityAcrossStorageSizes(t *testing.T) {
	for _, count := range []int{1, 7, 8, 9, 32, 128} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			api, route := crudParameterPair(count)
			want := slices.Clone(api.Params)
			if err := CheckCRUDContract(api, route, isParcelState); err != nil || !slices.Equal(want, api.Params) {
				t.Fatal(err)
			}
			api.Params = api.Params[:count-1]
			if issue := CheckCRUDContract(api, route, isParcelState); issue == nil || !strings.Contains(issue.Message, "required parameter 'field0'") {
				t.Fatal(issue)
			}
			api.Params = append(api.Params, want[count-1], want[0])
			if issue := CheckCRUDContract(api, route, isParcelState); issue == nil || !strings.Contains(issue.Message, "is not read") {
				t.Fatal(issue)
			}
		})
	}
}

func crudParameterPair(count int) (*ast.ApiDecl, CRUDRoute) {
	item := &ast.ModelDecl{Name: "Parcel"}
	api := &ast.ApiDecl{Name: "createParcel", ReturnType: &ast.TypeRef{Name: item.Name}}
	for index := range count {
		field := &ast.FieldDecl{Name: fmt.Sprintf("field%d", index), Type: &ast.TypeRef{Name: "Int"}}
		item.Fields = append(item.Fields, field)
		api.Params = append(api.Params, &ast.ParamDecl{Name: field.Name, Type: field.Type})
	}
	slices.Reverse(api.Params)
	return api, CRUDRoute{Operation: "create", Model: item}
}

func BenchmarkCRUDParameterCheck(b *testing.B) {
	for _, count := range []int{1, 8, 128} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			api, route := crudParameterPair(count)
			b.ReportAllocs()
			for b.Loop() {
				if issue := CheckCRUDContract(api, route, isParcelState); issue != nil {
					b.Fatal(issue)
				}
			}
		})
	}
}

func TestAutoManagedColumnInputs(t *testing.T) {
	auto := &ast.Directive{Name: "auto"}
	id := &ast.Directive{Name: "id"}
	serial := &ast.Directive{Name: "serial"}
	unique := &ast.Directive{Name: "unique"}
	noTime := []*ast.Directive{{Name: "noTime"}}
	for i, tc := range []struct {
		name, typ    string
		field, model []*ast.Directive
		want         bool
	}{
		{"id", "Int", []*ast.Directive{id, unique}, nil, false},
		{"id", "Int", []*ast.Directive{id, auto}, nil, true},
		{"id", "Int", []*ast.Directive{auto, id}, nil, true},
		{"id", "Int", []*ast.Directive{unique, serial}, noTime, true},
		{"createdAt", "DateTime", nil, nil, true},
		{"updatedAt", "DateTime", nil, noTime, false},
		{"createdAt", "String", nil, nil, false},
		{"changedAt", "DateTime", nil, nil, false},
	} {
		field := &ast.FieldDecl{Name: tc.name, Type: &ast.TypeRef{Name: tc.typ}, Directives: tc.field}
		if got := AutoManagedColumn(field, tc.model); got != tc.want {
			t.Errorf("case %d (%s %s): managed=%t, want %t", i, tc.name, tc.typ, got, tc.want)
		}
	}
}
