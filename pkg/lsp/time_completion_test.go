package lsp

import (
	"slices"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

func TestTimeCompletionHandlesIncompleteBindings(t *testing.T) {
	catalog := semantic.NewScope()
	catalog.Define(&semantic.Symbol{Name: "start", Kind: semantic.SymVariable, Type: &semantic.ResolvedType{Name: "DateTime", Kind: semantic.TypeDateTime}})
	scope := queryCompletionScope{doc: &Document{Result: &semantic.Result{Scope: catalog}}}
	if scope.timeCompletionNamedType("start", 100).name != "DateTime" {
		t.Fatal("missing global timestamp")
	}
	scope.listener = &ast.OnDecl{Params: []string{"start"}}
	if scope.timeCompletionNamedType("start", 100).name != "" {
		t.Fatal("listener argument did not shadow global timestamp")
	}
	scope.listener = nil
	clockCall := &ast.CallExpr{Func: &ast.MemberExpr{Object: &ast.Ident{Name: "time"}, Field: "now"}}
	typed := &ast.Ident{Name: "source"}
	typed.SetTypeTag("DateTime")
	if scope.timeCompletionValueType(typed).name != "DateTime" || scope.timeCompletionValueType(&ast.CallExpr{Func: typed}).name != "" {
		t.Fatal("type tag on value must not carry to arbitrary call")
	}
	for _, sample := range []struct {
		ref   *ast.TypeRef
		value ast.Expr
		want  string
	}{
		{&ast.TypeRef{Name: "String"}, typed, "String"},
		{nil, typed, "DateTime"},
		{nil, &ast.ObjectExpr{TypeName: "Clock"}, "Clock"},
		{nil, clockCall, "DateTime"},
	} {
		scope.body = &ast.Block{Stmts: []ast.Stmt{&ast.ValStmt{Name: "start", Type: sample.ref, Value: sample.value}}}
		if got := scope.timeCompletionNamedType("start", 100).name; got != sample.want {
			t.Errorf("%T local = %q, want %q", sample.value, got, sample.want)
		}
	}
	scope.params = []*ast.ParamDecl{{Name: "time"}}
	if scope.timeCompletionValueType(clockCall).name != "" {
		t.Fatal("a parameter named time must shadow the namespace")
	}
}

func TestTimeCompletionShadowsNamespaceWithObject(t *testing.T) {
	server, _ := newTestServer()
	clock := &semantic.ResolvedType{Name: "Clock", Fields: map[string]*semantic.FieldInfo{
		"zone": {Type: &semantic.ResolvedType{Name: "String"}},
	}}
	scope := queryCompletionScope{
		doc: &Document{Result: &semantic.Result{Types: map[string]*semantic.ResolvedType{"Clock": clock}},
			Tokens: []token.Token{{Type: token.Ident, Val: "time"}, {Type: token.Dot, Pos: token.Position{Offset: 50}}}},
		params: []*ast.ParamDecl{{Name: "time", Type: &ast.TypeRef{Name: "Clock"}}},
	}
	items, handled := server.timeMemberCompletions(scope, 1, nil, nil)
	if !handled || len(items) != 1 || items[0].Label != "zone" {
		t.Fatalf("missing Clock.zone completion, handled=%t items=%v", handled, items)
	}
}

func TestTimeCompletionPreservesReceiverTypes(t *testing.T) {
	for _, sample := range []struct {
		parameters, expression, present, absent string
	}{
		{"", "time.", "parse", "today"},
		{"time: Clock", "time.", "hour", "parse"},
		{"stamp: DateTime", "stamp.", "format", "split"},
		{"stamp: DateTime?", "stamp?.", "year", "split"},
		{"text: String", "text.", "split", "unix"},
		{"stamps: [DateTime]", "stamps.", "joinToString", "year"},
		{"n: Int", "n.", "milliseconds", "joinToString"},
		{"ns: [Int]", "ns.", "joinToString", "days"},
		{"", "7.", "days", "joinToString"},
		{"", "7.mi", "minutes", "joinToString"},
		{"", "7.5.", "", "seconds"},
		{"", "time.now().", "sub", "split"},
		{"", "today().", "format", "split"},
		{"stamp: DateTime", "stamp.add(1.days).", "year", "split"},
		{"", "(7).", "hours", "split"},
		{"", "now().", "format", "split"},
		{"stamp: DateTime", "(stamp.year).", "seconds", "format"},
		{"stamp: DateTime", "stamp.format(\"2006\").", "", "year"},
		{"stamp: DateTime", "stamp.add.", "", "year"},
		{"today: Clock", "today().", "", "format"},
	} {
		t.Run(sample.expression+sample.parameters, func(t *testing.T) {
			server, output := newTestServer()
			const uri = "file:///time_members.luxo"
			line := "  val item = " + sample.expression
			openDoc(server, output, uri, "type Clock { hour: Int }\napi probe("+sample.parameters+"): Int {\n"+line+"\n  return 0\n}")
			result := requestCompletion(server, output, uri, Position{Line: 2, Character: len(line)})
			if (sample.present != "" && !strings.Contains(result, `"label":"`+sample.present+`"`)) || strings.Contains(result, `"label":"`+sample.absent+`"`) {
				t.Fatalf("missing %q or offered %q in %s", sample.present, sample.absent, result)
			}
		})
	}
}

func TestNullableTimeMemberCompletions(t *testing.T) {
	for _, sample := range []struct {
		name, typ, body, label, signature string
	}{
		{"nullable date with dot", "DateTime?", "  val item = value.<cursor>", "year", ""},
		{"nullable integer with dot", "Int?", "  val item = value.<cursor>", "days", ""},
		{"nullable date statement with dot", "DateTime?", "  value.<cursor>", "year", ""},
		{"nullable integer return with dot", "Int?", "  return value.<cursor>", "days", ""},
		{"safe date property", "DateTime?", "  val item = value?.<cursor>", "year", "year: Int?"},
		{"safe date method", "DateTime?", "  val item = value?.<cursor>", "format", "format(layout: String): String?"},
		{"safe integer property", "Int?", "  val item = value?.<cursor>", "days", "days: Duration?"},
		{"redundant safe integer access", "Int", "  val item = value?.<cursor>", "days", "days: Duration?"},
		{"incomplete member after null check", "DateTime?", "  if value != null {\n    val item = value.<cursor>\n  }", "year", "year: Int"},
		{"complete member after null check", "DateTime?", "  if value != null {\n    val item = value.<cursor>year\n  }", "year", "year: Int"},
		{"integer after early guard", "Int?", "  value ?: throw error.NotFound\n  val item = value.<cursor>", "days", "days: Duration"},
		{"alias after null check", "DateTime?", "  if value != null {\n    val alias = value\n    val item = alias.<cursor>\n  }", "year", "year: Int"},
		{"shadow invalidates outer narrowing", "Int?", "  if value != null {\n    val value: Int? = null\n    val item = value.<cursor>\n  }", "days", ""},
		{"assignment invalidates narrowing", "DateTime?", "  var copy = value\n  if copy != null {\n    copy = null\n    val item = copy.<cursor>\n  }", "year", ""},
		{"safe chain with dot", "DateTime?", "  val item = (value?.year).<cursor>", "seconds", ""},
		{"safe chain with safe dot", "DateTime?", "  val item = (value?.year)?.<cursor>", "seconds", "seconds: Duration?"},
		{"safe call with dot", "DateTime?", "  val item = value?.add(1h).<cursor>", "year", ""},
		{"safe call with safe dot", "DateTime?", "  val item = value?.add(1h)?.<cursor>", "year", "year: Int?"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			server, doc, position := timeCompletionFixture(sample.typ, sample.body)
			items := server.getCompletions(doc, position)
			index := slices.IndexFunc(items, func(item CompletionItem) bool { return item.Label == sample.label })
			if sample.signature == "" {
				if index >= 0 {
					t.Fatalf("offered invalid access %q: %+v", sample.label, items[index])
				}
				return
			}
			if index < 0 {
				t.Fatalf("missing completion %q in %+v", sample.label, items)
			}
			signature, _, _ := strings.Cut(items[index].Detail, " — ")
			if signature != sample.signature {
				t.Fatalf("signature = %q, want %q", signature, sample.signature)
			}
		})
	}
}

func TestIntDurationCompletionRequiresReceiver(t *testing.T) {
	server, output := newTestServer()
	const uri = "file:///missing_receiver.luxo"
	openDoc(server, output, uri, ".")
	result := requestCompletion(server, output, uri, Position{Character: 1})
	if strings.Contains(result, `"label":"days"`) {
		t.Fatalf("offered integer units without a receiver: %s", result)
	}
}

func TestTimeCompletionUsesAnalyzedLambdaBindings(t *testing.T) {
	for _, sample := range []struct {
		name, source, label, signature string
	}{
		{"DateTime", `fn years(stamps: [DateTime]): [Int] {
  return stamps.map { stamp -> stamp.<cursor>year }
}`, "year", "year: Int"},
		{"safe DateTime", `fn years(stamps: [DateTime]): [Int] {
  return stamps.map { stamp -> stamp?.<cursor>year ?: 0 }
}`, "year", "year: Int?"},
		{"Int", `fn spans(values: [Int]): [Duration] {
  return values.map { count -> count.<cursor>seconds }
}`, "seconds", "seconds: Duration"},
		{"lambda shadows outer parameter", `fn years(stamp: String, stamps: [DateTime]): [Int] {
  return stamps.map { stamp -> stamp.<cursor>year }
}`, "year", "year: Int"},
		{"lambda shadows time namespace", `fn years(stamps: [DateTime]): [Int] {
  return stamps.map { time -> time.<cursor>year }
}`, "year", "year: Int"},
		{"lambda shadows type name", `fn years(stamps: [DateTime]): [Int] {
  return stamps.map { DateTime -> DateTime.<cursor>year }
}`, "year", "year: Int"},
		{"lambda shadows DateTime", `fn clean(stamp: DateTime, values: [String]): [String] {
  return values.map { stamp -> stamp.<cursor>trim() }
}`, "year", ""},
		{"bare name has no DateTime member", `fn year(): Int {
  return DateTime.<cursor>year
}`, "year", ""},
		{"bare name has no duration unit", `fn span(): Duration {
  return Int.<cursor>seconds
}`, "seconds", ""},
	} {
		t.Run(sample.name, func(t *testing.T) {
			server, output := newTestServer()
			const uri = "file:///time_lambda.luxo"
			head, tail, _ := strings.Cut(sample.source, "<cursor>")
			openDoc(server, output, uri, head+tail)
			position := Position{Line: strings.Count(head, "\n"), Character: len(head) - strings.LastIndexByte(head, '\n') - 1}
			items := server.getCompletions(server.docs.Get(uri), position)
			assertTimeCompletion(t, items, sample.label, sample.signature)
		})
	}
}

func TestTimeCompletionIgnoresGuardFromPreviousRevision(t *testing.T) {
	server, doc, position := timeCompletionFixture("DateTime?", "  if value != null {\n    val item = value.<cursor>year\n  }")
	assertTimeCompletion(t, server.getCompletions(doc, position), "year", "year: Int")

	pending := server.docs.Update(doc.URI, doc.Version+1, strings.Replace(doc.Content, "!= null", "== null", 1))
	assertTimeCompletion(t, server.getCompletions(pending, position), "year", "")
}

func assertTimeCompletion(t *testing.T, items []CompletionItem, label, signature string) {
	t.Helper()
	for _, item := range items {
		if item.Label != label {
			continue
		}
		if signature == "" {
			t.Fatalf("offered invalid access %q: %+v", label, item)
		}
		if actual, _, _ := strings.Cut(item.Detail, " — "); actual != signature {
			t.Fatalf("%q signature = %q, want %q", label, actual, signature)
		}
		return
	}
	if signature != "" {
		t.Fatalf("missing completion %q in %+v", label, items)
	}
}
