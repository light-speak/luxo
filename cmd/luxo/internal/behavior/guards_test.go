package behavior

import (
	"slices"
	"testing"

	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
)

func checkedGuardFixture(t *testing.T, module, source string) (*semantic.Result, wire.Catalog) {
	t.Helper()
	path := "origin/" + module + ".luxo"
	tokens, bad := lexer.New(source, path).Tokenize()
	file, errs := parser.New(tokens).Parse(path)
	if len(bad) != 0 || len(errs) != 0 {
		t.Fatalf("source errors: %v %v", bad, errs)
	}
	result := semantic.AnalyzeWithOptions([]*ast.File{file}, semantic.Options{ModuleIsolation: true})
	if len(result.Errors) != 0 {
		t.Fatal(result.Errors)
	}
	view, err := semantic.CompilationView(result)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := codegen.CompileWire(view.Files)
	if err != nil {
		t.Fatal(err)
	}
	return result, plan.Catalog
}

func omitGuardFixtureField(t *testing.T, result *semantic.Result, model, field string) {
	t.Helper()
	for _, modelDecl := range result.Files[0].Models {
		if modelDecl.Name != model {
			continue
		}
		fields := modelDecl.Fields
		modelDecl.Fields = slices.DeleteFunc(slices.Clone(fields), func(decl *ast.FieldDecl) bool {
			return decl.Name == field
		})
		if len(modelDecl.Fields) != len(fields)-1 {
			t.Fatalf("fixture has no field %s.%s", model, field)
		}
		return
	}
	t.Fatalf("fixture has no model %s", model)
}

func guardStep(t *testing.T, g *Graph, id, kind, target, value string) Step {
	t.Helper()
	node := g.nodes[id]
	if node == nil {
		t.Fatalf("missing behavior node %s", id)
	}
	for _, step := range node.Steps {
		if step.Kind == kind && step.Target == target && (value == "" || step.Value == value) {
			if step.At.File == "" || step.At.Line <= 0 || step.At.Column <= 0 {
				t.Fatalf("missing source location in %s: %+v", id, step)
			}
			return step
		}
	}
	t.Fatalf("missing %s of %s (%s) in %s: %+v", kind, target, value, id, node.Steps)
	return Step{}
}

func TestMissingQueryFieldsLeaveLocatedUnknowns(t *testing.T) {
	result, catalog := checkedGuardFixture(t, "inventory", `model Stock @noTime { id: Int @id quantity: Int }
api available(quantity: Int): Int { return Stock.where(quantity: quantity).count() }
api total(): Int { return Stock.sum { it.quantity } }
api sorted(): [Stock] { return Stock.orderBy(quantity.desc).all() }
api predicate(minimum: Int): Int { return Stock.where { it.quantity > minimum }.count() }
api bare(minimum: Int): Int { return Stock.where(quantity > minimum).count() }
api localFlag(enabled: Boolean): Int { return Stock.where(enabled).count() }`)
	const field = "field:inventory/Stock.quantity"
	const model = "model:inventory/Stock"
	checked := Build(result, catalog)
	omitGuardFixtureField(t, result, "Stock", "quantity")
	delete(catalog.Models["Stock"].Fields, "quantity")
	partial := Build(result, catalog)
	if query(t, partial, "localFlag").Incomplete {
		t.Fatal("a boolean parameter was mistaken for an unresolved model column")
	}
	for _, test := range []struct{ api, usage, detail string }{
		{"available", "filter", "where field"},
		{"total", "column", "sum column"},
		{"sorted", "order", "order column"},
		{"predicate", "filter", "where field"},
		{"bare", "filter", "where field"},
	} {
		t.Run(test.api, func(t *testing.T) {
			id := "api:inventory/" + test.api
			bound := guardStep(t, checked, id, test.usage, field, "")
			report := query(t, partial, id)
			if !report.Incomplete {
				t.Fatalf("a query with omitted field metadata was reported as complete: %+v", partial.nodes[id].Steps)
			}
			unknown := guardStep(t, partial, id, "unknown", model, test.detail)
			if unknown.At != bound.At {
				t.Fatalf("the unresolved reference moved from %v to %v", bound.At, unknown.At)
			}
			if slices.ContainsFunc(partial.nodes[id].Steps, func(step Step) bool { return step.Target == field }) {
				t.Fatalf("partial query invented a field dependency: %+v", partial.nodes[id].Steps)
			}
		})
	}
}

func TestMissingRelationHopKeepsTheUncertainty(t *testing.T) {
	result, catalog := checkedGuardFixture(t, "club", `model Team @noTime { id: Int @id }
model Link @noTime { id: Int @id accountId: Int teamId: Int team: Team @by(teamId -> id) }
model Account @noTime { id: Int @id links: [Link] @by(id -> accountId) teams: [Team] @via(links.team) }
api account(id: Int): Account { return Account.find(id) }`)
	const chained = "field:club/Account.teams"
	const next = "field:club/Link.team"
	checked := Build(result, catalog)
	bound := guardStep(t, checked, chained, "relation", next, "via")
	omitGuardFixtureField(t, result, "Account", "links")
	delete(catalog.Models["Account"].Fields, "links")
	partial := Build(result, catalog)
	report := query(t, partial, chained)
	unknown := guardStep(t, partial, chained, "unknown", "", "unresolved intermediate relation")
	if !report.Incomplete || unknown.At != bound.At {
		t.Fatalf("missing uncertainty at the original relation: %+v, location %+v", report, unknown.At)
	}
	if slices.ContainsFunc(partial.nodes[chained].Steps, func(step Step) bool { return step.Target == next }) {
		t.Fatalf("an unresolved hop acquired a second relation: %+v", partial.nodes[chained].Steps)
	}
}

func TestMissingRelationLoadInputsRemainUnknown(t *testing.T) {
	const source = `model Team @noTime @soft { id: Int @id }
model Link @noTime @soft { id: Int @id accountId: Int teamId: Int team: Team @by(teamId -> id) }
model Account @noTime @crud(only: [get]) {
 id: Int @id
 links: [Link] @by(id -> accountId)
 teams: [Team] @via(links.team)
}
api teamCount(id: Int): Int { return Account.find(id).teams.size() }`
	t.Run("missing load model catalog", func(t *testing.T) {
		result, catalog := checkedGuardFixture(t, "club", source)
		delete(catalog.Models, "Account")
		g := Build(result, catalog)
		const entry = "api:club/getAccount"
		guardStep(t, g, entry, "unknown", "model:club/Account", "missing relation load model")
		if report := query(t, g, entry); !report.Incomplete || !slices.Contains(report.UnresolvedEntries, entry) {
			t.Fatalf("missing loader metadata was treated as complete: %+v", report)
		}
	})
	t.Run("missing load target", func(t *testing.T) {
		result, catalog := checkedGuardFixture(t, "club", source)
		result.Files[0].Models = slices.DeleteFunc(result.Files[0].Models, func(model *ast.ModelDecl) bool {
			return model.Name == "Team"
		})
		g := Build(result, catalog)
		guardStep(t, g, "projection:club/Account.*:local:load", "unknown", "", "missing relation load target Team")
		guardStep(t, g, "field:club/Account.teams", "unknown", "", "missing relation target Team")
		for _, entry := range []string{"api:club/getAccount", "api:club/teamCount"} {
			if report := query(t, g, entry); !report.Incomplete || !slices.Contains(report.UnresolvedEntries, entry) {
				t.Fatalf("missing loader target was treated as complete for %s: %+v", entry, report)
			}
		}
	})
	t.Run("missing via member", func(t *testing.T) {
		result, catalog := checkedGuardFixture(t, "club", source)
		omitGuardFixtureField(t, result, "Link", "team")
		g := Build(result, catalog)
		const entry = "api:club/teamCount"
		guardStep(t, g, entry, "unknown", "", "missing relation loader hop")
		if report := query(t, g, entry); !report.Incomplete || !slices.Contains(report.UnresolvedEntries, entry) {
			t.Fatalf("missing via member was treated as complete: %+v", report)
		}
		for _, entry := range query(t, g, "Team.deletedAt").Entries {
			if entry.ID == "api:club/teamCount" && slices.Contains(entry.Uses, "filter") {
				t.Fatalf("missing via member invented a loaded target: %+v", entry)
			}
		}
	})
}

func TestWireOnlyFieldKeepsTheProjectionAndKnownWrite(t *testing.T) {
	result, catalog := checkedGuardFixture(t, "warehouse", `model Parcel @noTime {
 id: Int @id @auto
 state: String
}
api register(state: String): Parcel { return Parcel.create(state: state) }`)
	const api = "api:warehouse/register"
	const model = "model:warehouse/Parcel"
	const field = "field:warehouse/Parcel.state"
	const projection = "projection:warehouse/Parcel.*"
	checked := Build(result, catalog)
	original := guardStep(t, checked, api, "create", field, "")
	omitGuardFixtureField(t, result, "Parcel", "state")
	partial := Build(result, catalog)
	written := guardStep(t, partial, api, "create", field, "")
	selected := guardStep(t, partial, projection, "projection", field, "")
	generated, owner := partial.nodes[field], partial.nodes[model]
	if generated == nil || owner == nil || generated.Origin != "generated" || selected.At != owner.At {
		t.Fatalf("wire-only field should inherit the model location: field %+v, model %+v", generated, owner)
	}
	if written.At != original.At {
		t.Fatalf("the named input moved from %v to %v", original.At, written.At)
	}
	requireUse(t, query(t, partial, field), api, "create")
}

func TestIncompleteWireProjectionDoesNotClaimACompleteResponse(t *testing.T) {
	for _, missing := range []string{"service", "model"} {
		t.Run(missing, func(t *testing.T) {
			result, catalog := checkedGuardFixture(t, "inventory", `model Item @noTime {
 id: Int @id
 title: String
}
fn product(id: Int): Item? @service { return Item.load(id) }`)
			const service = "service:inventory/product"
			requireUse(t, query(t, Build(result, catalog), "Item.title"), service, "projection")
			if missing == "service" {
				delete(catalog.APIs, "svc:product")
			} else {
				delete(catalog.Models, "Item")
			}
			partial := Build(result, catalog)
			if report := query(t, partial, service); !report.Incomplete {
				t.Fatalf("missing %s catalog presented as verified: %+v", missing, report)
			}
			requireProjectionEntries(t, partial, "Item.title")
		})
	}
}

func TestFederatedFieldRequiresTheSourceDeclaration(t *testing.T) {
	model := &ast.ModelDecl{Name: "Item"}
	field := wire.Field{Type: "[Review]", FieldOptions: &wire.FieldOptions{Source: "reviews", Role: wire.Relation}}
	key := projectionSource{"reviews", "Item"}
	b := builder{extensions: map[projectionSource]*ast.ExtendDecl{}}
	for _, ext := range []*ast.ExtendDecl{nil, {Name: "Item"}, {Name: "Item", Fields: []*ast.FieldDecl{{Name: "reviews"}}}} {
		b.extensions[key] = ext
		if b.federatesField(model, "reviews", field) {
			t.Fatal("an absent or incomplete extension established a federation dependency")
		}
	}
}

func TestGeneratedCRUDRespectsAvailableOwnershipAndRoutes(t *testing.T) {
	result, catalog := checkedGuardFixture(t, "shop", `model Owner @noTime @withAuth(stores: [id], default: true) { id: Int @id }
model Note @noTime @crud @auth(subject: Owner, own: ownerId) {
 id: Int @id @auto
 ownerId: Int
}`)
	const api = "api:shop/getNote"
	const dropped = "api:shop/listNotes"
	const model = "model:shop/Note"
	const field = "field:shop/Note.ownerId"
	checked := Build(result, catalog)
	ownership := guardStep(t, checked, api, "filter", field, "owner matches identity when ownership is required")
	requireUse(t, query(t, checked, "Note"), dropped, "query")
	omitGuardFixtureField(t, result, "Note", "ownerId")
	delete(catalog.APIs, "listNotes")
	partial := Build(result, catalog)
	report := query(t, partial, api)
	unknown := guardStep(t, partial, api, "unknown", model, "model ownership field")
	if !report.Incomplete || unknown.At != ownership.At {
		t.Fatalf("missing uncertainty at the original ownership rule: %+v, location %+v", report, unknown.At)
	}
	if slices.ContainsFunc(partial.nodes[api].Steps, func(step Step) bool { return step.Target == field }) {
		t.Fatalf("an unresolved ownership rule acquired a field dependency: %+v", partial.nodes[api].Steps)
	}
	if _, err := partial.Resolve(dropped); err == nil {
		t.Fatalf("CRUD route %s is absent from the wire catalog", dropped)
	}
}

func TestScopeWithOmittedWindowArgumentRemainsUnknown(t *testing.T) {
	result, catalog := checkedGuardFixture(t, "queue", `model Job @noTime {
 id: Int @id
 ready: Boolean
 scope next = where(ready: true).limit(10)
}
api jobs(): [Job] @scope(next) { return Job.all() }`)
	const api = "api:queue/jobs"
	const scope = "scope:queue/Job.next"
	const model = "model:queue/Job"
	checked := Build(result, catalog)
	requireUse(t, query(t, checked, "Job.ready"), api, "filter")
	call := result.Files[0].Models[0].Scopes[0].Expr.(*ast.CallExpr)
	call.Args = nil
	partial := Build(result, catalog)
	report := query(t, partial, api)
	unknown := guardStep(t, partial, scope, "unknown", model, "limit expects exactly one positional argument")
	if !report.Incomplete || unknown.At != site(call.Pos) {
		t.Fatalf("missing uncertainty at the scope window: %+v, location %+v", report, unknown.At)
	}
}

func TestPredicateKeepsCallerMemberReadSeparateFromRowFilter(t *testing.T) {
	g := fixture(t, "inventory", `model Policy @noTime { id: Int @id enabled: Boolean }
model Stock @noTime { id: Int @id enabled: Boolean }
api countStock(policy: Policy): Int {
 return Stock.where { row -> policy.enabled && row.enabled }.count()
}`)
	const api = "api:inventory/countStock"
	const input = "field:inventory/Policy.enabled"
	const row = "field:inventory/Stock.enabled"
	if report := query(t, g, api); report.Incomplete {
		t.Fatalf("caller member marked the query as incomplete: %+v", g.nodes[api].Steps)
	}
	for _, want := range []struct {
		field string
		uses  []string
	}{
		{input, []string{"read"}},
		{row, []string{"filter", "query-reference"}},
	} {
		report := query(t, g, want.field)
		if len(report.Entries) != 1 || report.Entries[0].ID != api ||
			!slices.Equal(report.Entries[0].Uses, want.uses) {
			t.Fatalf("wrong use of %s in the predicate: %+v", want.field, report.Entries)
		}
		for _, use := range want.uses {
			guardStep(t, g, api, use, want.field, "")
		}
	}
}

func TestTypedConstructorsWithSQLNamesStayComplete(t *testing.T) {
	result, catalog := checkedGuardFixture(t, "decoding", `type raw<T> { value: T }
type sql<T> { value: T }
sealed Payload { raw(value: String) }
fn convertValue(value: Int): Int { return value }
api decodeRaw(value: Int): raw<Int> { return raw<Int>(value: convertValue(value)) }
api decodeSQL(value: Int): sql<Int> { return sql<Int>(value: value) }
api decodePayload(value: String): Payload { return Payload.raw(value) }`)
	g := Build(result, catalog)
	guardStep(t, g, "api:decoding/decodeRaw", "call", "fn:decoding/convertValue", "")
	for _, api := range result.Files[0].APIs {
		ast.Walk(api.Body, ast.Visitor{Expr: func(expr ast.Expr) {
			switch node := expr.(type) {
			case *ast.CallExpr:
				node.ConstructorType = nil
			case *ast.MemberExpr:
				node.SealedConstructor = false
			}
		}})
	}
	partial := Build(result, catalog)
	for _, test := range []struct{ api, expression string }{
		{"decodeRaw", "raw<Int>(value: convertValue(value))"},
		{"decodeSQL", "sql<Int>(value: value)"},
		{"decodePayload", "Payload.raw(value)"},
	} {
		t.Run(test.api, func(t *testing.T) {
			id := "api:decoding/" + test.api
			guardStep(t, g, id, "return", "", test.expression)
			if query(t, g, id).Incomplete {
				t.Fatalf("a typed constructor produced unresolved behavior: %+v", g.nodes[id].Steps)
			}
			guardStep(t, partial, id, "unknown", "", "raw SQL")
		})
	}
}

func TestUnannotatedTimeMemberDoesNotInventAClock(t *testing.T) {
	result, catalog := checkedGuardFixture(t, "clock", `val time = now()
api formatted(): String { return time.format("2006") }`)
	call := result.Files[0].APIs[0].Body.Stmts[0].(*ast.ReturnStmt).Value.(*ast.CallExpr)
	receiver := call.Func.(*ast.MemberExpr).Object
	if receiver.GetTypeTag() != "DateTime" {
		t.Fatalf("fixture did not resolve the project variable: %s", receiver.GetTypeTag())
	}
	const entry = "api:clock/formatted"
	for _, tag := range []string{"DateTime", ""} {
		receiver.SetTypeTag(tag)
		g := Build(result, catalog)
		requireUse(t, query(t, g, "global:clock/time"), entry, "read")
		for _, step := range g.nodes[entry].Steps {
			if step.Kind == "clock" || step.Kind == "check" || step.Kind == "unknown" {
				t.Fatalf("time.format is a DateTime method with receiver tag %q: %+v", tag, step)
			}
		}
	}
}

func TestClaimLookupDistinguishesInputAndMissingSubjectFields(t *testing.T) {
	result, catalog := checkedGuardFixture(t, "account", `
model User @noTime @withAuth(stores: [id, name], default: true) { id: Int @id name: String }
type Input { name: String }
api submitted(input: Input): String @auth { return input.name }
api current(): String @auth { return my.name }
`)
	g := Build(result, catalog)
	id := "api:account/submitted"
	if report := query(t, g, id); report.Incomplete || hasEntryUse(query(t, g, "User.name"), id, "identity-claim") {
		t.Fatalf("ordinary member was treated as a claim: %+v", report)
	}
	omitGuardFixtureField(t, result, "User", "name")
	g = Build(result, catalog)
	guardStep(t, g, "api:account/current", "unknown", "", "body claim source is unresolved: my.name")
	if !query(t, g, "api:account/current").Incomplete || query(t, g, id).Incomplete {
		t.Fatal("a missing claim should only affect the handler that reads it")
	}
}
