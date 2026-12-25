package lsp

import (
	"strings"
	"testing"
)

func TestProjectionNativeWarning(t *testing.T) {
	const source = `model Article @noTime { id: Int @id title: String body: String }
fn inspect(row: Article): Result<Int> @native
api probe(): Int {
  val row = Article.find(id: 1)
  return inspect(row)?
}
api constructed(): Int {
  val row = Article { id: 1, title: "Title", body: "Body" }
  val alias = row
  return inspect(alias)?
}
fn inspectRows(rows: [Article]): Result<Int> @native
api constructedList(): Int {
  val rows = [Article { id: 1, title: "Title", body: "Body" }]
  return inspectRows(rows)?
}`
	doc := NewDocumentStore().Open("file:///native.luxo", 1, source)
	issues := doc.Diagnostics()
	if len(issues) != 1 {
		t.Fatalf("expected a warning only for the queried model: %+v", issues)
	}
	issue := issues[0]
	if issue.Severity != 2 || issue.Range.Start.Line != 4 || !strings.Contains(issue.Message, "@native") ||
		!strings.Contains(issue.Message, "Article") || !strings.Contains(issue.Message, "inspect") || issue.Code != "semantic.native_model_read" {
		t.Fatalf("unexpected native call warning: %+v", issue)
	}
}

func TestProjectionVersionedEdit(t *testing.T) {
	const uri = "file:///automatic.luxo"
	const source = "model 记录 @noTime { id: Int @id }\r\napi items(): [记录] { /* 注释\r\n中文𝄞 */ return 记录.select(\r\n  ).all() }"
	server, output := newTestServer()
	initializeCodeActionClient(t, server, output, codeActionCapabilities, true)
	codeActionMessage(t, server, output, "textDocument/didOpen", DidOpenParams{TextDocument: TextDocumentItem{URI: uri, Version: 5, Text: source}}, false)
	var notification struct {
		Params struct{ Diagnostics []diagnosticProbe }
	}
	decodeCodeActionMessage(t, output, &notification)
	issues := notification.Params.Diagnostics
	if len(issues) != 1 || issues[0].Code != "semantic.removed_select" {
		t.Fatalf("unexpected issues: %v", issues)
	}
	issue := issues[0]
	actions := requestCodeActions(t, server, output, uri, issue.Range, []any{issue}, nil)
	if len(actions) != 1 || len(actions[0].Edit.DocumentChanges) != 1 {
		t.Fatalf("missing quick fix: %+v", actions)
	}
	change := actions[0].Edit.DocumentChanges[0]
	if change.TextDocument.Version != 5 || len(change.Edits) != 1 || change.Edits[0].NewText != "" {
		t.Fatalf("unexpected change: %+v", change)
	}
	selection := change.Edits[0].Range
	start, validStart := cursorAt(source, selection.Start)
	end, validEnd := cursorAt(source, selection.End)
	if !validStart || !validEnd || source[start.offset:end.offset] != ".select(\r\n  )" {
		t.Fatalf("unexpected edit range: %+v", selection)
	}
	fixed := source[:start.offset] + change.Edits[0].NewText + source[end.offset:]
	if issues := NewDocumentStore().Open(uri, 6, fixed).Diagnostics(); len(issues) != 0 {
		t.Fatalf("applying the edit did not fix the query: %+v", issues)
	}
	revised := strings.Replace(source, "中文𝄞", "文中𝄞", 1)
	server.docs.Update(uri, 6, revised)
	if actions := requestCodeActions(t, server, output, uri, issue.Range, []any{issue}, nil); len(actions) != 0 {
		t.Fatalf("stale actions before reanalysis: %+v", actions)
	}
	server.docs.analyzeAll()
	if actions := requestCodeActions(t, server, output, uri, issue.Range, []any{issue}, nil); len(actions) != 0 {
		t.Fatalf("stale actions after reanalysis: %+v", actions)
	}
}

func TestProjectionContextualGroupedHover(t *testing.T) {
	const source = `model Item @noTime { id: Int @id select: String }
type Summary { total: Int }
api grouped(): [Summary] {
  return Item.groupBy { it.id }. select { Summary { total: it.count() } }
}
api legacy(): [Item] { return Item.select().all() }
api field(row: Item): String { return row.select }
api unrelated(text: String): String { return text.select() }`
	server, output := newTestServer()
	const uri = "file:///grouped-hover.luxo"
	openDoc(server, output, uri, source)
	for _, test := range []struct {
		line int
		want bool
	}{{3, true}, {5, false}, {6, false}, {7, false}} {
		output.Reset()
		pos := Position{Line: test.line, Character: strings.Index(strings.Split(source, "\n")[test.line], "select") + 2}
		got := requestHover(server, output, uri, pos)
		if strings.Contains(got, "Grouped projection") != test.want {
			t.Fatalf("line %d grouped projection hover = %s, want %t", test.line+1, got, test.want)
		}
	}
}

func TestProjectionHoverPreservesStandaloneSelectFunction(t *testing.T) {
	const source = "fn select(value: Int): Int { return value }\napi probe(): Int { return select(1) }"
	const uri = "file:///standalone-select-hover.luxo"
	server, output := newTestServer()
	openDoc(server, output, uri, source)
	line := strings.SplitN(source, "\n", 2)[1]
	pos := Position{Line: 1, Character: strings.Index(line, "select") + 2}
	if got := requestHover(server, output, uri, pos); !strings.Contains(got, "fn select: Int") {
		t.Fatalf("standalone function hover: %s", got)
	}
}

func TestProjectionHoverRequiresParsedSource(t *testing.T) {
	doc := &Document{Content: "select"}
	if got := groupedSelectHover(doc, Position{}); got != "" {
		t.Fatalf("grouped projection hover without a parsed file: %s", got)
	}
}

func TestProjectionGroupedCompletionAfterWhitespace(t *testing.T) {
	const prefix = "model 记录 @noTime { id: Int @id } type Summary { total: Int } fn group() { /* 中文𝄞 */ "
	for _, source := range []string{
		"记录.groupBy { it.id }. se|lect { Summary { total: it.count() } } }",
		"记录.groupBy { it.id }.\r\n  | }",
	} {
		server, doc, pos := relationFixture(t, prefix+source)
		checkQueryCompletionLabels(t, server.getCompletions(doc, pos), []string{"select"}, []string{"all", "sealed"})
	}
}

func TestProjectionDoesNotCompleteShadowedGroupedReceiver(t *testing.T) {
	const prefix = "model Record @noTime { id: Int @id } "
	for _, source := range []string{
		"fn edit() { for Record in 1..2 { Record.groupBy { it.id }.| } }",
		"fn edit() { [1].map { Record -> Record.groupBy { it.id }.| } }",
		"fn edit() { [1].map { Record -> if true { Record.groupBy { it.id }.| } } }",
	} {
		server, doc, pos := relationFixture(t, prefix+source)
		checkQueryCompletionLabels(t, server.getCompletions(doc, pos), nil, []string{"select"})
	}
}

func TestProjectionOffersOnlyGroupedSelectMethod(t *testing.T) {
	for _, test := range []struct {
		prefix, expression string
		grouped            bool
	}{
		{"", "Item.groupBy { it.id }.", true},
		{"val query = Item.where() ", "query.groupBy { it.id }.", true},
		{"val grouped = Item.groupBy { it.id } ", "grouped.", false},
	} {
		t.Run(test.expression, func(t *testing.T) {
			server, output := newTestServer()
			const uri = "file:///grouped-completion.luxo"
			const source = "model Item @noTime { id: Int @id }\napi probe() {\n"
			line := "  " + test.prefix + test.expression
			openDoc(server, output, uri, source+line+"\n}")
			result := requestCompletion(server, output, uri, Position{Line: 2, Character: len(line)})
			if strings.Contains(result, `"label":"select"`) != test.grouped ||
				test.grouped && strings.Contains(result, `"label":"all"`) {
				t.Fatalf("grouped projection completion: %s", result)
			}
		})
	}
}

func TestProjectionGroupedCompletionRespectsCollectionLambda(t *testing.T) {
	const definitions = "model Item @noTime { id: Int @id } type Summary { total: Int } "
	const group = "Item.groupBy { it.id }."
	const projection = "select { Summary { total: it.count() } }"
	for _, test := range []struct {
		name, before, after string
		allowed             bool
	}{
		{"literal receiver", "fn probe() { [1].map { _ -> ", "| } }", false},
		{"parameter receiver", "fn probe(rows: [Int]) { rows.forEach { _ -> ", "| } }", false},
		{"nested branch", "fn probe() { [1].forEach { _ -> when { true -> { ", "| } else -> {} } } }", false},
		{"async", "fn probe() { async { ", "| } }", true},
		{"when branch", "fn probe() { when { true -> { ", "| } else -> {} } }", true},
		{"after lambda", "fn probe() { [1].forEach { it } ", "| }", true},
		{"collection receiver", "fn retain(rows: [Summary]): [Summary] { return rows } fn probe() { retain(", "|" + projection + ").forEach { it.total } }", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, doc, pos := relationFixture(t, definitions+test.before+group+test.after)
			if test.allowed {
				checkQueryCompletionLabels(t, server.getCompletions(doc, pos), []string{"select"}, nil)
			} else {
				checkQueryCompletionLabels(t, server.getCompletions(doc, pos), nil, []string{"select"})
			}
		})
	}
	source := definitions + "fn probe() { [1].forEach { _ -> " + group + "|" + projection + " } }"
	server, doc, pos := relationFixture(t, source)
	if issues := doc.Diagnostics(); len(issues) == 0 || !strings.Contains(issues[0].Message, "inside collection lambda") {
		t.Fatalf("expected a collection lambda diagnostic, got %+v", issues)
	}
	checkQueryCompletionLabels(t, server.getCompletions(doc, pos), nil, []string{"select"})
	if got := server.resolveHover(doc, "select", pos); strings.Contains(got, "Grouped projection") {
		t.Fatalf("forbidden grouped select hover = %q", got)
	}
}
