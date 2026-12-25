package changes

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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
model SerialStock @noTime { serialNumber: Int @serial id: Int }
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
	const name = "origin/shop.luxo"
	tokens, lexical := lexer.New(source, name).Tokenize()
	file, syntactic := parser.New(tokens).Parse(name)
	if len(lexical) != 0 || len(syntactic) != 0 {
		t.Fatalf("invalid fixture %v / %v", lexical, syntactic)
	}
	result := semantic.AnalyzeWithOptions([]*ast.File{file}, semantic.Options{ModuleIsolation: true})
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
	writeArtifact(t, dir, name, source)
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
