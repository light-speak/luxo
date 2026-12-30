package codegen

import (
	"bytes"
	"strconv"
	"strings"
	"testing"

	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

func TestWirePlanRejectsInvalidPayloadsAndProjections(t *testing.T) {
	intField := &ast.FieldDecl{Name: "count", Type: &ast.TypeRef{Name: "Int"}}
	owner := &ast.File{Name: "origin/owner/main.luxo", Models: []*ast.ModelDecl{{Name: "Inventory", Fields: []*ast.FieldDecl{intField}}}}
	invalid := &ast.Literal{Kind: token.Null}
	param := &ast.ParamDecl{Name: "count", Type: intField.Type, Default: invalid}
	for name, file := range map[string]*ast.File{
		"api default":     {APIs: []*ast.ApiDecl{{Name: "countAll", Params: []*ast.ParamDecl{param}}}},
		"type default":    {Types: []*ast.TypeDecl{{Name: "Entry", Fields: []*ast.FieldDecl{{Name: "count", Type: intField.Type, Default: invalid}}}}},
		"event default":   {Events: []*ast.EventDecl{{Name: "Changed", Params: []*ast.ParamDecl{param}}}},
		"duplicate field": {Models: []*ast.ModelDecl{{Name: "Repeated", Fields: []*ast.FieldDecl{intField, intField}}}},
		"projection type": {Extends: []*ast.ExtendDecl{{Name: "Inventory", Fields: []*ast.FieldDecl{{Name: "count", Type: &ast.TypeRef{Name: "String"}}}}}},
		"missing owner":   {Extends: []*ast.ExtendDecl{{Name: "Missing", Fields: []*ast.FieldDecl{intField}}}},
	} {
		file.Name = "origin/other/main.luxo"
		if _, err := CompileWire([]*ast.File{file, owner}); err == nil {
			t.Error("accepted", name)
		}
	}
}

func TestWirePlanPreservesRelationAndQueryMetadata(t *testing.T) {
	file := parseStreamEnumSource(t, "origin/shop/main.luxo", `model Vendor @noTime {id: Int @id}
model Item @noTime {id: Int @id vendorId: Int vendor: Vendor @by(vendorId -> id)}
event Changed(count: Int = 9)`)
	plan, err := CompileWire([]*ast.File{file})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Catalog.Models["Item"].Fields["vendor"].Role() != wire.Relation || plan.Catalog.Events["Changed"].Fields["count"].Missing().Default != "9" {
		t.Fatal(plan.Catalog)
	}
	query := &schema.QueryCapabilities{Filters: []schema.QueryFilter{{Field: "kind", Operators: []string{"ne", "eq"}}}, Sorters: []string{"title", "id"}}
	m, err := (schemaAPIInfo{query: query, params: []*ast.ParamDecl{{Name: "arg", Type: &ast.TypeRef{Name: "Int", Nullable: true}}}, optionalParams: map[string]bool{"arg": true}}).wireMethod()
	if err != nil || m.Filters["kind"][0] != "eq" || m.Sorters[0] != "id" || m.Params["arg"].Missing().Policy != wire.UseNull {
		t.Fatal(m, err)
	}
	if query.Filters[0].Operators[0] != "ne" || query.Sorters[0] != "title" {
		t.Fatal("mutated compiler query order")
	}
}

func TestWirePlanIndexesOwnershipForProjectedModels(t *testing.T) {
	owner := parseStreamEnumSource(t, "origin/shop/models.luxo", `model Item @noTime { id: Int @id title: String }
model Unused @noTime { id: Int @id }`)
	consumer := parseStreamEnumSource(t, "origin/billing/items.luxo", `extend Item { id: Int title: String }`)
	plan, err := CompileWire([]*ast.File{consumer, owner})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.events.ModelFields) != 1 || !plan.events.ModelFields["Item"]["id"] || !plan.events.ModelFields["Item"]["title"] {
		t.Fatalf("unexpected projection ownership: %v", plan.events.ModelFields)
	}
	if plan.Catalog.APIs["svc:batchLoad:Item"] == nil || plan.Catalog.APIs["svc:batchLoad:Unused"] != nil {
		t.Fatalf("incorrect remote loaders: %v", plan.Catalog.APIs)
	}
	standalone := BuildEventContext([]*ast.File{owner, consumer}, "")
	if !standalone.ModelFields["Unused"]["id"] {
		t.Fatal("standalone event context lost direct access to owned model fields")
	}
}

func TestWirePlanKeepsCustomExternalModelKeys(t *testing.T) {
	file := parseStreamEnumSource(t, "origin/shop/models.luxo", `model Conventional @noTime { id: Int @id }
model Shipment @noTime { ref: Int @id }
model Ticket @noTime { id: UUID @id }`)
	plan, err := CompileWire([]*ast.File{file})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.events.ModelIDField) != 1 || len(plan.events.ModelIDType) != 1 {
		t.Fatal("the plan retained redundant metadata for conventional keys")
	}
	gen, err := plan.NewGenerator(StableIDs{}, DriverPG, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ model, name, typ string }{
		{"Conventional", "id", "Int"}, {"Shipment", "ref", "Int"}, {"Ticket", "id", "UUID"},
	} {
		if name, typ := gen.externalModelIDFieldName(tc.model), gen.externalModelIDTypeName(tc.model); name != tc.name || typ != tc.typ {
			t.Errorf("%s: got %s %s, want %s %s", tc.model, name, typ, tc.name, tc.typ)
		}
	}
}

func TestWirePlanKeepsSingleServiceRoutesInFileOrder(t *testing.T) {
	one := parseStreamEnumSource(t, "origin/notes/one.luxo", `api first(): Int { return 1 }`)
	two := parseStreamEnumSource(t, "origin/notes/two.luxo", `api second(): Int { return 2 }`)
	files := []*ast.File{two, one}
	plan, err := CompileWire(files)
	if err != nil {
		t.Fatal(err)
	}
	if plan.modules != nil {
		t.Fatal("a single service allocated a module lookup map")
	}
	if routes := plan.routes(files); len(routes) != 2 || routes[0].name != "second" || routes[1].name != "first" {
		t.Fatalf("service routes changed order: %v", routes)
	}
	if routes := plan.routes([]*ast.File{{Name: "origin/elsewhere/main.luxo"}}); len(routes) != 0 {
		t.Fatalf("routes leaked into an unrelated module: %v", routes)
	}
}

func TestWirePlanInfersFromExpandedModelsAcrossFilesOfOneService(t *testing.T) {
	base := &ast.ModelDecl{Name: "Entry", Fields: []*ast.FieldDecl{{Name: "label", Type: &ast.TypeRef{Name: "String"}}}}
	child := &ast.ModelDecl{Name: "Note", Parents: []string{"Entry"}}
	files := []*ast.File{
		{Name: "origin/notes.luxo", Models: []*ast.ModelDecl{base}},
		{Name: "origin/notes/model.luxo", Models: []*ast.ModelDecl{child}, APIs: []*ast.ApiDecl{{Name: "getNoteByLabel"}}},
	}
	plan, err := CompileWire(files)
	if err != nil {
		t.Fatal(err)
	}
	method := plan.Catalog.APIs["getNoteByLabel"]
	if method.Service != "notes" || method.Result != "Note" || method.Params["label"].Type != "String" {
		t.Fatalf("inferred method did not see the local inherited field: %+v", method)
	}
	if len(child.Fields) != 0 {
		t.Fatal("contract inference mutated inherited source fields")
	}
}

func TestWirePlanPreservesTheModelScopeOfProjectedAPIs(t *testing.T) {
	owner := parseStreamEnumSource(t, "origin/shop/models.luxo", `model Item @noTime { id: Int @id title: String }`)
	projector := parseStreamEnumSource(t, "origin/billing/items.luxo", `extend Item { id: Int }
api getItemById
api getItemByTitle`)
	other := parseStreamEnumSource(t, "origin/support/items.luxo", `api countItemsById`)
	plan, err := CompileWire([]*ast.File{owner, projector, other})
	if err != nil {
		t.Fatal(err)
	}
	if method := plan.Catalog.APIs["getItemById"]; method.Service != "billing" || method.Result != "Item" || method.Params["id"].Type != "Int" {
		t.Fatalf("projected field did not supply the inferred contract: %+v", method)
	}
	for _, name := range []string{"getItemByTitle", "countItemsById"} {
		if method := plan.Catalog.APIs[name]; method.Result != "Void" || len(method.Params) != 0 {
			t.Errorf("the owner model leaked into the scope of %s: %+v", name, method)
		}
	}
	duplicate := &ast.File{Name: "origin/other/item.luxo", Models: owner.Models}
	if _, err := CompileWire([]*ast.File{owner, duplicate}); err == nil || !strings.Contains(err.Error(), "duplicate wire model Item") {
		t.Fatalf("duplicate ownership was not rejected: %v", err)
	}
}

func TestWirePlanMergesLocalExtensionsWithoutAProjectionIndex(t *testing.T) {
	models := parseStreamEnumSource(t, "origin/notes/models.luxo", `model Note @noTime { id: Int @id }
model Tag @noTime { id: Int @id noteId: Int }
model Comment @noTime { id: Int @id noteId: Int }`)
	tags := parseStreamEnumSource(t, "origin/notes/tags.luxo", `extend Note { tags: [Tag] @by(id -> noteId) }`)
	comments := parseStreamEnumSource(t, "origin/notes/comments.luxo", `extend Note { comments: [Comment] @by(id -> noteId) }`)
	input := semantic.AnalyzeModules([]*ast.File{models, tags, comments})
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	plan, err := CompileWire(input.Files)
	if err != nil {
		t.Fatal(err)
	}
	fields := plan.Catalog.Models["Note"].Fields
	if len(fields) != 3 || fields["tags"].Type != "[Tag]" || fields["comments"].Type != "[Comment]" ||
		plan.events.ModelFields != nil || len(plan.Catalog.APIs) != 0 {
		t.Fatal("merged local extension gained a projection or lost its relations", fields)
	}
}

func TestWireLocalRelationsWithoutModuleIsolation(t *testing.T) {
	for _, name := range []string{"origin/notes/main.luxo", "origin/notes/links.luxo"} {
		t.Run(name, func(t *testing.T) {
			const models = `model Note @noTime { id: Int @id }
model Tag @noTime { id: Int @id noteId: Int }`
			const relation = `extend Note { tags: [Tag] @by(id -> noteId) }`
			owner := parseStreamEnumSource(t, "origin/notes/main.luxo", models)
			files := []*ast.File{owner}
			if name == owner.Name {
				owner.Extends = parseStreamEnumSource(t, name, relation).Extends
			} else {
				files = []*ast.File{parseStreamEnumSource(t, name, relation), owner}
			}
			input := semantic.Analyze(files)
			if len(input.Errors) != 0 {
				t.Fatal(input.Errors)
			}
			plan, err := CompileWire(input.Files)
			if err != nil {
				t.Fatal(err)
			}
			linked := plan.Catalog.Models["Note"].Fields["tags"]
			if linked.Type != "[Tag]" || len(owner.Models[0].Fields) != 1 {
				t.Fatalf("unexpected relation or mutated declaration: %+v", linked)
			}
			if field := input.Types["Note"].LookupField("tags"); field == nil || field.Type.Name != "Tag" {
				t.Fatalf("missing local relation in analyzer: %+v", field)
			}
		})
	}
}

func TestLocalExtensionOwnershipFollowsSourceFiles(t *testing.T) {
	for _, dir := range []string{"origin/notes/", "notes/", "/workspace/origin/notes/"} {
		t.Run(dir, func(t *testing.T) {
			owner := parseStreamEnumSource(t, "editor-buffer", `model Note @noTime { id: Int @id }
model Tag @noTime { id: Int @id noteId: Int }`)
			owner.Name = dir + "models.luxo"
			links := parseStreamEnumSource(t, dir+"links.luxo", `extend Note { tags: [Tag] }`)
			for _, isolated := range []bool{false, true} {
				input := semantic.AnalyzeWithOptions([]*ast.File{links, owner}, semantic.Options{ModuleIsolation: isolated})
				if len(input.Errors) > 0 {
					t.Errorf("isolated=%t: %v", isolated, input.Errors)
					continue
				}
				plan, err := CompileWire(input.Files)
				if err != nil {
					t.Errorf("isolated=%t: %v", isolated, err)
					continue
				}
				if input.Types["Note"].LookupField("tags") == nil || plan.Catalog.Models["Note"].Fields["tags"].Type != "[Tag]" || moduleNameFromFile(owner.Name) != "notes" {
					t.Errorf("isolated=%t: owner and wire disagree about notes.Note.tags", isolated)
				}
			}
		})
	}
}

func TestWireInputFieldRolesAndPresence(t *testing.T) {
	f := parseStreamEnumSource(t, "origin/shop/main.luxo", `enum Status { Open Closed }
model Owner @noTime { id: Int @id }
model Entry @noTime {
 id: Int @id @auto
 title: String
 archivedAt: DateTime?
 state: Status
 ownerId: Int
 owner: Owner @by(ownerId -> id)
}
type Options { id: Int user: Owner note: String? size: Int = 9 }`)
	plan, err := CompileWire([]*ast.File{f})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		object  *wire.Object
		field   string
		role    wire.Role
		missing wire.Missing
	}{
		{plan.Catalog.Models["Entry"], "id", wire.Key, wire.Missing{Policy: wire.Unloaded}},
		{plan.Catalog.Models["Entry"], "title", wire.Column, wire.Missing{}},
		{plan.Catalog.Models["Entry"], "state", wire.Column, wire.Missing{}},
		{plan.Catalog.Models["Entry"], "archivedAt", wire.Column, wire.Missing{Policy: wire.Unloaded}},
		{plan.Catalog.Models["Entry"], "owner", wire.Relation, wire.Missing{Policy: wire.Unloaded}},
		{plan.Catalog.Types["Options"], "id", wire.Column, wire.Missing{}},
		{plan.Catalog.Types["Options"], "user", wire.Column, wire.Missing{}},
		{plan.Catalog.Types["Options"], "note", wire.Column, wire.Missing{}},
		{plan.Catalog.Types["Options"], "size", wire.Column, wire.Missing{Default: "9"}},
	} {
		field, ok := item.object.Fields[item.field]
		if !ok || field.Role() != item.role || field.Missing() != item.missing {
			t.Errorf("field %q present=%v role=%v missing=%v, want %v %v", item.field, ok, field.Role(), field.Missing(), item.role, item.missing)
		}
	}
}

func TestWireServiceNamedOrigin(t *testing.T) {
	for _, root := range []string{"origin/", "/workspace/demo/origin/"} {
		for _, isolated := range []bool{false, true} {
			owner := parseStreamEnumSource(t, root+"reviews/model.luxo", `model Note @noTime { id: Int @id }`)
			link := parseStreamEnumSource(t, root+"origin/reviews.luxo", `model Tag @noTime { id: Int @id noteId: Int }
extend Note { tags: [Tag] @by(id -> noteId) }`)
			input := semantic.AnalyzeWithOptions([]*ast.File{link, owner}, semantic.Options{ModuleIsolation: isolated})
			if len(input.Errors) > 0 || input.Types["Note"].LookupField("tags") != nil {
				t.Errorf("%s, isolated=%t: cross-service extension must remain a projection: %v", root, isolated, input.Errors)
				continue
			}
			plan, err := CompileWire(input.Files)
			if err != nil {
				t.Fatal(err)
			}
			tags := plan.Catalog.Models["Note"].Fields["tags"]
			if tags.Source() != "origin" || tags.Role() != wire.Relation || tags.Missing().Policy != wire.Unloaded {
				t.Errorf("projection source=%q role=%v missing=%v", tags.Source(), tags.Role(), tags.Missing())
			}
		}
		owner := parseStreamEnumSource(t, root+"reviews/model.luxo", `model Note @noTime { id: Int @id @hidden }`)
		link := parseStreamEnumSource(t, root+"origin/reviews.luxo", `model Tag @noTime { id: Int @id noteId: Int }
extend Note { tags: [Tag] @by(id -> noteId) }`)
		result := semantic.AnalyzeModules([]*ast.File{owner, link})
		if len(result.Errors) != 1 || !strings.Contains(result.Errors[0].Message, "federation primary key") {
			t.Errorf("%s: hidden key must stay unavailable to projections: %v", root, result.Errors)
		}
	}
}

func TestLocalExtensionRelationMatchesRegisteredSchema(t *testing.T) {
	owner := parseStreamEnumSource(t, "origin/catalog/models.luxo", `
model Base @noTime { key: Int @id @hidden }
model Note : Base @noTime { id: String }
model Tag @noTime { id: Int @id noteKey: Int }`)
	extension := parseStreamEnumSource(t, "origin/catalog/tags.luxo", `
extend Note { key: Int @id id: String tags: [Tag] privateTags: [Tag] @hidden }`)
	result := semantic.AnalyzeModules([]*ast.File{extension, owner})
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	plan, err := CompileWire(result.Files)
	if err != nil {
		t.Fatal(err)
	}
	lf := lockfile.New()
	if err := lf.Update(plan.Catalog); err != nil {
		t.Fatal(err)
	}
	checkLocalExtensionLock(t, lf, plan)
	g, err := plan.NewGenerator(lf.IDs(), DriverPG, "example.test/catalog")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := g.BuildSchema(result, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := doc.Models["Note"]
	f := m.FieldByName("tags")
	if f == nil || f.ID != lf.Models["Note"].Fields["tags"].ID || f.Module != "" || f.ForeignKey != "" || f.LocalKey != "key" || f.RemoteKey != "noteKey" || f.RelationKind != schema.RelationHasMany || m.HasExtendFields() {
		t.Errorf("local extension not owned by Note: %+v", f)
	}
	if m.FieldByName("key") != nil || m.FieldByName("privateTags") != nil {
		t.Fatalf("projection exposed a private key or relation: %+v", m)
	}
	generated, err := g.Generate(result, "luxo", nil)
	if err != nil {
		t.Fatal(err)
	}
	registration := string(generated.Files["schema.gen.go"])
	if !strings.Contains(registration, `Name: "tags"`) || strings.Contains(registration, `Name: "privateTags"`) || strings.Contains(registration, "svc:resolve:") {
		t.Errorf("local registration differs from public schema:\n%s", registration)
	}
}

func checkLocalExtensionLock(t *testing.T, lf *lockfile.LockFile, plan *WirePlan) {
	t.Helper()
	fields := lf.Models["Note"].Fields
	if len(fields) != 4 || fields["key"].Access() != wire.Hidden || fields["key"].Role() != wire.Key {
		t.Fatalf("projection replaced the key: %+v", fields)
	}
	key := fields["tags"]
	if key.Source() != "" || key.Role() != wire.Relation || fields["privateTags"].Access() != wire.Hidden {
		t.Errorf("local relation received foreign ownership or lost visibility: %+v", key.Options())
	}
	options := key.Options()
	options.Source = "catalog"
	key.FieldOptions = &options
	lf.Models["Note"].Fields["tags"] = key
	changes := lf.BreakingChanges(plan.Catalog)
	if len(changes) != 1 || changes[0].Path != "model Note.tags" || !strings.Contains(changes[0].Before, "from catalog") || strings.Contains(changes[0].After, "from") {
		t.Fatalf("old extension source must be reported before updating the lock: %+v", changes)
	}
	if err := lf.Update(plan.Catalog); err != nil {
		t.Fatal(err)
	}
	if updated := lf.Models["Note"].Fields["tags"]; updated.ID != key.ID || updated.Source() != "" {
		t.Fatalf("changing ownership lost the assigned field ID: %+v", updated)
	}
}

func TestLocalExtensionCannotBypassOwnershipInGenerator(t *testing.T) {
	for _, tc := range []struct{ projection, want string }{
		{"note: String", "owning model"},
		{"id: Int @serial", "owning model"},
		{"id: String", "conflicting wire field"},
		{"id: Int @by(id -> id)", "cannot change"},
		{"id: Int @via(links.item)", "@via is allowed only on a model"},
	} {
		file := parseStreamEnumSource(t, "origin/catalog/notes.luxo", "model Note @noTime { id: Int @id }")
		input := semantic.AnalyzeModules([]*ast.File{file})
		if len(input.Errors) > 0 {
			t.Fatal(input.Errors)
		}
		file.Extends = parseStreamEnumSource(t, file.Name, "extend Note { "+tc.projection+" }").Extends
		if _, err := CompileWire(input.Files); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("wire plan accepted %s: %v", tc.projection, err)
		}
		g := generatorWithModelFieldIDs(map[string]map[string]int{"Note": {"id": 1, "note": 2}})
		if _, err := g.BuildSchema(input, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("schema accepted %s: %v", tc.projection, err)
		}
		if _, err := g.Generate(input, "luxo", nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("generator accepted %s: %v", tc.projection, err)
		}
	}
}

func BenchmarkExtensionContracts(b *testing.B) {
	benchmarkExtensionContracts(b, semantic.AnalyzeModules)
}

func BenchmarkStandaloneExtensionContracts(b *testing.B) {
	benchmarkExtensionContracts(b, semantic.Analyze)
}

func benchmarkExtensionContracts(b *testing.B, analyze func([]*ast.File) *semantic.Result) {
	for _, owner := range []string{"catalog", "reviews"} {
		for _, count := range []int{1, 128} {
			var models, relations strings.Builder
			for i := 0; i < count; i++ {
				id := strconv.Itoa(i)
				models.WriteString("model Product" + id + " @noTime { sku: String @id id: String }\n")
				relations.WriteString("model Review" + id + " @noTime { id: Int @id productSku: String }\n")
				relations.WriteString("extend Product" + id + " { reviews: [Review" + id + "] @by(sku -> productSku) }\n")
			}
			files := []*ast.File{
				parseStreamEnumSource(b, "origin/catalog/model.luxo", models.String()),
				parseStreamEnumSource(b, "origin/"+owner+"/reviews.luxo", relations.String()),
			}
			b.Run(owner+"/"+strconv.Itoa(count), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					result := analyze(files)
					if len(result.Errors) != 0 {
						b.Fatal(result.Errors)
					}
					plan, err := CompileWire(result.Files)
					if err != nil || len(plan.Catalog.Models) != 2*count ||
						plan.Catalog.Models["Product0"].Fields["reviews"].Type != "[Review0]" {
						b.Fatal("incomplete extension contract", err)
					}
				}
			})
		}
	}
}

func BenchmarkInheritedExtensionContracts(b *testing.B) {
	for _, count := range []int{1, 128} {
		var children strings.Builder
		for i := range count {
			name := "Book" + strconv.Itoa(i)
			children.WriteString("model " + name + " : Product @noTime { title: String }\n")
			children.WriteString("extend " + name + " { reviews: [Review] @by(sku -> productSku) }\n")
		}
		files := []*ast.File{
			parseStreamEnumSource(b, "origin/catalog/books.luxo", children.String()),
			parseStreamEnumSource(b, "origin/catalog/products.luxo", `model Product @noTime { sku: String @id }
model Review @noTime { id: Int @id productSku: String }
extend Product { reviews: [Review] @by(sku -> productSku) }`),
		}
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				result := semantic.AnalyzeModules(files)
				if len(result.Errors) != 0 {
					b.Fatal(result.Errors)
				}
				plan, err := CompileWire(result.Files)
				if err != nil || len(plan.Catalog.Models) != count+2 || plan.Catalog.Models["Book0"].Fields["reviews"].Type != "[Review]" {
					b.Fatal("missing inherited extension", err)
				}
			}
		})
	}
}

func TestWirePlanForScalarServices(t *testing.T) {
	files := []*ast.File{
		parseStreamEnumSource(t, "origin/counter/read.luxo", "api readCount(): Int { return 1 }"),
		parseStreamEnumSource(t, "origin/report/read.luxo", "api readName(): String { return \"news\" }"),
	}
	plan, err := CompileWire(files)
	if err != nil {
		t.Fatal(err)
	}
	if plan.events != nil || len(plan.routes(files)) != 2 || plan.moduleRoutes("counter")[0].name != "readCount" || plan.moduleRoutes("report")[0].name != "readName" {
		t.Fatal("scalar-only services retained object indexes or lost a route")
	}
	generator, err := plan.NewGenerator(StableIDs{APIs: map[string]int{"readCount": 1, "readName": 2}}, DriverPG, "example.com/project")
	if err != nil {
		t.Fatal(err)
	}
	owners, fields := generator.schemaModelOwnership(buildResult(files...))
	if owners != nil || fields != nil || generator.events.ModulePath != "example.com/project/service" {
		t.Fatal("scalar service needs only a module path")
	}
}

func TestWirePlanKeepsValueOnlyAndEmptyProjects(t *testing.T) {
	file := parseStreamEnumSource(t, "origin/state/events.luxo", `enum State { NEW OLD }
event Changed(state: State = State.NEW)`)
	plan, err := CompileWire([]*ast.File{file})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Catalog.Models) != 0 || plan.Catalog.Models == nil || plan.events.ModelModule != nil ||
		len(plan.Catalog.Events) != 1 || plan.events.Events["Changed"] == nil ||
		plan.events.EnumModule["State"] != "state" || plan.events.Enums["State"] == nil {
		t.Fatal("value-only project lost its declarations or allocated a model index")
	}
	empty, err := CompileWire(nil)
	if err != nil {
		t.Fatal(err)
	}
	if empty.Catalog.Models == nil || empty.Catalog.APIs == nil || empty.Catalog.Enums != nil || empty.Catalog.Events != nil ||
		empty.events != nil {
		t.Fatal("empty wire plan changed catalogue presence or retained unused indexes")
	}
	standalone := BuildEventContext(nil, "")
	if standalone.ModelModule == nil || standalone.EventModule == nil || standalone.Events == nil || standalone.Enums == nil {
		t.Fatal("standalone context maps must remain writable")
	}
}

func TestWirePlanChecksTheExactSetOfGeneratedMethods(t *testing.T) {
	input := semantic.AnalyzeModules([]*ast.File{
		parseStreamEnumSource(t, "origin/billing/main.luxo", `extend Item { id: Int }
api receipt(): String {return "ok"}`),
		parseStreamEnumSource(t, "origin/shop/main.luxo", `model Item @noTime @crud { id: Int @id title: String = "test" }
fn wholesale(units: Int): Int @service {return units}`),
	})
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	plan, err := CompileWire(input.Files)
	if err != nil {
		t.Fatal(err)
	}
	lf := lockfile.New()
	if err := lf.Update(plan.Catalog); err != nil {
		t.Fatal(err)
	}
	ids := lf.IDs()
	if _, err := plan.NewGenerator(ids, DBDriver("none"), ""); err == nil {
		t.Fatal("accepted invalid driver")
	}
	gen, err := plan.NewGenerator(ids, DriverPG, "example.com/cart")
	if err != nil {
		t.Fatal(err)
	}
	modules := make(map[string]*GenerateResult)
	for _, f := range input.Files {
		partial := *input
		partial.Files = []*ast.File{f}
		out, err := gen.Generate(&partial, "luxo", nil)
		if err != nil {
			t.Fatal(err)
		}
		modules[moduleNameFromFile(f.Name)] = out
	}
	if err := plan.CheckModules(modules, ids); err != nil {
		t.Fatal(err)
	}
	if len(plan.routes(nil)) != 0 || len(plan.routes(append(input.Files, input.Files...))) != len(ids.APIs) {
		t.Fatal("lost or duplicated a route")
	}
	opts := EntryBackends{}.WithRPCModules(modules)
	if _, err := GenerateGatewayEntryChecked(input, "example.com/cart", opts); err != nil {
		t.Fatal(err)
	}
	delete(modules["shop"].rpcMethods, "svc:wholesale")
	if err := plan.CheckModules(modules, ids); err == nil {
		t.Fatal("missing internal method accepted")
	}
	billing := modules["billing"].rpcMethods
	billing["receipt"] = compiledRPCMethod{module: "billing", id: ids.APIs["receipt"], name: "wrong"}
	if err := plan.CheckModules(modules, ids); err == nil {
		t.Fatal("incorrect registration accepted")
	}
	delete(modules, "shop")
	opts = EntryBackends{}.WithRPCModules(modules)
	if _, err := GenerateGatewayEntryChecked(input, "example.com/cart", opts); err == nil {
		t.Fatal("gateway did not require the build for shop")
	}
	if _, err := GenerateModuleEntryFilesChecked(input, "example.com/cart", opts); err == nil {
		t.Fatal("partial set did not stop module generation")
	}
}

func TestWirePlanRejectsMismatchedEmittedMethod(t *testing.T) {
	plan, err := CompileWire([]*ast.File{{Name: "shop.luxo", APIs: []*ast.ApiDecl{{Name: "price"}}}})
	if err != nil {
		t.Fatal(err)
	}
	ids := StableIDs{APIs: map[string]int{"price": 1}}
	module := func(m compiledRPCMethod) map[string]*GenerateResult {
		return map[string]*GenerateResult{"shop": {rpcMethods: map[string]compiledRPCMethod{"price": m}}}
	}
	for _, count := range []uint32{0, 1, 2} {
		entry := compiledRPCMethod{id: 1, name: "price", module: "shop", handlers: count}
		if err := plan.CheckModules(module(entry), ids); (err == nil) != (count == 1) {
			t.Fatalf("handler registrations %d: %v", count, err)
		}
	}
	for _, bad := range []compiledRPCMethod{{id: 1, name: "wrong", module: "shop"}, {id: 2, name: "price", module: "shop"}, {id: 1, name: "price", module: "other"}} {
		if err := plan.CheckModules(module(bad), ids); err == nil {
			t.Error("accepted mismatched method", bad)
		}
	}
	if err := plan.CheckModules(map[string]*GenerateResult{"shop": nil}, ids); err == nil {
		t.Fatal("accepted a missing build")
	}
}

func TestWireEntriesDistinguishMissingBuildsFromSchemaExports(t *testing.T) {
	result := semantic.AnalyzeModules([]*ast.File{
		parseStreamEnumSource(t, "origin/shop/main.luxo", "api total(): Int {return 1}"),
		parseStreamEnumSource(t, "origin/tax/main.luxo", "api rate(): Int {return 2}"),
	})
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	const project = "example.com/shop"
	// Library callers without module builds can export registered schemas.
	gateway, err := GenerateGatewayEntryChecked(result, project)
	if err != nil || !bytes.Contains(gateway, []byte(`rpc.PrepareGateway(os.Args, os.Stdout, ".env", "", map[string]string{`)) {
		t.Fatalf("unbound gateway export: %v\n%s", err, gateway)
	}
	missing := EntryBackends{}.WithRPCModules(map[string]*GenerateResult{"shop": nil})
	entries, err := GenerateModuleEntryFilesChecked(result, project, missing)
	if err == nil || !strings.Contains(err.Error(), "missing compiled RPC declarations") || entries != nil {
		t.Fatalf("missing service build: %v", err)
	}
}

func TestWireValueAndMetadata(t *testing.T) {
	decl := func(name, typ string, kind token.Type, text string) *ast.FieldDecl {
		return &ast.FieldDecl{Name: name, Type: &ast.TypeRef{Name: typ}, Default: &ast.Literal{Kind: kind, Value: text}}
	}
	fs := []*ast.FieldDecl{
		decl("item", "String", token.String, "a\nb"),
		decl("checked", "Boolean", token.False, "false"),
		decl("ratio", "Float", token.Float, "-0.0"),
		decl("json", "JSON", token.Null, "null"),
		decl("delay", "Duration", token.Duration, "1m"),
	}
	f := &ast.File{Name: "shop.luxo", Types: []*ast.TypeDecl{{Name: "Cart", Fields: fs}}}
	plan, err := CompileWire([]*ast.File{f})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"item": `"a\nb"`, "checked": "false", "ratio": "-0", "json": "null", "delay": "60000000000"} {
		if got := plan.Catalog.Types["Cart"].Fields[name].Missing().Default; got != want {
			t.Error(name, got, want)
		}
	}
	for _, dir := range []string{"hidden", "internal", "visible"} {
		fs = append(fs, &ast.FieldDecl{Name: dir, Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: dir}}})
	}
	fs = append(fs, &ast.FieldDecl{Name: "computed", Type: &ast.TypeRef{Name: "Int"}, Computed: &ast.ComputedField{}}, &ast.FieldDecl{Name: "notTyped"})
	f.Types[0].Fields = fs
	plan, err = CompileWire([]*ast.File{f})
	if err != nil {
		t.Fatal(err)
	}
	fields := plan.Catalog.Types["Cart"].Fields
	if len(fields) != 9 || fields["hidden"].Access() != wire.Hidden || fields["visible"].Access() != wire.Conditional || fields["internal"].Access() != wire.Internal || fields["computed"].Role() != wire.Computed {
		t.Fatal(fields)
	}
}

func TestWireMissingFollowsCreateAndUpdateHandlers(t *testing.T) {
	id := &ast.FieldDecl{Name: "id", Type: &ast.TypeRef{Name: "Int"}, Directives: []*ast.Directive{{Name: "id"}}}
	count := &ast.FieldDecl{Name: "count", Type: &ast.TypeRef{Name: "Int"}, Default: &ast.Literal{Kind: token.Int, Value: "9"}}
	note := &ast.FieldDecl{Name: "note", Type: &ast.TypeRef{Name: "String", Nullable: true}}
	prepared := &ast.FieldDecl{Name: "prepared", Type: &ast.TypeRef{Name: "String"}, Default: &ast.Literal{Kind: token.String, Value: "test"}, Directives: []*ast.Directive{{Name: "beforeSave"}}}
	item := &ast.ModelDecl{Name: "Item", Fields: []*ast.FieldDecl{id, count, note, prepared}}
	for _, op := range []string{"create", "update"} {
		info := buildCrudAPIInfo(item, op, "shop", nil)
		m, err := info.wireMethod()
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"count", "note", "prepared"} {
			f, ok := m.Params[name]
			want := wire.Missing{Policy: wire.Database}
			if op == "update" {
				want = wire.Missing{Policy: wire.Preserve}
			} else if name == "prepared" {
				want = wire.Missing{Default: `"test"`}
			}
			if !ok || f.Missing() != want || !info.optionalParams[name] {
				t.Errorf("%s %s: got %#v want %#v", op, name, f, want)
			}
		}
		if op == "update" && (m.Params["id"].Type != "Int" || m.Params["id"].Missing().Optional()) {
			t.Fatal("lost required update key")
		}
	}
}

func TestWireStreamDispatchChangesTheLock(t *testing.T) {
	for _, tc := range []struct {
		stream, native bool
		want           string
	}{{false, true, "unary"}, {true, false, "stream"}, {true, true, "nativeStream"}} {
		api := schemaAPIInfo{name: "watch", stream: tc.stream}
		if tc.native {
			api.directives = []*ast.Directive{{Name: "native"}}
		}
		m, err := api.wireMethod()
		if err != nil || m.Mode != tc.want {
			t.Fatal(tc, m, err)
		}
	}
}

func TestWirePlanRejectsDuplicateDeclarations(t *testing.T) {
	enum := &ast.EnumDecl{Name: "Color", Values: []string{"RED"}}
	typ := &ast.TypeDecl{Name: "Record"}
	event := &ast.EventDecl{Name: "Changed"}
	v := &ast.SealedVariant{Name: "Empty"}
	sealed := &ast.SealedDecl{Name: "Result", Variants: []*ast.SealedVariant{v}}
	p := &ast.ParamDecl{Name: "arg", Type: &ast.TypeRef{Name: "Int"}}
	for name, file := range map[string]*ast.File{
		"enums":           {Enums: []*ast.EnumDecl{enum, enum}},
		"types":           {Types: []*ast.TypeDecl{typ, typ}},
		"events":          {Events: []*ast.EventDecl{event, event}},
		"sealed":          {Sealeds: []*ast.SealedDecl{sealed, sealed}},
		"tag":             {Sealeds: []*ast.SealedDecl{{Name: "Result", Variants: []*ast.SealedVariant{v, v}}}},
		"event payload":   {Events: []*ast.EventDecl{{Name: "Event", Params: []*ast.ParamDecl{p, p}}}},
		"variant payload": {Sealeds: []*ast.SealedDecl{{Name: "Result", Variants: []*ast.SealedVariant{{Name: "Filled", Fields: []*ast.ParamDecl{p, p}}}}}},
		"models":          {Models: []*ast.ModelDecl{{Name: "M"}, {Name: "M"}}},
		"methods":         {APIs: []*ast.ApiDecl{{Name: "f"}, {Name: "f"}}},
		"params":          {APIs: []*ast.ApiDecl{{Name: "f", Params: []*ast.ParamDecl{p, p}}}},
	} {
		file.Name = "origin/shop.luxo"
		if _, err := CompileWire([]*ast.File{file}); err == nil {
			t.Error("accepted duplicate", name)
		}
	}
}

func projectedRelationInput(t *testing.T) *semantic.Result {
	t.Helper()
	input := semantic.AnalyzeModules([]*ast.File{
		parseStreamEnumSource(t, "origin/aowner/data.luxo", `
model Account @noTime {
  id: Int @id
  external: String
  secret: String @hidden
  internalNote: String @internal
  nickname: String? @visible(my.id == 1)
  memberships: [Membership] @by(external -> account)
  teams: [Team] @via(memberships.team)
}
model Membership @noTime { id: Int @id account: String teamId: Int team: Team }
model Team @noTime { id: Int @id }
`),
		parseStreamEnumSource(t, "origin/zreader/data.luxo", `
extend Account { memberships: [Membership] secret: String internalNote: String nickname: String? }
extend Membership { id: Int }
api ping(): Int { return 1 }
`),
		parseStreamEnumSource(t, "origin/yteams/data.luxo", `
extend Account { teams: [Team] }
extend Team { id: Int }
api pong(): Int { return 2 }
`),
	})
	if len(input.Errors) != 0 {
		t.Fatal(input.Errors)
	}
	return input
}

func TestProjectedRelationsMatchOwnerInAnyRegistrationOrder(t *testing.T) {
	input := projectedRelationInput(t)
	plan, err := CompileWire(input.Files)
	if err != nil {
		t.Fatal(err)
	}
	lf := lockfile.New()
	if err := lf.Update(plan.Catalog); err != nil {
		t.Fatal(err)
	}
	gen, err := plan.NewGenerator(lf.IDs(), DriverPG, "example.com/cart")
	if err != nil {
		t.Fatal(err)
	}
	exported, err := gen.BuildSchemaJSON(input, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := &GenerateResult{Files: make(map[string][]byte)}
	for _, f := range input.Files {
		part := *input
		part.Files = []*ast.File{f}
		module, err := gen.Generate(&part, "generated", nil)
		if err != nil {
			t.Fatal(err)
		}
		name := moduleNameFromFile(f.Name)
		if name == "zreader" {
			projection, err := gen.BuildSchema(&part, nil)
			if err != nil {
				t.Fatal(err)
			}
			model := projection.Models["Account"]
			if model.FieldByName("secret") != nil || model.FieldByName("internalNote") != nil || model.FieldByName("nickname") == nil {
				t.Errorf("incorrect partial export: %+v", model.Fields)
			}
		}
		// Put the generated registrations in one test package.
		out.Files[name+".go"] = bytes.Replace(module.Files["schema.gen.go"],
			[]byte("func RegisterSchema("), []byte("func "+name+"("), 1)
	}
	runGeneratedCompilation(t, out, projectedRelationChecks+"\nconst exportedSchema = "+strconv.Quote(string(exported)))
}

const projectedRelationChecks = `package generated

import (
	"encoding/json"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/schema"
)

func checkAccount(t *testing.T, s *schema.Schema) {
	t.Helper()
	if err := s.Prepare(); err != nil { t.Fatal(err) }
	m := s.Models["Account"]
	if m == nil { t.Fatal("missing account") }
	f := m.FieldByName("memberships")
	if f == nil || f.LocalKey != "external" || f.RemoteKey != "account" { t.Fatalf("membership keys: %+v", f) }
	if m.ViaPaths["teams"] != (schema.ViaPath{Collection:"memberships", Member:"team"}) { t.Fatalf("teams path: %+v", m.ViaPaths) }
	if m.FieldByName("secret") != nil || m.FieldByName("internalNote") != nil || m.FieldByName("nickname") == nil { t.Fatal("incorrect projection visibility") }
}

func TestAccount(t *testing.T) {
	var exported schema.Schema
	if err := json.Unmarshal([]byte(exportedSchema), &exported); err != nil { t.Fatal(err) }
	checkAccount(t, &exported)
	for name, order := range map[string][]func(*schema.Schema) error{
		"owner-first": {aowner, zreader, yteams},
		"reader-first": {zreader, yteams, aowner},
		"owner-middle": {yteams, aowner, zreader},
		"teams-owner-last": {yteams, zreader, aowner},
		"teams-owner-middle": {zreader, aowner, yteams},
		"teams-owner-first": {aowner, yteams, zreader},
	} {
		t.Run(name, func(t *testing.T) {
			s := schema.New()
			for _, register := range order {
				if err := register(s); err != nil { t.Fatal(err) }
			}
			checkAccount(t, s)
		})
	}
}
`
