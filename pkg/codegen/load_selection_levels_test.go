package codegen

import (
	"slices"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
)

func analyzeQueryWritebacks(result *semantic.Result, models map[string]*ast.ModelDecl, functions map[string]*ast.FnDecl) *loadWritebacks {
	return (generationTypes{models: models}).analyzeQueryWritebacks(result, functions)
}

const projectionPhaseOrderFixture = `
fn phaseRead(holder: Holder): Int { return holder.article?.id ?: 0 }
fn phaseReadOther(holder: Holder): Int { return holder.other?.id ?: 0 }
fn phaseReadComplex(holder: Holder): Int { return (holder.article?.id ?: 0) + 1 }
fn phaseReadLocal(holder: Holder): Int {
  val article = holder.article
  return article?.id ?: 0
}
fn phaseDiagnostic(holder: Holder): Int {
  holder.d
  return holder.article?.id ?: 0
}
fn phaseAsync(holder: Holder): Int {
  async { val _ = holder.article?.id }
  return holder.article?.id ?: 0
}
fn phaseNoModel(value: Int): Int { return value }
fn phaseReadConstant(holder: Holder): Int { return 1 }
fn phaseReadVariadic(holder: Holder, ...extra: Int): Int { return holder.article?.id ?: 0 }
fn phaseWrite(holder: Holder, articleID: Int = 2): Int {
  holder.article = Article.find(id: articleID)
  return articleID
}
fn phaseWriteFrom(holder: Holder, source: Holder): Int {
  holder.article = source.article
  return holder.id
}
fn phaseReceive(holder: Holder, gate: Channel<Int>): Int {
  val _ = <-gate
  return holder.article?.id ?: 0
}
fn phaseSend(holder: Holder, gate: Channel<Int>): Int {
  val id = phaseWrite(holder, 2)
  gate <- id
  return id
}
`

func TestProjectionAwaitPhaseOrdering(t *testing.T) {
	for _, test := range []struct {
		name   string
		tasks  string
		first  int
		replay bool
	}{
		{"declarations", "val _ = phaseRead(holder) phaseReadOther(holder) phaseWrite(holder, 2)", -1, false},
		{"same_binding_named_parameters", "phaseRead(holder) phaseWrite(articleID: 2, holder: holder)", -1, false},
		{"other_field_same_binding", "phaseReadOther(holder) phaseWrite(holder, 2)", -1, false},
		{"different_binding", "phaseRead(other) phaseWrite(holder, 2)", 1, false},
		{"complex_reader", "phaseReadComplex(holder) phaseWrite(holder, 2)", -1, false},
		{"local_binding", "phaseReadLocal(holder) phaseWrite(holder, 2)", -1, false},
		{"diagnostic", "phaseDiagnostic(holder) phaseWrite(holder, 2)", 1, false},
		{"detached", "phaseAsync(holder) phaseWrite(holder, 2)", 1, false},
		{"literal_reader", "1 phaseWrite(holder, 2)", 1, false},
		{"leading_literal", "val _ = 1 phaseRead(holder) phaseWrite(holder, 2)", -1, false},
		{"trailing_literal", "phaseRead(holder) phaseWrite(holder, 2) val _ = 1", -1, false},
		{"trailing_reader", "phaseRead(holder) phaseWrite(holder, 2) val _ = phaseReadOther(holder)", -1, false},
		{"preceding_handoff", "val _ = 1 phaseReceive(holder, gate) phaseSend(holder, gate)", -1, true},
		{"argument_access", "phaseRead(holder) phaseWrite(holder, holder.id)", 1, false},
		{"no_model", "phaseNoModel(1) phaseWrite(holder, 2)", 1, false},
		{"reader_without_model_access", "phaseReadConstant(holder) phaseWrite(holder, 2)", 1, false},
		{"omitted_default_argument", "phaseRead(holder) phaseWrite(holder)", 1, false},
		{"variadic_argument", "phaseReadVariadic(holder, 1) phaseWrite(holder, 2)", 1, false},
		{"multiple_model_arguments", "phaseRead(holder) phaseWriteFrom(holder, other)", 1, false},
		{"channel_handoff", "phaseReceive(holder, gate) phaseSend(holder, gate)", 1, false},
		{"direct_slot_write", `phaseRead(holder) when {
  true -> {
    holder.article = null
    1
  }
  else -> 0
}`, -1, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := writebackClientModels + projectionPhaseOrderFixture + `
fn phaseProbe(holder: Holder, other: Holder, gate: Channel<Int>): Int {
  val (left, right) = await { ` + test.tasks + ` }
  return left + right
}
`
			input := analyzePermissionFixture(t, source)
			if len(input.Errors) != 0 {
				t.Fatal(input.Errors)
			}
			models, _ := collectInferredAPIs(input)
			functions := collectFunctionDeclarations(input)
			body := functions["phaseProbe"].Body.Stmts[0].(*ast.ValStmt).Value.(*ast.AwaitExpr).Body
			effects, _ := queryWritebackFunctions(functions, models, usesStructuredChannels(input))
			analysis := loadDemandAnalysis{
				models: models, functions: functions, awaitTypes: generationTypes{models: models}, objectStorage: true, storageWrites: true,
				writebacks: &loadWritebacks{effects: effects},
				scopes: []map[string][]loadOrigin{{
					"holder": {loadObjectOrigin(newLoadObject(nil))},
					"other":  {loadObjectOrigin(newLoadObject(nil))},
				}},
			}
			first, replay := analysis.awaitOrder(body)
			if first != test.first || replay != test.replay {
				t.Fatalf("awaitOrder = (%d, %v), want (%d, %v)", first, replay, test.first, test.replay)
			}
			analysis.writebacks = nil
			if first, replay := analysis.awaitOrder(body); first != -1 || !replay {
				t.Fatalf("awaitOrder without summaries = (%d, %v), want (-1, true)", first, replay)
			}
		})
	}
}

func TestProjectionEndsAtDefiniteAwaitExit(t *testing.T) {
	for _, test := range []struct {
		name string
		body string
		path []string
	}{
		{"return", `
  await {
    val row = Article.find(id: 1)
    return row.id
    val _ = row.author?.publisher?.name
  }
  val unreachable = Article.find(id: 2)
  return unreachable.id
`, []string{"id"}},
		{"throw", `
  await {
    val row = Article.find(id: 1)
    val _ = row.id
    throw error.NotFound
    val _ = row.author?.publisher?.name
  }
  val unreachable = Article.find(id: 2)
  return unreachable.id
`, []string{"id"}},
		{"value_await", `
  val row = Article.find(id: 1)
  val result = await {
    return row.id
    row.author?.publisher?.id ?: 0
  }
  val unreachable = Article.find(id: 2)
  return result + unreachable.id
`, []string{"id"}},
		{"conditional_exit", `
  await {
    val row = Article.find(id: 1)
    if stop { return row.id }
    return row.author?.publisher?.id ?: 0
  }
  return 0
`, []string{"author", "publisher", "id"}},
		{"implicit_return", `
  val row = Article.find(id: 1)
  row.author?.publisher?.id ?: 0
`, []string{"author", "publisher", "id"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := analyzePermissionFixture(t, writebackClientModels+"\napi phaseProjection(stop: Boolean): Int {"+test.body+"}\n")
			if len(input.Errors) != 0 {
				t.Fatal(input.Errors)
			}
			models, _ := collectInferredAPIs(input)
			apis := input.Files[0].APIs
			api := apis[len(apis)-1]
			queries := analyzeQueryDemand(api.Body, api.ReturnType, models, collectFunctionDeclarations(input), api.Params...)
			if len(queries) != 1 {
				t.Fatalf("got %d projected queries, want 1", len(queries))
			}
			for _, demand := range queries {
				paths := pruneSelectionPrefixes(demand.paths)
				if !slices.ContainsFunc(paths, func(path []string) bool { return slices.Equal(path, test.path) }) {
					t.Fatalf("query paths %v omit %v", paths, test.path)
				}
				if len(test.path) == 1 && !slices.EqualFunc(paths, [][]string{test.path}, slices.Equal[[]string]) {
					t.Fatalf("query paths %v include a read after the exit", paths)
				}
			}
		})
	}
}

func TestProjectionAwaitCaptureSharedInitialSlots(t *testing.T) {
	left, right := newLoadObject(nil), newLoadObject(nil)
	initial := left.initialFields()
	right.initial = initial
	original := &loadDemand{model: "Article"}
	initial.set("article", []loadOrigin{{demand: original}})

	frozen := newLoadCapture().origins([]loadOrigin{loadObjectOrigin(left), loadObjectOrigin(right)})
	first, second := frozen[0].demand.object, frozen[1].demand.object
	if first == second || first.initial != second.initial || first.initial == initial {
		t.Fatal("snapshot must keep the shared initial slots private to the copied objects")
	}
	initial.set("article", nil)
	slot := second.initial.values("article")
	if len(slot) != 1 || slot[0].demand != original {
		t.Fatalf("snapshot lost the original query origin: %v", slot)
	}
}

func TestProjectionAwaitBindingIdentity(t *testing.T) {
	parameter, alias := &ast.Ident{Name: "holder"}, &ast.Ident{Name: "other"}
	parameter.SetTypeTag("Holder")
	alias.SetTypeTag("Holder")
	frame := &writebackInvocation{fn: &ast.FnDecl{Params: []*ast.ParamDecl{{Name: parameter.Name}}}}
	slot := loadObjectOrigin(newLoadObject(nil))
	outer := map[string][]loadOrigin{parameter.Name: {slot}}
	inner := map[string][]loadOrigin{alias.Name: {slot}}
	analysis := loadDemandAnalysis{
		writebacks: &loadWritebacks{calls: &writebackCalls{current: frame}},
		scopes:     []map[string][]loadOrigin{outer, inner},
	}
	if !analysis.sameAwaitModelBinding(alias, parameter) || !analysis.sameAwaitModelBinding(parameter, alias) {
		t.Fatal("expected a pointer alias of the parameter to preserve ordering in both directions")
	}
	inner[parameter.Name] = []loadOrigin{slot}
	if analysis.sameAwaitModelBinding(alias, parameter) {
		t.Fatal("a shadowing local cannot prove pointer identity")
	}
	delete(inner, parameter.Name)
	alias.SetTypeTag("Other")
	if analysis.sameAwaitModelBinding(parameter, alias) {
		t.Fatal("different model types cannot identify the same parameter")
	}
	alias.SetTypeTag("Holder")
	for _, origins := range [][]loadOrigin{nil, {slot, slot}, {{demand: &loadDemand{model: "Holder"}}}} {
		inner[alias.Name] = origins
		if analysis.sameAwaitModelBinding(alias, parameter) || analysis.sameAwaitModelBinding(parameter, alias) {
			t.Fatalf("binding with no single object accepted as a pointer alias: %v", origins)
		}
	}
}

func TestProjectionEndsOnlyWithABlock(t *testing.T) {
	if projectionEndsBlock(&ast.ExprStmt{Expr: &ast.AwaitExpr{}}) {
		t.Fatal("an await without a block cannot prove an exit")
	}
}
