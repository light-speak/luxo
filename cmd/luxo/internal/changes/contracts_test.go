package changes

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
)

const publicModelFixture = `enum State { Live Draft }
type Profile { city: String }
sealed Marker { Point(x: Int) Line(length: Int) }
model Product @noTime {
  id: Int @id
  price: Int?
  tags: [String]
  hidden: String @hidden
  internal: String @internal
  conditional: String? @visible(true)
  state: State
  stocks: [PrivateStock] @by(id -> productId)
  val stockCount: Int get @count(stocks)
}
model PrivateStock @noTime { id: Int productId: Int quantity: Int @internal }
model History @soft { id: Int @id }
model SerialStock @noTime { serialNumber: Int @serial id: Int @auto }
model HiddenPrimary @noTime { secretKey: Int @id @hidden label: String }
api getProduct(id: Int): Product { return Product.find(id: id) }`

func TestCompareValidatesPublicModelFields(t *testing.T) {
	project := compiledProject(t, publicModelFixture)
	for _, test := range []struct {
		name, member, side string
		mutate             func(*schema.Schema)
	}{
		{"missing field", "Product.price", "target", func(doc *schema.Schema) {
			model := doc.Models["Product"]
			model.Fields = slices.DeleteFunc(model.Fields, func(field schema.Field) bool { return field.Name == "price" })
		}},
		{"extra field", "Product.removed", "baseline", func(doc *schema.Schema) {
			doc.Models["Product"].Fields = append(doc.Models["Product"].Fields, schema.Field{ID: 997, Name: "removed", Type: schema.FieldInt, TypeName: "Int"})
		}},
		{"wrong field ID", "Product.price", "target", func(doc *schema.Schema) { doc.Models["Product"].FieldByName("price").ID = 997 }},
		{"wrong field type", "Product.price", "target", func(doc *schema.Schema) { doc.Models["Product"].FieldByName("price").TypeName = "String" }},
		{"wrong field kind", "Product.price", "target", func(doc *schema.Schema) { doc.Models["Product"].FieldByName("price").Type = schema.FieldString }},
		{"wrong nullability", "Product.price", "target", func(doc *schema.Schema) { doc.Models["Product"].FieldByName("price").Nullable = false }},
		{"nullability smuggled into type name", "Product.price", "target", func(doc *schema.Schema) {
			field := doc.Models["Product"].FieldByName("price")
			field.TypeName, field.Type, field.Nullable = "Int?", schema.FieldModel, false
		}},
		{"wrong computed role", "Product.stockCount", "target", func(doc *schema.Schema) { doc.Models["Product"].FieldByName("stockCount").Computed = false }},
		{"wrong conditional access", "Product.conditional", "target", func(doc *schema.Schema) { doc.Models["Product"].FieldByName("conditional").Directives = nil }},
		{"wrong omission flag", "Product.price", "target", func(doc *schema.Schema) { doc.Models["Product"].FieldByName("price").HasDefault = false }},

		{"missing explicit primary key", "Product", "target", func(doc *schema.Schema) { doc.Models["Product"].FieldByName("id").PrimaryKey = false }},
		{"missing locked key without directives", "Product", "target", func(doc *schema.Schema) {
			key := doc.Models["Product"].FieldByName("id")
			key.Directives = nil
			key.PrimaryKey = false
		}},
		{"multiple primary key flags", "Product", "target", func(doc *schema.Schema) { doc.Models["Product"].FieldByName("price").PrimaryKey = true }},
		{"multiple primary key candidates", "SerialStock", "target", func(doc *schema.Schema) {
			doc.Models["SerialStock"].FieldByName("id").PrimaryKey = true
		}},
		{"serial marked on a non-generated key", "Product.id", "baseline", func(doc *schema.Schema) {
			key := doc.Models["Product"].FieldByName("id")
			key.Directives = append(key.Directives, "serial")
		}},
		{"serial primary key replaced by conventional id", "SerialStock.serialNumber", "target", func(doc *schema.Schema) {
			model := doc.Models["SerialStock"]
			model.FieldByName("serialNumber").PrimaryKey = false
			model.FieldByName("id").PrimaryKey = true
		}},
		{"id directive contradicts lock", "SerialStock.serialNumber", "baseline", func(doc *schema.Schema) {
			field := doc.Models["SerialStock"].FieldByName("serialNumber")
			field.Directives = append(field.Directives, "id")
		}},
		{"missing local relation key", "Product.stocks", "target", func(doc *schema.Schema) { doc.Models["Product"].FieldByName("stocks").LocalKey = "" }},
		{"plain field with remote service", "Product.price", "baseline", func(doc *schema.Schema) {
			doc.Models["Product"].FieldByName("price").TargetModule = "warehouse"
		}},
		{"plain field with join keys", "Product.price", "target", func(doc *schema.Schema) {
			doc.Models["Product"].FieldByName("price").LocalKey = "id"
		}},
		{"wrong cardinality", "Product.tags", "target", func(doc *schema.Schema) { doc.Models["Product"].FieldByName("tags").IsList = false }},
		{"hidden field exposed", "Product.hidden", "target", func(doc *schema.Schema) {
			doc.Models["Product"].Fields = append(doc.Models["Product"].Fields, schema.Field{ID: 997, Name: "hidden", Type: schema.FieldString, TypeName: "String"})
		}},
		{"internal field exposed on an unused model", "PrivateStock.quantity", "target", func(doc *schema.Schema) {
			doc.Models["PrivateStock"].Fields = append(doc.Models["PrivateStock"].Fields, schema.Field{ID: 997, Name: "quantity", Type: schema.FieldInt, TypeName: "Int"})
		}},
		{"missing model", "Product", "target", func(doc *schema.Schema) { delete(doc.Models, "Product") }},
		{"extra model", "Retired", "target", func(doc *schema.Schema) { doc.Models["Retired"] = &schema.Model{Name: "Retired", Module: "shop"} }},
	} {
		t.Run(test.name, func(t *testing.T) {
			altered := compiledProject(t, publicModelFixture)
			editPublicModelSchema(t, altered, test.mutate)
			baseline, target := project, altered
			if test.side == "baseline" {
				baseline, target = target, baseline
			}
			report, err := Compare(t.Context(), Input{Directory: baseline}, Input{Directory: target})
			if err == nil || !strings.Contains(err.Error(), "read "+test.side) ||
				!strings.Contains(err.Error(), schemaPath) || !strings.Contains(err.Error(), test.member) || report.FormatVersion != 0 {
				t.Fatalf("bad Schema yielded a report: %+v / %v", report, err)
			}
		})
	}
}

func TestCompareReportsPublicModelPrimaryKeyChanges(t *testing.T) {
	const oldSource = `model Job @noTime { id: Int @auto jobKey: Int @serial privateKey: Int @auto @hidden }`
	baseLock := lockfile.New()
	base := compiledProjectWithLock(t, oldSource, baseLock)
	oldLock, err := os.ReadFile(filepath.Join(base, lockPath))
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []struct{ name, source, want string }{
		{"move to visible field", `model Job @noTime { id: Int @serial jobKey: Int @auto privateKey: Int @auto @hidden }`, "id"},
		{"move to hidden field", `model Job @noTime { id: Int @auto jobKey: Int @auto privateKey: Int @serial @hidden }`, "无"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			targetLock := *baseLock
			target := compiledProjectWithLock(t, scenario.source, &targetLock)
			newLock, err := os.ReadFile(filepath.Join(target, lockPath))
			if err != nil || !bytes.Equal(oldLock, newLock) {
				t.Fatalf("changing the serial primary key should preserve the wire lock: %v", err)
			}
			change := reportChange(t, compareFixtures(t, base, target), "sdk-contract")
			if len(change.Details) != 1 || change.Details[0].Subject != "模型 Job · 公开主键" ||
				change.Details[0].Before != "jobKey" || change.Details[0].After != scenario.want {
				t.Fatalf("public primary key details: %+v", change.Details)
			}
		})
	}
}

func TestCompareRequiresEmptyDeclarationArrays(t *testing.T) {
	const source = publicTypeFixture + `sealed Uninhabited {}
model InternalRow @noTime { id: Int @id @hidden secret: String @internal }`
	dir := compiledProject(t, source)
	raw, err := os.ReadFile(filepath.Join(dir, schemaPath))
	if err != nil {
		t.Fatal(err)
	}
	if report := compareFixtures(t, dir, dir); len(report.Changes) != 0 {
		t.Fatal("generated empty arrays did not compare equal")
	}
	for _, decl := range []struct{ name, member string }{
		{"InternalRow", "fields"}, {"Empty", "fields"}, {"Pending", "fields"}, {"Uninhabited", "variants"},
	} {
		name, member := decl.name, `,"`+decl.member+`":`
		t.Run(name, func(t *testing.T) {
			prefix, rest, ok := strings.Cut(string(raw), `"name":"`+name+`"`)
			before, after, found := strings.Cut(rest, member+"[]")
			if !ok || !found || strings.Contains(before, "}") {
				t.Fatalf("missing generated empty array for %s", name)
			}
			for _, value := range []string{"", member + "null"} {
				body := prefix + `"name":"` + name + `"` + before + value + after
				writeArtifact(t, dir, schemaPath, body)
				report, err := Compare(t.Context(), Input{Directory: dir}, Input{Directory: dir})
				if err == nil || !strings.Contains(err.Error(), name) || report.FormatVersion != 0 {
					t.Errorf("%s with %q returned format %d: %v", name, value, report.FormatVersion, err)
				}
			}
		})
	}
}

func TestCompareAcceptsExplicitPrimaryKeyWithSerialAndMissingDirectives(t *testing.T) {
	const source = `model Job @noTime { id: Int @auto jobKey: Int @id @serial }`
	base, target := compiledProject(t, source), compiledProject(t, source)
	editPublicModelSchema(t, target, func(doc *schema.Schema) {
		doc.Models["Job"].FieldByName("jobKey").Directives = nil
	})
	if report := compareFixtures(t, base, target); len(report.Changes) != 0 {
		t.Fatalf("omitting optional directives changed the report: %+v", report.Changes)
	}
}

func TestCompareAcceptsReorderedPublicModelSchema(t *testing.T) {
	base, target := compiledProject(t, publicModelFixture), compiledProject(t, publicModelFixture)
	editPublicModelSchema(t, target, func(doc *schema.Schema) {
		for _, model := range doc.Models {
			slices.Reverse(model.Fields)
		}
	})
	if report := compareFixtures(t, base, target); len(report.Changes) != 0 {
		t.Fatalf("field order or JSON formatting changed the comparison: %+v", report)
	}
}

func TestPublicModelFieldKindUsesNumberedDeclarations(t *testing.T) {
	project := compiledProject(t, publicModelFixture)
	locked, err := lockfile.LoadExisting(filepath.Join(project, lockPath))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]schema.FieldType{
		"Int": schema.FieldInt, "State": schema.FieldEnum, "Marker": schema.FieldSealed, "Profile": schema.FieldModel,
	} {
		if got := publicModelFieldKind(locked, name); got != want {
			t.Errorf("public field kind for %s = %v, want %v", name, got, want)
		}
	}
}

func TestCompareAcceptsRetiredModelNumbering(t *testing.T) {
	const next = `api quantity(): Int { return 1 }`
	base := compiledProject(t, `model Retired @noTime { id: Int @id }`+"\n"+next)
	working, err := lockfile.LoadExisting(filepath.Join(base, lockPath))
	if err != nil {
		t.Fatal(err)
	}
	target := compiledProjectWithLock(t, next, working)
	current, err := lockfile.LoadExisting(filepath.Join(target, lockPath))
	if err != nil {
		t.Fatal(err)
	}
	if retired := current.Models["Retired"]; retired == nil || retired.Service != "" {
		t.Fatalf("fixture did not retain retired numbering: %+v", retired)
	}
	compareFixtures(t, base, target)
	old, err := os.ReadFile(filepath.Join(base, schemaPath))
	if err != nil {
		t.Fatal(err)
	}
	writeArtifact(t, target, schemaPath, string(old))
	if _, err := Compare(t.Context(), Input{Directory: base}, Input{Directory: target}); err == nil || !strings.Contains(err.Error(), "Retired") {
		t.Fatalf("Schema retained a retired model: %v", err)
	}
}

func editPublicModelSchema(t *testing.T, dir string, mutate func(*schema.Schema)) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, schemaPath))
	if err != nil {
		t.Fatal(err)
	}
	var doc schema.Schema
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if err := doc.Prepare(); err != nil {
		t.Fatal(err)
	}
	mutate(&doc)
	altered, err := json.MarshalIndent(&doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeArtifact(t, dir, schemaPath, string(altered))
}

func TestCompareAcceptsGeneratedCRUDOmissionRules(t *testing.T) {
	const source = `model Order @noTime @crud {id: Int @id title: String note: String?}
api checkOrders(limit: Int = 20): Int { return limit }`
	base := compiledProject(t, source)
	target := compiledProject(t, strings.Replace(source, "limit: Int = 20", "limit: Int", 1))
	report := compareFixtures(t, base, target)
	change := reportChange(t, report, "wire-contract")
	if len(change.Details) != 1 || change.Details[0].Path != "origin/shop.luxo" || change.Details[0].Line != 2 {
		t.Fatalf("CRUD artifacts obscured the real source change: %+v", change)
	}
}

func TestAPIParameterOrderAndDuplicates(t *testing.T) {
	for _, args := range []string{
		"a: Int, b: Int",
		"a: Int, b: Int, c: Int, d: Int, e: Int, f: Int, g: Int, h: Int",
		"a: Int, b: Int, c: Int, d: Int, e: Int, f: Int, g: Int, h: Int, i: Int",
	} {
		dir := compiledProject(t, "api check("+args+"): Int { return a }")
		s, err := readSnapshot(t.Context(), Input{Directory: dir}, false)
		if err != nil {
			t.Fatal(err)
		}
		params := s.schema.APIs["check"].Params
		slices.Reverse(params)
		if !matchesSchema(s.lock, s.schema) {
			t.Errorf("reordering %d parameters invalidated the contract", len(params))
		}
		params[len(params)-1] = params[0]
		if matchesSchema(s.lock, s.schema) {
			t.Errorf("duplicate in %d parameters hid a missing parameter", len(params))
		}
	}
}

func TestParameterIDsRemainUniqueAfterRetirement(t *testing.T) {
	for _, count := range []int{2, 9, 65} {
		lf := lockfile.New()
		method := &lockfile.APILock{Params: make(map[string]lockfile.Field)}
		params := make([]schema.Param, count)
		for i := range params {
			name := "field" + strconv.Itoa(i)
			id := i + 1
			if i == 0 {
				id = lockfile.MaxParameterID
			}
			method.Params[name] = lockfile.Field{ID: id, Type: "Int"}
			params[i] = schema.Param{Name: name, ID: id, Type: schema.FieldInt}
		}
		if !matchesParams(lf, method, params) {
			t.Fatalf("rejected %d parameters with retired IDs", count)
		}
		params[count-1] = params[0]
		if matchesParams(lf, method, params) {
			t.Fatalf("missed duplicate sparse ID in %d parameters", count)
		}
	}
}

func TestCompareRejectsStalePublicAPISchema(t *testing.T) {
	const page = `model Product @noTime { id: Int @id }
api browse(): [Product] @paginate { return [Product { id: 1 }] }`
	const eventStream = `event Changed(value: Int)
api watch(): Int @stream(Changed) { true }`
	const nativeStream = `event Changed(value: Int)
api watch(): Int @stream @native`
	for _, tc := range []struct{ name, old, next string }{
		{"pagination removed", page, strings.Replace(page, " @paginate", "", 1)},
		{"pagination added", strings.Replace(page, " @paginate", "", 1), page},
		{"pagination size", page, strings.Replace(page, "@paginate", "@paginate(defaultPageSize: 100)", 1)},
		{"native stream", eventStream, nativeStream},
		{"event stream", nativeStream, eventStream},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, after := compiledProject(t, tc.old), compiledProject(t, tc.next)
			compareFixtures(t, before, after)
			stale, err := os.ReadFile(filepath.Join(before, schemaPath))
			if err != nil {
				t.Fatal(err)
			}
			writeArtifact(t, after, schemaPath, string(stale))
			for _, dirs := range [][2]string{{before, after}, {after, before}} {
				report, err := Compare(t.Context(), Input{Directory: dirs[0]}, Input{Directory: dirs[1]})
				if err == nil || !strings.Contains(err.Error(), "public API schema") || report.FormatVersion != 0 {
					t.Fatalf("stale generated API Schema yielded report version %d / %v", report.FormatVersion, err)
				}
			}
		})
	}
}

func TestCompareRejectsInvalidPageContract(t *testing.T) {
	const source = `model Product @noTime { id: Int @id }
api browse(): [Product] @paginate { return [Product { id: 1 }] }
api choose(page: Int = 2): Int { return page }`
	base := compiledProject(t, source)
	for _, tc := range []struct {
		name string
		edit func(*lockfile.APILock, *schema.API)
	}{
		{"starts at two", func(m *lockfile.APILock, _ *schema.API) { m.Params["page"].FieldOptions.Missing.Default = "2" }},
		{"oversized page in both artifacts", func(m *lockfile.APILock, api *schema.API) {
			m.Params["pageSize"].FieldOptions.Missing.Default = "101"
			api.DefaultPageSize = 101
		}},
		{"nullable page", nullablePageParam("page")},
		{"nullable size", nullablePageParam("pageSize")},
		{"single result", func(m *lockfile.APILock, api *schema.API) {
			m.Result, api.ReturnList = "Product", false
		}},
		{"nullable list", func(m *lockfile.APILock, api *schema.API) {
			m.Result, api.ReturnNullable = "[Product]?", true
		}},
		{"scalar list", func(m *lockfile.APILock, api *schema.API) {
			m.Result, api.ReturnType = "[Int]", "Int"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lf := lockfile.New()
			target := compiledProjectWithLock(t, source, lf)
			compareFixtures(t, base, target)
			editPublicModelSchema(t, target, func(doc *schema.Schema) { tc.edit(lf.APIs["browse"], doc.APIs["browse"]) })
			checkInvalidAPISnapshots(t, base, target, lf)
		})
	}
}

func TestCompareChecksSortersAgainstLockedModel(t *testing.T) {
	const source = `model Product @noTime @crud(only: [list]) {
  id: Int @id price: Int @hidden @sortable rating: Int @sortable
}`
	base := compiledProject(t, source)
	lf := lockfile.New()
	target := compiledProjectWithLock(t, source, lf)
	compareFixtures(t, base, target)
	lf.APIs["listProducts"].Sorters = []string{"price", "ratign"}
	editPublicModelSchema(t, target, func(doc *schema.Schema) {
		doc.APIs["listProducts"].Query.Sorters = []string{"price", "ratign"}
	})
	checkInvalidAPISnapshots(t, base, target, lf)
}

func checkInvalidAPISnapshots(t *testing.T, base, target string, lf *lockfile.LockFile) {
	t.Helper()
	data, err := lf.Encode()
	if err != nil {
		t.Fatal(err)
	}
	writeArtifact(t, target, lockPath, string(data))
	for _, dirs := range [][2]string{{base, target}, {target, base}, {target, target}} {
		report, err := Compare(t.Context(), Input{Directory: dirs[0]}, Input{Directory: dirs[1]})
		if err == nil || !strings.Contains(err.Error(), "public API schema") || report.FormatVersion != 0 {
			t.Fatalf("invalid API contract yielded report version %d / %v", report.FormatVersion, err)
		}
	}
}

func nullablePageParam(name string) func(*lockfile.APILock, *schema.API) {
	return func(m *lockfile.APILock, api *schema.API) {
		field := m.Params[name]
		field.Type = "Int?"
		m.Params[name] = field
		for i := range api.Params {
			if api.Params[i].Name == name {
				api.Params[i].Nullable = true
			}
		}
	}
}

func TestCompareRejectsInvalidPublicPaginationDefaults(t *testing.T) {
	const source = `model Product @noTime @crud { id: Int @id }
api choose(pageSize: Int = 20): Int { return pageSize }`
	before := compiledProject(t, source)
	for _, tc := range []struct {
		name, api string
		size      int
	}{
		{"missing on CRUD list", "listProducts", 0},
		{"present on unary API", "choose", 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			after := compiledProject(t, source)
			compareFixtures(t, before, after)
			editPublicModelSchema(t, after, func(doc *schema.Schema) { doc.APIs[tc.api].DefaultPageSize = tc.size })
			report, err := Compare(t.Context(), Input{Directory: before}, Input{Directory: after})
			if err == nil || !strings.Contains(err.Error(), "public API schema") || report.FormatVersion != 0 {
				t.Fatalf("invalid pagination metadata yielded report version %d / %v", report.FormatVersion, err)
			}
		})
	}
}

func compiledProject(t testing.TB, source string) string {
	t.Helper()
	return compiledProjectWithLock(t, source, lockfile.New())
}

func compiledProjectWithLock(t testing.TB, source string, lf *lockfile.LockFile) string {
	t.Helper()
	return compiledFiles(t, lf, sourceFile{"origin/shop.luxo", source})
}

type sourceFile struct{ path, source string }

func compiledFiles(t testing.TB, lf *lockfile.LockFile, sources ...sourceFile) string {
	t.Helper()
	files := make([]*ast.File, 0, len(sources))
	for _, src := range sources {
		tokens, lexical := lexer.New(src.source, src.path).Tokenize()
		file, syntactic := parser.New(tokens).Parse(src.path)
		if len(lexical) != 0 || len(syntactic) != 0 {
			t.Fatalf("invalid fixture %v / %v", lexical, syntactic)
		}
		files = append(files, file)
	}
	result := semantic.AnalyzeWithOptions(files, semantic.Options{ModuleIsolation: true})
	view, err := semantic.CompilationView(result)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := codegen.CompileWire(view.Files)
	if err != nil {
		t.Fatal(err)
	}
	if err := lf.Update(plan.Catalog); err != nil {
		t.Fatal(err)
	}
	encoded, err := lf.Encode()
	if err != nil {
		t.Fatal(err)
	}
	generator, err := plan.NewGenerator(lf.IDs(), codegen.DriverPG, "")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := generator.BuildSchemaJSON(view, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, src := range sources {
		writeArtifact(t, dir, src.path, src.source)
	}
	writeArtifact(t, dir, lockPath, string(encoded))
	writeArtifact(t, dir, schemaPath, string(doc))
	return dir
}

func TestCompareRejectsStalePublicQueryFields(t *testing.T) {
	const source = `model Order @noTime @crud {
  id: Int @id label: String @filterable @sortable value: Int? @filterable @sortable
}`
	base := compiledProject(t, source)
	for _, tc := range []struct {
		name string
		edit func(*schema.API)
	}{
		{"missing", func(api *schema.API) { api.Query = nil }},
		{"removed filter", func(api *schema.API) { api.Query.Filters = api.Query.Filters[:1] }},
		{"duplicate filter", func(api *schema.API) { api.Query.Filters[1] = api.Query.Filters[0] }},
		{"unknown filter", func(api *schema.API) { api.Query.Filters[0].Field = "previous" }},
		{"wrong filter type", func(api *schema.API) { api.Query.Filters[0].Type = "Float" }},
		{"wrong operator", func(api *schema.API) { api.Query.Filters[1].Operators[0] = "contains" }},
		{"wrong sort field", func(api *schema.API) { api.Query.Sorters[0] = "other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := compiledProject(t, source)
			editPublicModelSchema(t, dir, func(doc *schema.Schema) { tc.edit(doc.APIs["listOrders"]) })
			input := Input{Directory: dir}
			if report, err := Compare(t.Context(), Input{Directory: base}, input); err == nil || report.FormatVersion != 0 {
				t.Fatalf("accepted stale query capabilities: %v", err)
			}
		})
	}
	next := compiledProject(t, source)
	editPublicModelSchema(t, next, func(doc *schema.Schema) {
		query := doc.APIs["listOrders"].Query
		slices.Reverse(query.Sorters)
		slices.Reverse(query.Filters[0].Operators)
		slices.Reverse(query.Filters)
	})
	if changes := compareFixtures(t, base, next).Changes; len(changes) != 0 {
		t.Fatalf("declaration order changed the contract: %+v", changes)
	}
}

func TestComparePreservesRetiredNumberingAndQueryChanges(t *testing.T) {
	const old = `enum State { Active Paused }
model Order @noTime @crud { id: Int @id label: String @filterable @sortable state: State }
type LegacyInput { option: String }
api retired(value: LegacyInput): Boolean { return true }`
	const next = `enum State { Active }
model Order @noTime @crud { id: Int @id label: String state: State }`
	base := compiledProject(t, old)
	working, err := lockfile.LoadExisting(filepath.Join(base, lockPath))
	if err != nil {
		t.Fatal(err)
	}
	target := compiledProjectWithLock(t, next, working)
	report := compareFixtures(t, base, target)
	changes := reportChange(t, report, "wire-contract")
	for _, name := range []string{"API listOrders · 过滤 label", "API listOrders · 排序字段", "枚举 State · 可选值", "API retired · 服务与调用方式"} {
		found := false
		for _, detail := range changes.Details {
			if detail.Subject == name {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing locked change %s: %+v", name, changes)
		}
	}
	numbers := reportChange(t, report, "numbering")
	if numbers.Impact != "编号或分配历史变化" {
		t.Fatalf("retiring a method was mistaken for rebinding: %+v", numbers)
	}
}

func TestCompareRequiredParameterLocation(t *testing.T) {
	const old = `api listOrders(): Int { return 1 }`
	const next = `api listOrders(limit: Int): Int { return limit }`
	base := compiledProject(t, old)
	target := compiledProject(t, next)
	entry := reportChange(t, compareFixtures(t, base, target), "wire-contract")
	for _, detail := range entry.Details {
		if detail.Subject == "API listOrders · 参数 limit · 类型" {
			if detail.Path != "origin/shop.luxo" || detail.Line != 1 {
				t.Fatalf("required argument addition was not bound to its declaration: %+v", detail)
			}
			return
		}
	}
	t.Fatalf("missing required argument: %+v", entry)
}

func TestSnapshotRejectsLockMembersRefusedByCompiler(t *testing.T) {
	dir := compiledProject(t, publicModelFixture)
	raw, err := os.ReadFile(filepath.Join(dir, lockPath))
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range []string{"events", "retired_params"} {
		t.Run(member, func(t *testing.T) {
			if bytes.Contains(raw, []byte(`"`+member+`"`)) {
				t.Fatal("fixture already contains optional member")
			}
			body := strings.Replace(string(raw), "{", `{"`+member+`":null,`, 1)
			writeArtifact(t, dir, lockPath, body)
			if _, err := lockfile.LoadExisting(filepath.Join(dir, lockPath)); err == nil {
				t.Fatal("unexpectedly accepted by compiler")
			}
			if _, err := readV3Lock([]byte(body)); err == nil || !strings.Contains(err.Error(), "cannot read luxo.lock") {
				t.Errorf("comparison accepted a malformed lock or lost the read error: %v", err)
			}
		})
	}
}

func TestSnapshotRejectsInvalidContractInputs(t *testing.T) {
	if _, err := readV3Lock([]byte("{\"version\":2,\"unknown_member\":true}")); err == nil || !strings.Contains(err.Error(), "unsupported lock version 2") {
		t.Fatalf("missing recovery diagnostic for an older lock: %v", err)
	}
	lf := lockfile.New()
	if matchesSchema(lf, &schema.Schema{}) {
		t.Fatal("missing API and model tables were accepted")
	}
	public := &schema.Schema{APIs: map[string]*schema.API{"unexpected": {}}, Models: map[string]*schema.Model{}}
	if matchesSchema(lf, public) {
		t.Fatal("accepted public API absent from the lock")
	}

	after, err := readSnapshot(t.Context(), Input{Directory: compiledProject(t, relationFixture)}, true)
	if err != nil {
		t.Fatal(err)
	}
	source := new(snapshotSource)
	if source.verify(after) == nil {
		t.Fatal("valid target could not be reproduced")
	}
	lf.Version = 0
	if new(Report).annotateContract(&Change{}, snapshot{lock: lf}, after, source) {
		t.Fatal("attached source to invalid baseline")
	}
}

func TestFieldFactsRedactUnprintableSourceNames(t *testing.T) {
	scope := facts{}
	addFields(scope, facts{}, "Order.", "Order", map[string]lockfile.Field{
		"total": {ID: 1, Type: "Decimal", FieldOptions: &lockfile.FieldOptions{Source: "service\nsensitive"}},
	})
	got := scope["Order.total · 字段元数据"].display
	if strings.Contains(got, "sensitive") || !strings.Contains(got, "名称略") {
		t.Fatalf("unexpected source label %q", got)
	}
}

func TestSchemaArtifactEvidence(t *testing.T) {
	base := compiledProject(t, publicModelFixture)
	const id = "schema-artifact"
	if slices.ContainsFunc(compareFixtures(t, base, base).Unknowns, func(u Unknown) bool { return u.ID == id }) {
		t.Fatal("identical artifacts should not be flagged")
	}
	next := compiledProject(t, publicModelFixture)
	editPublicModelSchema(t, next, func(doc *schema.Schema) {
		doc.Models["Product"].Description = "do-not-export"
	})
	report := compareFixtures(t, base, next)
	i := slices.IndexFunc(report.Unknowns, func(u Unknown) bool { return u.ID == id })
	if len(report.Changes) != 0 || i < 0 || !slices.Equal(report.Unknowns[i].Evidence, []string{"baseline:" + schemaPath, "target:" + schemaPath}) {
		t.Fatalf("expected both artifacts without claiming a contract change: %+v", report.Unknowns)
	}
	data, err := json.Marshal(report)
	if err != nil || strings.Contains(string(data), "do-not-export") {
		t.Fatalf("unexpected Schema contents in report: %v", err)
	}
}

func TestSchemaUsageChanges(t *testing.T) {
	base, next := compiledProject(t, publicModelFixture), compiledProject(t, publicModelFixture)
	editPublicModelSchema(t, next, func(doc *schema.Schema) {
		doc.Models["Product"].Usage = schema.TypeUsageInputOutput
		doc.Types["Profile"].Usage = schema.TypeUsageInput
		doc.Sealeds["Marker"].Usage = schema.TypeUsageOutput
	})
	report := compareFixtures(t, base, next)
	usage := reportChange(t, report, "sdk-contract")
	if len(usage.Details) != 3 {
		t.Fatalf("usage changes: %+v", usage.Details)
	}
	for name, expected := range map[string]string{"Product": "inputOutput", "Profile": "input", "Marker": "output"} {
		if !slices.ContainsFunc(usage.Details, func(d Detail) bool {
			return strings.Contains(d.Subject, name) && d.Before != d.After && d.After == expected
		}) {
			t.Fatalf("missing usage for %s: %+v", name, usage.Details)
		}
	}
	editPublicModelSchema(t, next, func(doc *schema.Schema) {
		doc.Models["Product"].Usage = "do-not-export"
		doc.Types["Profile"].Usage = ""
	})
	report = compareFixtures(t, base, next)
	data, err := json.Marshal(report)
	if err != nil || strings.Contains(string(data), "do-not-export") {
		t.Fatalf("unexpected raw usage in report: %v", err)
	}
}

func TestCompareRequiresExplicitMemberTypes(t *testing.T) {
	const source = `model Bucket @noTime { id: Int @id }
type Counter { count: Int }
sealed ResultValue { Present(payload: Int) }
type Model { name: String }
enum Enum { First Last }
sealed Sealed { Empty }
api echo(argument: Int, input: Model, state: Enum, action: Sealed): Int @native`
	base := compiledProject(t, source)
	next := compiledProject(t, source)
	if r := compareFixtures(t, base, next); len(r.Changes) != 0 {
		t.Fatalf("identical snapshots differ: %v", r.Changes)
	}
	raw, err := os.ReadFile(filepath.Join(next, schemaPath))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, member, drop string }{
		{"primary key", "id", `"type":"Int"`},
		{"type field", "count", `"type":"Int"`},
		{"sealed payload", "payload", `"type":"Int"`},
		{"API parameter", "argument", `"type":"Int"`},
		{"object name", "input", `"typeName":"Model"`},
		{"enum name", "state", `"typeName":"Enum"`},
		{"sealed name", "action", `"typeName":"Sealed"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prefix := `"name":"` + tc.member + `"`
			if strings.Contains(tc.drop, "typeName") {
				prefix += "," + strings.Replace(tc.drop, "typeName", "type", 1)
			}
			fragment := prefix + "," + tc.drop
			if strings.Count(string(raw), fragment) != 1 {
				t.Fatalf("expected a unique generated member %s", fragment)
			}
			writeArtifact(t, next, schemaPath, strings.Replace(string(raw), fragment, prefix, 1))
			for _, pair := range [][2]string{{base, next}, {next, base}} {
				got, err := Compare(t.Context(), Input{Directory: pair[0]}, Input{Directory: pair[1]})
				if err == nil || !strings.Contains(err.Error(), "Schema") && !strings.Contains(err.Error(), schemaPath) || got.FormatVersion != 0 {
					t.Fatalf("missing %s emitted report %d: %v", tc.drop, got.FormatVersion, err)
				}
			}
		})
	}
}

func TestCompareAllowsOnlyScalarKindToSupplyParameterTypeName(t *testing.T) {
	const source = "api echo(argument: [Int]?): Int @native"
	base, next := compiledProject(t, source), compiledProject(t, source)
	editPublicModelSchema(t, next, func(doc *schema.Schema) {
		doc.APIs["echo"].Params[0].TypeName = ""
	})
	if report := compareFixtures(t, base, next); len(report.Changes) != 0 {
		t.Fatalf("optional scalar typeName changed the contract: %v", report.Changes)
	}
}

func TestReadContractsKeepsStrictMemberDecoding(t *testing.T) {
	dir := compiledProject(t, "model Box @noTime { id: Int @id }\napi echo(argument: Int): Int @native")
	artifacts := make(map[string][]byte)
	for _, name := range []string{lockPath, schemaPath} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		artifacts[name] = data
	}
	original := string(artifacts[schemaPath])
	for _, member := range []string{"id", "argument"} {
		prefix := `"name":"` + member + `",`
		target := prefix + `"type":"Int"`
		if strings.Count(original, target) != 1 {
			t.Fatalf("expected one %s in compiler output", target)
		}
		artifacts[schemaPath] = []byte(strings.Replace(original, target, prefix+`"type":"\u0049nt"`, 1))
		if _, _, err := readContracts(artifacts); err != nil {
			t.Errorf("rejected an escaped type on %s: %v", member, err)
		}
		for _, invalid := range []string{
			`"type":null`, `"type":"Int","type":"Int"`, `"type":"Int","typ\u0065":"Int"`, `"type":"Int","typo":0`,
		} {
			artifacts[schemaPath] = []byte(strings.Replace(original, target, prefix+invalid, 1))
			if _, _, err := readContracts(artifacts); err == nil {
				t.Errorf("accepted %s with %s", member, invalid)
			}
		}
	}
}

func TestCompareRequiresExplicitBusinessVoidReturnType(t *testing.T) {
	const source = "type Void { id: Int }\napi read(): Void @native"
	base, next := compiledProject(t, source), compiledProject(t, source)
	if report := compareFixtures(t, base, next); len(report.Changes) != 0 {
		t.Fatalf("identical snapshots differ: %v", report.Changes)
	}
	data, err := os.ReadFile(filepath.Join(next, schemaPath))
	if err != nil {
		t.Fatal(err)
	}
	const target = `,"returnType":"Void"`
	raw := string(data)
	if strings.Count(raw, target) != 1 {
		t.Fatalf("expected one explicit Void return type in compiler output: %s", raw)
	}
	for _, tc := range []struct{ name, replacement string }{
		{"absent", ""},
		{"null", `,"returnType":null`},
		{"empty", `,"returnType":""`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeArtifact(t, next, schemaPath, strings.Replace(raw, target, tc.replacement, 1))
			for _, pair := range [][2]string{{base, next}, {next, base}} {
				got, err := Compare(t.Context(), Input{Directory: pair[0]}, Input{Directory: pair[1]})
				if err == nil || !strings.Contains(err.Error(), "Schema") || got.FormatVersion != 0 {
					t.Fatalf("invalid return type produced report %d: %v", got.FormatVersion, err)
				}
			}
		})
	}
}

func TestNonPageMethodRejectsStaleQueryMetadata(t *testing.T) {
	dir := compiledProject(t, "api probe(): Int { return 1 }")
	s, err := readSnapshot(t.Context(), Input{Directory: dir}, false)
	if err != nil {
		t.Fatal(err)
	}
	method := s.lock.APIs["probe"]
	api := s.schema.APIs["probe"]
	for _, field := range []string{"filters", "sorters", "defaultPageSize"} {
		m, a := *method, *api
		switch field {
		case "filters":
			m.Filters = map[string][]string{"name": {"eq"}}
		case "sorters":
			m.Sorters = []string{"name"}
		case "defaultPageSize":
			a.DefaultPageSize = 1
		}
		if matchesAPI(s.lock, "probe", &m, &a) {
			t.Errorf("non-page method accepted %s", field)
		}
	}
}

func TestCompareRejectsEmptyQueryOnNonPageAPI(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"unary", "api probe(): Int { return 1 }"},
		{"stream", "event Changed(value: Int)\napi probe(): Int @stream(Changed) { true }"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, target := compiledProject(t, tc.source), compiledProject(t, tc.source)
			editPublicModelSchema(t, target, func(doc *schema.Schema) {
				doc.APIs["probe"].Query = &schema.QueryCapabilities{}
			})
			report, err := Compare(t.Context(), Input{Directory: base}, Input{Directory: target})
			if err == nil || !strings.Contains(err.Error(), "public API schema") || report.FormatVersion != 0 {
				t.Fatalf("non-page query yielded report %+v / %v", report, err)
			}
		})
	}
}

func TestCompareReportsRemovalOfPublicQueryBuilder(t *testing.T) {
	const source = "model Product @noTime @crud(only: [list]) { id: Int @id }"
	const override = "\noverride api listProducts(): [Product] @paginate { return Product.all() }"
	base, target := compiledProject(t, source), compiledProject(t, source+override)

	readLock := func(root string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, lockPath))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	if !bytes.Equal(readLock(base), readLock(target)) {
		t.Fatal("query builder removal must leave the wire lock unchanged")
	}

	for _, tc := range []struct{ left, right, from, to string }{
		{base, target, "有", "无"},
		{target, base, "无", "有"},
	} {
		change := reportChange(t, compareFixtures(t, tc.left, tc.right), "sdk-contract")
		if len(change.Details) != 1 || change.Details[0].Subject != "API listProducts · 查询构建器" ||
			change.Details[0].Before != tc.from || change.Details[0].After != tc.to {
			t.Fatalf("incorrect query builder details: %+v", change.Details)
		}
	}
}

func TestScalarParameterKindsRequireConsistentNames(t *testing.T) {
	lf := lockfile.New()
	for kind := schema.FieldInt; kind <= schema.FieldSealed; kind++ {
		switch kind {
		case schema.FieldEnum, schema.FieldModel, schema.FieldSealed:
			continue
		}
		name := kind.String()
		p := schema.Param{Type: kind, IsList: true, Nullable: true}
		wireName := "[" + name + "]?"
		if !matchesParamType(lf, wireName, &p) {
			t.Errorf("implicit %s", name)
		}
		p.TypeName = name
		if !matchesParamType(lf, wireName, &p) {
			t.Errorf("explicit %s", name)
		}
		p.TypeName = "Unknown"
		if matchesParamType(lf, wireName, &p) {
			t.Errorf("accepted mismatched name for %s", name)
		}
	}
	for _, kind := range []schema.FieldType{-1, schema.FieldSealed + 1} {
		if matchesParamType(lf, "Unknown", &schema.Param{Type: kind}) {
			t.Fatalf("invalid scalar kind %d supplied its own name", kind)
		}
	}
}
