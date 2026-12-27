package inferred

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestContractKeepsExplicitDeclarationsWithoutCopy(t *testing.T) {
	api := &ast.ApiDecl{Name: "reduce", Directives: []*ast.Directive{{Name: "native"}}}
	if allocations := testing.AllocsPerRun(25, func() {
		if Contract(api, nil) != api {
			t.Fatal("explicit API lost its declaration")
		}
	}); allocations != 0 {
		t.Fatalf("explicit API allocated %g times", allocations)
	}
}

func TestRegistrationWithoutInferredQueryKeepsSignature(t *testing.T) {
	api := &ast.ApiDecl{Name: "updatePurchase", ReturnType: &ast.TypeRef{Name: "Purchase"}}
	models := map[string]*ast.ModelDecl{"Purchase": {Name: "Purchase"}}
	if Contract(api, models) != api {
		t.Fatal("plain registration was replaced by a query")
	}
	if derived, list := DeriveContract(api, models); derived || list != nil || api.ReturnType.Name != "Purchase" {
		t.Fatalf("unexpected registration derivation: derived=%t list=%v api=%+v", derived, list, api)
	}
}

func TestCRUDLookupMatchesGeneratedRoutes(t *testing.T) {
	long := strings.Repeat("Long", 20) + "History"
	models := make(map[string]*ast.ModelDecl)
	var file ast.File
	directives := []*ast.Directive{{Name: "crud"}}
	for _, name := range []string{"Task", "Tasks", "Company", "Companie", "History", "Address", "Addresse", "Gateway", long} {
		model := &ast.ModelDecl{Name: name, Directives: directives}
		models[name] = model
		file.Models = append(file.Models, model)
	}
	expected := make(map[string]CRUDRoute)
	for _, model := range file.Models {
		for _, operation := range model.CRUDOperations() {
			name := ast.CRUDAPIName(model.Name, operation)
			if _, exists := expected[name]; exists {
				expected[name] = CRUDRoute{}
			} else {
				expected[name] = CRUDRoute{Model: model, Operation: operation}
			}
		}
	}
	for name, want := range expected {
		if got := CRUDRouteInModels(name, models); got != want {
			t.Fatalf("%s resolves to %+v by index and %+v by declaration", name, got, want)
		}
	}
	for _, name := range []string{"fetchTask", "getTaskById", "list" + long + "Unknownies"} {
		if indexed := CRUDRouteInModels(name, models); indexed.Model != nil {
			t.Fatalf("unknown route %s resolves to %+v", name, indexed)
		}
	}
	for _, name := range []string{"listHistories", "listCompanies", ast.CRUDAPIName(long, "list")} {
		if allocations := testing.AllocsPerRun(25, func() { CRUDRouteInModels(name, models) }); allocations != 0 {
			t.Fatalf("%s lookup allocated %g times", name, allocations)
		}
	}
}

func TestPlainListResolutionDoesNotAllocate(t *testing.T) {
	api := &ast.ApiDecl{Name: "listParcels"}
	model := &ast.ModelDecl{Name: "Parcel", Directives: []*ast.Directive{{Name: "crud"}}}
	models := map[string]*ast.ModelDecl{"Parcel": model}
	if allocations := testing.AllocsPerRun(100, func() {
		query := Parse(api.Name, models)
		if query == nil || query.CRUDListModel(api, models) != model {
			t.Fatal("lost list route")
		}
	}); allocations != 0 {
		t.Fatalf("plain list handler selection allocated %g times", allocations)
	}
}

func TestPlainListKeepsCRUDOnlyForTheDeclaredRoute(t *testing.T) {
	model := &ast.ModelDecl{Name: "Parcel", Directives: []*ast.Directive{{Name: "crud"}}}
	models := map[string]*ast.ModelDecl{"Parcel": model}
	const name = "listParcels"
	plain := Parse(name, models)
	if plain == nil {
		t.Fatal("expected a name-derived list")
	}
	for _, declaration := range []*ast.ApiDecl{
		{Name: name},
		{Name: name, Directives: []*ast.Directive{{Name: "paginate"}, {Name: "rateLimit"}, {Name: "deprecated"}}},
	} {
		if plain.CRUDListModel(declaration, models) != model {
			t.Fatal("lost model query controls", declaration)
		}
	}
	for _, directive := range []string{"scope", "cache", "auth", "native", "stream"} {
		api := &ast.ApiDecl{Name: name, Directives: []*ast.Directive{{Name: directive}}}
		if plain.CRUDListModel(api, models) != nil {
			t.Fatalf("@%s was silently dropped", directive)
		}
	}
	for _, declaration := range []*ast.ApiDecl{
		{Name: name, Body: &ast.Block{}},
		{Name: "getParcel"},
		{Name: name, Params: []*ast.ParamDecl{{Name: "reference"}}},
		{Name: "listOtherParcels"},
	} {
		if plain.CRUDListModel(declaration, models) != nil {
			t.Fatal("a distinct operation fell back to CRUD", declaration)
		}
	}
	models["Parcels"] = &ast.ModelDecl{Name: "Parcels"}
	if query := Parse(name, models); query == nil || query.ModelName != "Parcels" || query.CRUDListModel(&ast.ApiDecl{Name: name}, models) != nil {
		t.Fatalf("the plural model was mistaken for the singular model's list: %+v", query)
	}
}

func TestMergeModuleExtensionsKeepsSeparateProjections(t *testing.T) {
	extension := func(name, field string) *ast.ExtendDecl {
		return &ast.ExtendDecl{Name: name, Fields: []*ast.FieldDecl{{Name: field}}}
	}
	shop := &ast.File{Name: "shop", Extends: []*ast.ExtendDecl{extension("Item", "label"), extension("User", "id")}}
	other := &ast.File{Name: "billing", Extends: []*ast.ExtendDecl{extension("User", "email")}}
	local := &ast.File{Name: "shop", Models: []*ast.ModelDecl{{Name: "Receipt"}}}
	module := func(name string) string { return name }
	if got := MergeModuleExtensions([]*ast.File{local, other}, module); got[0] != local || got[1] != other {
		t.Fatal("a single projection should leave its service files intact")
	}
	files := []*ast.File{shop, other}
	if got := MergeModuleExtensions(files, module); got[0] != shop || got[1] != other {
		t.Fatal("unrelated projections should not be copied")
	}
	more := &ast.File{Name: "shop", Extends: []*ast.ExtendDecl{extension("User", "name")}}
	got := MergeModuleExtensions(append(files, local, more), module)
	if got[1] != other || got[2] != local || len(got[3].Extends) != 0 || got[0].Extends[0] != shop.Extends[0] {
		t.Fatal("an independent declaration was merged or discarded")
	}
	fields := got[0].Extends[1].Fields
	if len(fields) != 2 || fields[0].Name != "id" || fields[1].Name != "name" || len(shop.Extends[1].Fields) != 1 {
		t.Fatal("incorrect local projection", fields)
	}
}

func TestExecutableQueryRequiresLocalCatalogStorage(t *testing.T) {
	const name = "getReceiptById"
	projection := parseQueryCatalog(t, `extend Receipt { id: UUID }`)
	owner := parseQueryCatalog(t, `model Receipt @noTime { id: UUID @id }`)
	models := Models([]*ast.File{projection})
	if issue := InspectName(name, models, nil, nil, nil); issue.Kind != NameValid {
		t.Fatalf("the projected field should be known to name inspection: %+v", issue)
	}
	issue := InspectExecutableName(name, models, nil, nil, nil)
	if issue.Kind != NameProjectedModel || issue.Detail != "Receipt" {
		t.Fatalf("query on a remote projection: %+v", issue)
	}
	message := ProjectionQueryProblem(name, issue.Detail)
	if !strings.Contains(message, name) || !strings.Contains(message, "Receipt.load(id)") {
		t.Fatalf("projection diagnostic is missing the API or explicit load: %s", message)
	}
	models = Models([]*ast.File{owner, projection})
	if issue := InspectExecutableName(name, models, nil, nil, nil); issue.Kind != NameValid {
		t.Fatalf("the owning service has query storage: %+v", issue)
	}
}
