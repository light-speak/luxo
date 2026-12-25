package compilerdiag

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

const samplePath = "origin/shop.luxo"

func inspectSample(text string) []Issue {
	tokens, errs := lexer.New(text, samplePath).Tokenize()
	file, parseErrs := parser.New(tokens).Parse(samplePath)
	if len(errs)+len(parseErrs) > 0 {
		return ForFile(text, samplePath, tokens, errs, parseErrs, nil)
	}
	return ForFile(text, samplePath, tokens, nil, nil, semantic.AnalyzeModules([]*ast.File{file}))
}

func TestQuickFixOnlyForIllegalWidthVariants(t *testing.T) {
	const prefix = "// ：，\r\n/* 语𝄞 */ api lookup(id"
	const rest = " Int): Int { return id }"
	issues := inspectSample(prefix + "：" + rest)
	if len(issues) == 0 {
		t.Fatal("expected diagnostic")
	}
	first := issues[0]
	if first.Code != "lexer.fullwidth" || first.Source != "luxo/lexer" || first.File != samplePath || first.Fix == nil || first.Fix.NewText != ":" || first.Fix.Title == "" || first.Severity != "error" {
		t.Fatalf("%+v", first)
	}
	// U+1D11E occupies two UTF-16 code units.
	want := Range{Start: Position{1, 23}, End: Position{1, 24}}
	if first.Range != want {
		t.Fatalf("position %+v want %+v", first.Range, want)
	}
	if fixed := inspectSample(prefix + first.Fix.NewText + rest); len(fixed) != 0 {
		t.Fatal(fixed)
	}
	if issues := inspectSample(`api sample: String { return "：，" }`); len(issues) != 0 {
		t.Fatalf("string: %+v", issues)
	}
	for _, v := range []string{"&", "|", "$", "、"} {
		issues := inspectSample(v)
		if len(issues) == 0 || issues[0].Fix != nil || issues[0].Code != "lexer.invalid" {
			t.Fatalf("ambiguous %q: %+v", v, issues)
		}
	}
}

func TestDiagnosticScopeAndHints(t *testing.T) {
	text := "api lookup(orderId: Strng): Int { return 1 }"
	pos := token.Position{Line: 1, Col: 12, Offset: 11, File: samplePath}
	tokens, _ := lexer.New(text, samplePath).Tokenize()
	other := token.Position{File: "origin/other.luxo"}
	file, parseErrors := parser.New(tokens).Parse(samplePath)
	if len(parseErrors) != 0 {
		t.Fatal(parseErrors)
	}
	result := semantic.AnalyzeModules([]*ast.File{file})
	result.Errors = append(result.Errors, semantic.Error{Pos: other})
	result.Warnings = []semantic.Warning{{Pos: other}, {Pos: pos, Message: "unused", NameLen: 7, Kind: semantic.WarningUnusedVariable}}
	issues := ForFile(text, samplePath, tokens, nil, nil, result)
	if len(issues) != 2 {
		t.Fatal(issues)
	}
	if d := issues[0]; d.Fix != nil || d.Suggestion != "did you mean 'String'?" || !strings.Contains(d.Message, "unknown type") ||
		d.Range.Start.Character != 20 || d.Range.End.Character != 25 {
		t.Fatalf("%+v", d)
	}
	if d := issues[1]; d.Severity != "warning" || d.Range.Start.Character != 11 || d.Range.End.Character != 18 || d.Code != "semantic.unused_variable" {
		t.Fatalf("%+v", d)
	}
	raw, err := json.Marshal(issues)
	if err != nil || strings.Contains(string(raw), `"fix"`) || !strings.Contains(string(raw), `"character":18`) {
		t.Fatalf("%s %v", raw, err)
	}
}

func TestParserAndGlobalErrors(t *testing.T) {
	issues := inspectSample("fn broken(")
	if len(issues) == 0 || issues[0].Code != "parser.syntax" || issues[0].Fix != nil {
		t.Fatalf("%+v", issues)
	}
	r := &semantic.Result{Errors: []semantic.Error{{Message: "project policy"}}}
	items := ForFile("", samplePath, nil, nil, nil, r)
	if len(items) != 1 || items[0].File != "" || items[0].Range != (Range{}) || items[0].Fix != nil {
		t.Fatal(items)
	}
}
func TestSemanticCodesAndRanges(t *testing.T) {
	for _, sample := range []struct{ text, name, code string }{
		{"api lookup(value: Missing): Int { return 1 }", "Missing", "semantic.unknown_type"},
		{"api lookup(): Int { return missing }", "missing", "semantic.undefined_name"},
		{"model Item @noTime { id: Int @id }\nfn read(item: Item): Int { return item.   ids }", "ids", "semantic.unknown_field"},
		{"api read(): String { return crypto.  encrypt() }", "encrypt", "semantic.unknown_field"},
		{"fn read(): Int { val unused = 1 return 20 }", "unused", "semantic.unused_variable"},
	} {
		issues := inspectSample(sample.text)
		if len(issues) == 0 {
			t.Fatalf("silent: %q", sample.text)
		}
		d := issues[0]
		offset := strings.LastIndex(sample.text, sample.name)
		line := sample.text[:offset]
		want := UTF16Length(line[strings.LastIndexByte(line, '\n')+1:])
		if d.Code != sample.code || d.Range.Start.Character != want || d.Range.End.Character != want+len(sample.name) || d.Fix != nil {
			t.Errorf("%q wanted %s @%d, got %+v", sample.text, sample.code, want, d)
		}
	}
}

func TestDiagnosticsWithoutTokenAndBadRanges(t *testing.T) {
	text := "a\n𝄞a"
	pos := token.Position{Line: 2, Col: 1, Offset: 2, File: samplePath}
	issues := ForFile(text, samplePath, nil, []lexer.Error{{Pos: pos}}, nil, nil)
	if len(issues) != 1 || issues[0].Fix != nil || issues[0].Range.End.Character != 2 {
		t.Fatal(issues)
	}
	for _, offset := range []int{-1, 0, 999} {
		pos.Offset = offset
		pos.Col = 7
		if r := Span(text, pos, 77); r.Start != (Position{1, 6}) || r.End != r.Start {
			t.Fatal(r)
		}
	}
	pos.Offset = len(text)
	if r := Span(text, pos, 10); r.End != (Position{1, 3}) {
		t.Fatal(r)
	}
}

func BenchmarkForFile(b *testing.B) {
	for _, name := range []string{"Valid", "Warning", "Error", "Correction"} {
		b.Run(name, func(b *testing.B) {
			text := "api lookup(id: Int): Int { return id }"
			input := &semantic.Result{}
			tokens, _ := lexer.New(text, samplePath).Tokenize()
			var lexErrs []lexer.Error
			switch name {
			case "Warning":
				input.Warnings = []semantic.Warning{{Pos: tokens[1].Pos, NameLen: 6, Kind: semantic.WarningUnusedVariable, Message: "warning"}}
			case "Error":
				input.Errors = []semantic.Error{{Pos: tokens[1].Pos, Message: "error"}}
			case "Correction":
				text = "api lookup(id： Int): Int { return id }"
				tokens, lexErrs = lexer.New(text, samplePath).Tokenize()
			}
			b.ReportAllocs()
			for b.Loop() {
				_ = ForFile(text, samplePath, tokens, lexErrs, nil, input)
			}
		})
	}
}
func TestTypeReferenceIsReportedOncePerSite(t *testing.T) {
	for _, sample := range []struct {
		body  string
		count int
	}{
		{"api describe(prefix: String = \"中文🙂\", payload: TypoType): Int { return 1 }", 1},
		{"api describe(payload: [TypoType], other: TypoType): Int { return 1 }", 2},
		{"error Rejected(\n  value: TypoType\n) { code: 422 message: \"error.rejected\" }", 1},
	} {
		issues := inspectSample(sample.body)
		if len(issues) != sample.count {
			t.Errorf("%s: %+v", sample.body, issues)
			continue
		}
		names := strings.Split(sample.body, "TypoType")
		for i, d := range issues {
			prefix := strings.Join(names[:i+1], "TypoType")
			offset := UTF16Length(prefix[strings.LastIndexByte(prefix, '\n')+1:])
			if d.Code != "semantic.unknown_type" || d.Range.Start.Character != offset || d.Range.End.Character != offset+8 {
				t.Errorf("%s: %+v", sample.body, d)
			}
		}
	}
}

func TestPunctuationEdits(t *testing.T) {
	for _, full := range "，：（）｛｝［］＠" {
		issues := inspectSample(string(full))
		if len(issues) == 0 || issues[0].Fix == nil || issues[0].Fix.NewText != string(full-0xfee0) {
			t.Fatalf("fullwidth %q: %+v", full, issues)
		}
	}
}

func TestRelationAndGuardDiagnostics(t *testing.T) {
	const profile = "model User @noTime {\n id: Int @id\n memberships: [Membership]\n teams: [Team] @via(PATH)\n}\n" +
		"model Membership @noTime { id: Int @id userId: Int teamId: Int team: Team }\n" +
		"model Team @noTime { id: Int @id }\n"
	for _, tc := range []struct {
		name, text, token, code string
	}{
		{"implicit local key", "model User { teams: [Team] @by(远端) }", "远端", "parser.by_implicit_local"},
		{"invalid mapping", "model User { teams: [Team] @by(local -> 42) }", "42", "parser.by_invalid_mapping"},
		{"missing collection", strings.Replace(profile, "PATH", "𐐀集.team", 1), "𐐀集", "semantic.via_collection"},
		{"missing member", strings.Replace(profile, "PATH", "memberships.\r\n  𐐀组", 1), "𐐀组", "semantic.via_member"},
		{"commented member", strings.Replace(profile, "PATH", "memberships. /* target */ // note\r\n  𐐀组", 1), "𐐀组", "semantic.via_member"},
		{"removed operator", "api test(blocked: Boolean) { /*🙂*/ blocked !: throw Denied }", "!:", "parser.removed_bang_elvis"},
		{"ambiguous left association", "api test(flag: Boolean, maybe: Boolean?): Boolean { val label = \"🙂\" return flag && maybe ?: true }", "?:", "parser.elvis_grouping"},
		{"ambiguous right comparison", "api test(maybe: Int?): Boolean { return maybe ?: 0 > 1 }", "?:", "parser.elvis_grouping"},
		{"non-null Boolean guard", "error Denied {code: 403 message: \"error.denied\"}\napi test(allowed: Boolean): Boolean { val label = \"🙂\" return allowed ?: throw Denied }", "?:", "semantic.removed_boolean_elvis_guard"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := expectSourceIssue(t, tc.text, tc.code, tc.token)
			if item.Fix != nil {
				t.Fatalf("ambiguous syntax yielded a shortcut: %+v", item)
			}
		})
	}
}

func TestLegacyByFixPreservesKeyRoles(t *testing.T) {
	const before = "model User @noTime {\n id: Int @id\n 𐐀键: String\n 𐐀关联: [Team] @by("
	const arguments = "远端,\r\n   𐐀键"
	const after = ")\n}\nmodel Team @noTime { id: Int @id 远端: String }\n"
	item := expectSourceIssue(t, before+arguments+after, "parser.by_legacy_order", arguments)
	if item.Fix == nil || item.Fix.NewText != "𐐀键 -> 远端" {
		t.Fatalf("incorrect mapping fix: %+v", item)
	}
	if repaired := inspectSample(before + item.Fix.NewText + after); len(repaired) != 0 {
		t.Fatalf("generated a malformed mapping: %+v", repaired)
	}
	for _, bad := range []string{"远端, /* keep */ 𐐀键", "远端, 𐐀键, extra", "远端, 42", "远端, true"} {
		item := expectSourceIssue(t, before+bad+after, "parser.by_legacy_order", ",")
		if item.Fix != nil {
			t.Fatalf("ambiguous %q yielded a fix: %+v", bad, item)
		}
	}
}

func TestLegacyByFixRequiresModelFieldContext(t *testing.T) {
	for _, text := range []string{
		"model User @by(remote, local) {}",
		"model User { fields: [Team] /* unrelated placement */ @by(remote, local) }",
		"type Result { fields: [Team] @by(remote, local) }",
	} {
		item := expectSourceIssue(t, text, "parser.by_legacy_order", ",")
		if item.Fix != nil {
			t.Fatalf("unproven relation field yielded an edit: %+v", item)
		}
	}
}

func TestLegacyByFixDoesNotReuseStaleTokens(t *testing.T) {
	const text = "model User { teams: [Team] @by(remote, local) }"
	tokens, lexErrs := lexer.New(text, samplePath).Tokenize()
	_, parserErrs := parser.New(tokens).Parse(samplePath)
	if len(lexErrs) != 0 || len(parserErrs) != 1 {
		t.Fatalf("test expected a syntactically recognized mapping: %v / %v", lexErrs, parserErrs)
	}
	for _, tc := range []struct {
		text   string
		tokens []token.Token
	}{
		{strings.Replace(text, "remote", "target", 1), tokens},
		{text, nil},
	} {
		issues := ForFile(tc.text, samplePath, tc.tokens, nil, parserErrs, nil)
		if len(issues) != 1 || issues[0].Fix != nil || issues[0].Code != parser.ByLegacyOrderCode {
			t.Fatalf("stale tokens yielded a fix: %+v", issues)
		}
	}
}

func expectSourceIssue(t *testing.T, text, code, selected string) Issue {
	t.Helper()
	for _, item := range inspectSample(text) {
		if item.Code != code {
			continue
		}
		offset := strings.Index(text, selected)
		if offset < 0 {
			t.Fatalf("test source did not contain %q", selected)
		}
		position := func(end int) Position {
			prefix := text[:end]
			return Position{strings.Count(prefix, "\n"), UTF16Length(prefix[strings.LastIndexByte(prefix, '\n')+1:])}
		}
		want := Range{Start: position(offset), End: position(offset + len(selected))}
		if item.Range != want {
			t.Fatalf("%s selected %+v, want %+v", code, item.Range, want)
		}
		return item
	}
	t.Fatalf("missing %s in %+v", code, inspectSample(text))
	return Issue{}
}

func TestAutomaticProjectionFix(t *testing.T) {
	const prefix = "model Note @noTime { id: Int @id name: String }\napi list(): [Note] { /* 辅助 */ return Note"
	const suffix = ".all() }"
	for _, chain := range []string{".select()", ".select (\r\n )"} {
		issue := expectSourceIssue(t, prefix+chain+suffix, semantic.RemovedSelectCode, chain)
		if issue.Fix == nil || issue.Fix.NewText != "" {
			t.Fatalf("missing safe deletion: %+v", issue)
		}
		if items := inspectSample(prefix + issue.Fix.NewText + suffix); len(items) != 0 {
			t.Fatal(items)
		}
	}
	for _, chain := range []string{".select(name)", ".select(fields: name)", ".select(/* keep */)", ".select() /* keep */"} {
		issues := inspectSample(prefix + chain + suffix)
		if len(issues) == 0 {
			t.Fatalf("missing diagnostic for %s", chain)
		}
		for _, item := range issues {
			if item.Fix != nil {
				t.Fatalf("dropped argument or comment in %s: %+v", chain, item.Fix)
			}
		}
		if (chain == ".select(name)" || chain == ".select(fields: name)") && issues[0].Code != semantic.RemovedSelectCode {
			t.Fatalf("unsafe edit for %s: %+v", chain, issues)
		}
	}
	const standalone = "model Note @noTime { id: Int @id } api list(): [Note] { val q = Note.select() return q.all() }"
	if issues := inspectSample(standalone); len(issues) != 1 || issues[0].Fix != nil {
		t.Fatalf("ambiguous builder edit: %+v", issues)
	}
}

func TestAutomaticProjectionFixRequiresCompatibleChain(t *testing.T) {
	const model = "model Note @noTime { id: Int @id name: String }\n"
	for _, tail := range []string{"delete()", "update(name: \"changed\")", "name", "unknown()", "sum(id)", "avg(id)", "min(id)", "max(id)", "paginate()"} {
		t.Run(tail, func(t *testing.T) {
			issues := inspectSample(model + "api probe() { Note.select()." + tail + " }")
			for _, issue := range issues {
				if issue.Code == semantic.RemovedSelectCode {
					if issue.Fix != nil {
						t.Fatalf("deletion can change query semantics before %s: %+v", tail, issue.Fix)
					}
					return
				}
			}
			t.Fatalf("missing migration diagnostic: %+v", issues)
		})
	}
}

func TestAutomaticProjectionFixRequiresCurrentTokens(t *testing.T) {
	const text = "model M @noTime {id: Int @id} api rows(): [M] { return M.select().all() }"
	tokens, _ := lexer.New(text, samplePath).Tokenize()
	pos := tokens[0].Pos
	for _, tok := range tokens {
		if tok.Type == token.Dot {
			pos = tok.Pos
			break
		}
	}
	for _, s := range []sourceFile{{text: text}, {text: strings.Replace(text, "select", "marked", 1), tokens: tokens}} {
		var issue Issue
		s.removedSelectFix(pos, &issue)
		if issue.Fix != nil {
			t.Fatal("stale tokens produced a deletion")
		}
	}
}

func TestNativeWarningIdentifiesTheExactConsumer(t *testing.T) {
	const call = "  return inspect(Article.find(id: 1))?"
	issues := inspectSample(`model Article @noTime { id: Int @id title: String }
fn inspect(row: Article): Result<Int> @native
api probe(): Int {
` + call + `
}
fn inspectRows(rows: [Article]): Result<Int> @native
api direct(): Int { return inspectRows([Article { id: 1, title: "Title" }])? }
`)
	if len(issues) != 1 {
		t.Fatalf("expected one native warning, got %+v", issues)
	}
	d := issues[0]
	start := strings.Index(call, "inspect")
	if d.Code != "semantic.native_model_read" || d.Severity != "warning" || d.Range.Start.Line != 3 ||
		d.Range.Start.Character != start || d.Range.End.Character != start+len("inspect") || d.Fix != nil {
		t.Fatalf("unexpected consumer diagnostic: %+v", d)
	}
}
