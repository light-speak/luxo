package lsp

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/light-speak/luxo/pkg/semantic"
)

const relationDocument = `model Record @noTime {
  external: String @id
}
model User : Record @noTime {
  accountId: UUID
  name: String
  admin: Boolean
  code: String?
  memberships: [Membership] @by(external -> account)
  secretLinks: [Membership] @by(external -> account) @hidden
  teams: [Team] @via(memberships.team)
}
model Membership @noTime {
  id: Int @id
  account: String
  teamId: UUID
  other: UUID
  team: Team @by(teamId -> id)
  alternative: Team @by(other -> id)
  secret: Team @by(teamId -> id) @internal
}
model Team @noTime {
  id: UUID @id
  name: String
  legacy: String
  active: Boolean
}`

func markedPosition(t testing.TB, source string) (string, Position) {
	t.Helper()
	before, after, ok := strings.Cut(source, "|")
	if !ok {
		t.Fatal("missing cursor")
	}
	line := strings.Count(before, "\n")
	column := before[strings.LastIndexByte(before, '\n')+1:]
	return before + after, Position{Line: line, Character: len(utf16.Encode([]rune(column)))}
}

func relationFixture(t testing.TB, source string) (*Server, *Document, Position) {
	t.Helper()
	src, pos := markedPosition(t, source)
	server, _ := newTestServer()
	doc := server.docs.Open("file:///origin/test.luxo", 1, src)
	return server, doc, pos
}

func labelsOf(items []CompletionItem) []string {
	var names []string
	for _, item := range items {
		names = append(names, item.Label)
	}
	slices.Sort(names)
	return names
}

func TestDirectiveCatalogMatchesCompiler(t *testing.T) {
	names := semantic.AllDirectiveNames()
	slices.Sort(names)
	for _, input := range []string{"@|", "/* first */\n// second\n@|", ")) @|", "/* pending */ Other @|"} {
		srv, doc, pos := relationFixture(t, input)
		items := srv.getCompletions(doc, pos)
		if got := labelsOf(items); !slices.Equal(names, got) {
			t.Fatalf("compiler/extension disagree: %v vs %v", names, got)
		}
		for _, item := range items {
			if item.Detail == "" || directiveDescription(item.Label) == "" {
				t.Errorf("missing help for @%s", item.Label)
			}
		}
	}
	for _, tc := range []struct{ prefix, want string }{{"@vi|", "via"}, {"@b|", "by"}, {"@v|ia", "via"}, {"@st|", "stream"}} {
		srv, doc, pos := relationFixture(t, tc.prefix)
		if got := labelsOf(srv.getCompletions(doc, pos)); !slices.Contains(got, tc.want) {
			t.Errorf("completion %q = %v", tc.prefix, got)
		}
	}
}

func TestModelDirectiveCatalogMatchesCompiler(t *testing.T) {
	var names []string
	for _, name := range semantic.AllDirectiveNames() {
		if semantic.LookupDirective(name).Contexts&semantic.OnModel != 0 {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, src := range []string{
		"model A @|",
		"model A { @| }",
		"model A @crud(only: [get]) { @| }",
		"model A : Base, Other @noTime /* next */ @| { }",
		"model /* header */ A : Base { @index(fields: [name]) @| name: String }",
	} {
		srv, doc, pos := relationFixture(t, src)
		got := labelsOf(srv.getCompletions(doc, pos))
		if !slices.Equal(got, names) || !slices.Contains(got, "unique") || !slices.Contains(got, "index") {
			t.Errorf("%s: expected model directives %v, got %v", src, names, got)
		}
	}
}

func TestModelDirectiveCompletionWithinBody(t *testing.T) {
	for _, sample := range []struct {
		name, source string
		model        bool
	}{
		{"scope then bare annotation", "model Item { scope recent = where(id > 0) @| id: Int @id }", true},
		{"scope then named prefix", "model Item { scope recent = where(id > 0) @uni| id: Int @id }", true},
		{"scope with contextual keyword", "model error { scope recent = where(error > 0) @| id: Int @id error: Int }", true},
		{"scope then next model annotation", "model Item { scope recent = where(id > 0) @noTime @uni| id: Int @id }", true},
		{"scope then unfinished model", "model Item { scope recent = where(id > 0) @uni|", true},
		{"computed body then annotation", "model Item { val total: Int get { return 1 } @| id: Int @id }", true},
		{"computed annotation then model annotation", "model Item { val total: Int get @count(children) /* separator */ @uni| }", true},
		{"field then annotation", "model Item { id: Int @uni| }", false},
		{"field and model annotation separated by comment", "model Item { id: Int @id /* separator */ @index(fields: [id]) @uni| }", true},
		{"mapped field and model annotation separated by comment", "model Item { children: [Child] @by(id -> itemId) /* separator */ @noTime @| id: Int @id }", true},
		{"unfinished field type", "model Item { label: @uni| }", false},
		{"following function", "model Item { id: Int @id } fn probe() { @uni| }", false},
		{"following top-level directive", "model Item { id: Int @id } fn probe(): Int @|", false},
		{"unrelated top-level directive", "Other @uni|", false},
		{"inside scope arguments", "model Item { scope recent = where(@uni|) }", false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			srv, doc, pos := relationFixture(t, sample.source)
			srv.snippets.Store(true)
			items := srv.getCompletions(doc, pos)
			got := labelsOf(items)
			i := slices.Index(got, "unique")
			if i < 0 || strings.Contains(items[i].InsertText, "fields:") != sample.model {
				t.Fatalf("unexpected model annotation completion in %q: %v", sample.source, items)
			}
			if strings.Contains(sample.source, "@|") && !slices.Contains(got, "index") {
				t.Fatalf("model annotation completion omitted index: %v", got)
			}
		})
	}
}

func TestModelDirectiveCompletionWhileTyping(t *testing.T) {
	const uri = "file:///origin/model-directives.luxo"
	const baseline = "model Item { scope recent = where(id > 0) id: Int @id }"
	for _, test := range []struct {
		annotation string
		want       string
	}{
		{"@|", "index"}, {"@uni|", "unique"}, {"@noTime @in|", "index"}, {"@uniqz|", ""},
	} {
		srv, _ := newTestServer()
		srv.docs.Open(uri, 1, baseline)
		text, pos := markedPosition(t, strings.Replace(baseline, "id: Int", test.annotation+" id: Int", 1))
		doc := srv.docs.Update(uri, 2, text)
		got := labelsOf(srv.getCompletions(doc, pos))
		srv.docs.Close(uri)
		if test.want != "" && !slices.Contains(got, test.want) ||
			test.want == "" && len(got) != 0 {
			t.Errorf("%q produced %v", test.annotation, got)
		}
	}
}

func TestKeyCompletionKeepsExistingArguments(t *testing.T) {
	for _, key := range []string{"uni|que", "in|dex", "|"} {
		for _, sep := range []string{"", " \t", "\n  ", "\r\n", " /* key */ ", " // key\n"} {
			srv, doc, pos := relationFixture(t, "model Tag @"+key+sep+"(fields: [a, b]) { a: Int b: Int }")
			srv.snippets.Store(true)
			items := srv.getCompletions(doc, pos)
			if len(items) == 0 {
				t.Fatalf("missing completions for %q %q", key, sep)
			}
			for _, item := range items {
				if item.InsertText != "" || item.InsertTextFormat == 2 {
					t.Errorf("existing arguments after @%s %q: %+v", key, sep, item)
				}
			}
		}
	}
}

func TestModelKeySnippets(t *testing.T) {
	for _, name := range []string{"unique", "index"} {
		for _, src := range []string{"model Tag @", "model Tag { tenantId: Int @"} {
			srv, doc, pos := relationFixture(t, src+name+"|")
			plain := srv.getCompletions(doc, pos)
			if len(plain) != 1 || plain[0].Label != name || plain[0].InsertText != "" || plain[0].InsertTextFormat == 2 {
				t.Fatalf("plain client: %+v", plain)
			}
			srv.snippets.Store(true)
			items := srv.getCompletions(doc, pos)
			if len(items) != 1 || items[0].Label != name {
				t.Fatalf("missing @%s for %s", name, src)
			}
			if strings.Contains(src, "{") {
				if items[0].InsertText != "" || items[0].InsertTextFormat == 2 {
					t.Fatalf("field must stay bare: %+v", items[0])
				}
			} else if items[0].InsertText != name+"(fields: [${1:firstField}, ${2:secondField}])$0" || items[0].InsertTextFormat != 2 {
				t.Fatalf("model snippet: %+v", items[0])
			}
		}
	}
	if !strings.Contains(directiveDescription("unique"), "@unique(fields: [") {
		t.Fatal("hover omitted the model form")
	}
}

func TestFieldConstraintCompletions(t *testing.T) {
	for _, tc := range []struct {
		typ                      string
		hasRange, unique, search bool
	}{
		{"Int", true, true, false},
		{"Float?", true, true, false},
		{"Int @index", true, true, false},
		{"String", false, true, true},
		{"String?", false, true, true},
		{"String @encrypt", false, false, false},
		{"UUID", false, true, false},
		{"Decimal", false, true, false},
		{"Stage", false, true, false},
		{"[Int]", false, false, false},
		{"[String]", false, false, false},
		{"[Stage]", false, false, false},
		{"[String]?", false, false, false},
		{"[Stage]?", false, false, false},
		{"[Other]", false, false, false},
	} {
		srv, doc, pos := relationFixture(t, "enum Stage { Pending } model Other { id: Int @id } model Item { amount: "+tc.typ+" @| }")
		got := labelsOf(srv.getCompletions(doc, pos))
		if slices.Contains(got, "range") != tc.hasRange || slices.Contains(got, "unique") != tc.unique || slices.Contains(got, "search") != tc.search {
			t.Errorf("unexpected constraints for %s: %v", tc.typ, got)
		}
	}
	if !strings.Contains(directiveDescription("range"), "@range(min, max)") || !strings.Contains(directiveDescription("unique"), "field") {
		t.Fatal("constraint hover must explain arguments and placement")
	}
}

func TestFieldCompletionDoesNotReparseEarlierMembers(t *testing.T) {
	allocations := func(earlier string) float64 {
		srv, doc, pos := relationFixture(t, "model Item { "+earlier+"price: Int = 3 @| }")
		t.Cleanup(func() { srv.docs.Close(doc.URI) })
		if got := labelsOf(srv.getCompletions(doc, pos)); !slices.Contains(got, "range") || slices.Contains(got, "email") {
			t.Fatalf("expected numeric field directives, got %v", got)
		}
		return testing.AllocsPerRun(20, func() { _ = srv.getCompletions(doc, pos) })
	}
	single := allocations("")
	for _, earlier := range []string{"id: Int @id name: String ", "bad "} {
		if got := allocations(earlier); got > single {
			t.Errorf("earlier %q increased allocations from %v to %v", earlier, single, got)
		}
	}
}

func TestDirectiveCompletionUsesParsedFieldContext(t *testing.T) {
	for _, test := range []struct {
		source, want, absent string
	}{
		{`model Item { title: String = "foo" @ran| }`, "", "range"},
		{`model Item { title: String @aut| }`, "", "auto"},
		{`model Item { score: Float @aut| }`, "", "auto"},
		{`model Item { tokens: [UUID] @aut| }`, "", "auto"},
		{`model Item { count: Int? @aut| }`, "", "auto"},
		{`model Item { count: Int = 2 @aut| }`, "", "auto"},
		{`model Item { key: UUID? = null @aut| }`, "", "auto"},
		{`model Item { key: UUID? @aut| }`, "auto", ""},
		{`model Item { key: UUID @id @aut| }`, "auto", ""},
		{`model Item { key: Int @id @aut| }`, "auto", ""},
		{`model Item { key: Int @ran| }`, "range", ""},
		{`model Item { title: String = "foo" @unique @ran| }`, "", "range"},
		{`model Item { title: String = "foo" @| }`, "email", "range"},
		{`model Item { title: String = "foo" @uni| }`, "unique", ""},
		{`model Item { amount: Int = -3 @ran| }`, "range", ""},
		{`model Item { amount: Int = (1 + 2) @| }`, "range", "email"},
		{`model Item { amount: Float? = null @index(/* hint */) @ran| }`, "range", ""},
		{`model Item { tags: [String] = [] @| }`, "index", "unique"},
		{`model Item { tags: [Int] @fil| }`, "", "filterable"},
		{`model Item { tag: String? @fil| }`, "filterable", ""},
		{`model Item { tags: [String]? = null @sea| }`, "", "search"},
		{`model Item { bad amount: Int = 3 @| }`, "range", "email"},
		{`model Item { bad title: String = concat(first: "foo", second: "bar") @ran| }`, "", "range"},
		{`model Item { bad amount: Int? = (3 + 1) @| }`, "range", "email"},
		{`model Item { bad amount: Int = 3 /* separator */ @| }`, "index", "range"},
		{`model Item { bad val count: Int get @| }`, "count", "unique"},
		{`model Item { bad @uni| }`, "unique", ""},
		{`model Item { id: Int @id /* separator */ @uni| }`, "unique", "range"},
		{"model Item { id: Int @id // separator\n @| }", "unique", "range"},
		{`model Item { title: String = "foo" /* separator */ @| }`, "index", "email"},
		{`model Item { val count: Int get @uni| }`, "", "unique"},
		{`model Item { val count: Int get @ran| }`, "", "range"},
		{`model Item { val count: Int get @| }`, "count", "unique"},
		{`model Item { val count: Int get @count(children) @uni| }`, "", "unique"},
		{`type Input { value: String = "x" @ran| }`, "", "range"},
		{`type Input<T> { value: Int = 1 @| }`, "range", "email"},
		{`interface Sized { val count: Int get @cou| }`, "count", ""},
		{`extend Item { value: String = "x" @ran| }`, "", "range"},
		{`model Item { val count: Int get @count(children) /* separator */ @| }`, "index", "count"},
		{`model Empty {} fn sample(): Int @uni| { return 1 }`, "unique", ""},
		{`api sample(): Int { @uni| }`, "unique", ""},
		{`/* pending */ Other { @uni| }`, "unique", ""},
		{`type Input { values: [Other] @via(path.other) /* pending */ @hi| }`, "hidden", "unique"},
	} {
		t.Run(test.source, func(t *testing.T) {
			srv, doc, pos := relationFixture(t, test.source)
			pending := srv.docs.Update(doc.URI, doc.Version+1, doc.Content)
			t.Cleanup(func() { srv.docs.Close(doc.URI) })
			for _, view := range []*Document{doc, pending} {
				got := labelsOf(srv.getCompletions(view, pos))
				if test.want == "" && len(got) != 0 || test.want != "" && !slices.Contains(got, test.want) ||
					test.absent != "" && slices.Contains(got, test.absent) {
					t.Errorf("wanted %q, excluded %q, got %v", test.want, test.absent, got)
				}
			}
		})
	}
}

func TestRelationFieldCompletions(t *testing.T) {
	for _, tc := range []struct{ old, text, expected string }{
		{"@via(memberships.team)", "@via(|)", "memberships"},
		{"@via(memberships.team)", "@via(me|)", "memberships"},
		{"@via(memberships.team)", "@via(memberships.|)", "alternative,team"},
		{"@via(memberships.team)", "@via(memberships.t|)", "team"},
		{"@via(memberships.team)", "@via(memberships. /* @tag ) */ t|)", "team"},
		{"@via(memberships.team)", "@via(memberships. // t|\n team)", ""},
		{"@via(memberships.team)", "@via(memberships. /* @tag t| */ team)", ""},
		{"@via(memberships.team)", "@via(memberships. /* @via) t| */ team)", ""},
		{"@via(memberships.team)", "@via(memberships. // @tag\n t|)", "team"},
		{"@via(memberships.team)", "@via(// links\n memberships /*note*/. // key\n t|)", "team"},
		{"@by(teamId -> id)", "@by(/*local*/ teamId /*role*/ -> // primary\n |)", "id"},
		{"@via(memberships.team)", "@via(\n memberships.\n |)", "alternative,team"},
		{"@via(memberships.team)", "@via(secretLinks.|)", ""},
		{"@via(memberships.team)", "@via(teams.|)", ""},
		{"@via(memberships.team)", "@via(missing.|)", ""},
		{"@by(teamId -> id)", "@by(teamId -> |)", "id"},
		{"@by(teamId -> id)", "@by(teamId -> i|d)", "id"},
		{"@by(teamId -> id)", "@by(missing -> |)", ""},
		{"@by(teamId -> id)", "@by(account -> |)", "legacy,name"},
		{"@by(teamId -> id)", "@by(|)", "account,other,teamId"},
		{"@by(teamId -> id)", "@by(| -> id)", "other,teamId"},
		{"@by(teamId -> id)", "@by(| /* @tag ) */ -> /* target */ legacy)", "account"},
		{"@by(external -> account)", "@by(|)", "accountId,code,external,name"},
		{"@by(external -> account)", "@by(external -> |)", "account"},
		{"@by(external -> account)", "@by(external -> |", "account"},
		{"teams: [Team] @via(memberships.team)", "标签: String = \"数据𠮷\" teams: [Team] @via(memberships.|)", "alternative,team"},
	} {
		t.Run(tc.text, func(t *testing.T) {
			src := strings.Replace(relationDocument, tc.old, tc.text, 1)
			srv, doc, pos := relationFixture(t, src)
			items := srv.getCompletions(doc, pos)
			if got := strings.Join(labelsOf(items), ","); got != tc.expected {
				t.Fatalf("want %q, got %.125q", tc.expected, got)
			}
			for _, item := range items {
				if item.Detail == "" || item.Kind != 5 {
					t.Errorf("not a field: %+v", item)
				}
			}
		})
	}
}

func TestRelationCompletionSkipsEncryptedFields(t *testing.T) {
	source := strings.Replace(relationDocument, "teamId: UUID", "protected: String @encrypt\n  teamId: UUID", 1)
	source = strings.Replace(source, "legacy: String", "legacy: String\n  protected: String @encrypt", 1)
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"@by(| -> legacy)", []string{"account"}},
		{"@by(account -> |)", []string{"legacy", "name"}},
		{"@by(protected -> |)", nil},
		{"@by(| -> protected)", nil},
	} {
		srv, doc, pos := relationFixture(t, strings.Replace(source, "@by(teamId -> id)", tc.text, 1))
		if got := labelsOf(srv.getCompletions(doc, pos)); !slices.Equal(got, tc.want) {
			t.Errorf("%s got %v want %v", tc.text, got, tc.want)
		}
	}
}

func TestRelationCompletionWithTruncatedTokens(t *testing.T) {
	const source = "model Team { id: UUID @id }\nmodel Member { teamId: UUID team: Team @by(/* unfinished */|"
	srv, doc, pos := relationFixture(t, source)
	truncated := *doc
	truncated.Tokens = doc.Tokens[:len(doc.Tokens)-1]
	if got := labelsOf(srv.getCompletions(&truncated, pos)); !slices.Equal(got, []string{"teamId"}) {
		t.Fatalf("truncated tokens lost context: %v", got)
	}
}

func TestRelationDefinitionAndHover(t *testing.T) {
	for _, tc := range []struct {
		old, text, field string
		line             int
	}{
		{"@via(memberships.team)", "@via(memb|erships.team)", "User.memberships", 8},
		{"@via(memberships.team)", "@via(memberships.t|eam)", "Membership.team", 17},
		{"@by(teamId -> id)", "@by(tea|mId -> id)", "Membership.teamId", 15},
		{"@by(teamId -> id)", "@by(teamId -> i|d)", "Team.id", 22},
		{"@by(external -> account)", "@by(extern|al -> account)", "Record.external", 1},
		{"@by(external -> account)", "@by(external -> acc|ount)", "Membership.account", 14},
	} {
		t.Run(tc.field, func(t *testing.T) {
			srv, doc, pos := relationFixture(t, strings.Replace(relationDocument, tc.old, tc.text, 1))
			word := doc.WordAt(pos)
			def := srv.resolveDefinition(doc, word, pos)
			if def == nil || def.Line-1 != tc.line {
				t.Errorf("wrong definition %+v", def)
			}
			if hover := srv.resolveHover(doc, word, pos); !strings.Contains(hover, tc.field) {
				t.Errorf("wrong hover: %q", hover)
			}
		})
	}
	for _, tc := range []struct{ name, want string }{{"by", "->"}, {"via", "memberships.team"}, {"index", "fields:"}} {
		if help := directiveDescription(tc.name); !strings.Contains(help, tc.want) {
			t.Errorf("incomplete @%s: %s", tc.name, help)
		}
	}
}

func TestKeywordSnippetsRespectClient(t *testing.T) {
	for _, supported := range []bool{false, true} {
		srv, doc, pos := relationFixture(t, "@|")
		req := &Request{Method: "initialize", Params: json.RawMessage(`{"capabilities":{"textDocument":{"completion":{"completionItem":{"snippetSupport":true}}}}}`)}
		if supported {
			if err := srv.handleInitialize(req); err != nil {
				t.Fatal(err)
			}
		}
		items := srv.getCompletions(doc, pos)
		for _, item := range items {
			if item.Label != "by" && item.Label != "via" {
				continue
			}
			raw, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), `"insertTextFormat":2`) != supported || strings.Contains(item.InsertText, "${1:") != supported {
				t.Fatalf("snippets %t: %s", supported, raw)
			}
		}
	}
}

func TestEditorPositionForRelationships(t *testing.T) {
	doc := &Document{Content: "prev\n/*𠮷*/ @by(作者Id -> id)"}
	if doc.WordAt(Position{Line: 1, Character: 11}) != "作者Id" || !doc.IsAfterAt(Position{Line: 1, Character: 10}) {
		t.Fatal("UTF-16 cursor missed a field")
	}
	for _, pos := range []Position{{1, 3}, {-1, 0}, {0, -1}, {2, 0}, {1, 49}} {
		if doc.WordAt(pos) != "" || doc.PrevChar(pos) != 0 || doc.CharAt(pos) != 0 || doc.IsAfterAt(pos) || doc.IsAfterDot(pos) {
			t.Fatal(pos)
		}
	}
	for _, text := range []string{"// @vi|", "/* @by(|) */", "fn f():String { return \"@via(links.|\" }"} {
		srv, d, pos := relationFixture(t, text)
		if got := srv.getCompletions(d, pos); len(got) != 0 {
			t.Errorf("unexpected completion in %s: %d", text, len(got))
		}
	}
}

func TestStaleRelationCompletion(t *testing.T) {
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"@via(memberships.|)", []string{"alternative", "team"}},
		{"@via(memberships. /* @tag ) */ t|)", []string{"team"}},
		{"@via(memberships. // t|\n team)", nil},
		{"@via(memberships. // @tag\n t|)", []string{"team"}},
		{"@via(memberships. /* @via) t| */ team)", nil},
		{"@vi|", []string{"via", "visible"}},
	} {
		src := strings.Replace(relationDocument, "@via(memberships.team)", tc.text, 1)
		text, pos := markedPosition(t, src)
		srv, _ := newTestServer()
		const uri = "file:///origin/edit.luxo"
		srv.docs.Open(uri, 1, relationDocument)
		edited := srv.docs.Update(uri, 2, text)
		got := labelsOf(srv.getCompletions(edited, pos))
		srv.docs.Close(uri)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v want %v", tc.text, got, tc.want)
		}
	}
}

func TestPendingOrdinaryCompletionSkipsRelationLexing(t *testing.T) {
	for _, src := range []string{
		"// Account settings\nmodel Account @noTime { id: Int @id }\nfn read(): Int { ret|urn 1 }",
		"model Account { teams: [Team] @via(memberships.team) }\n// Ordinary statement\nfn read(): Int { ret|urn 1 }",
	} {
		source, pos := markedPosition(t, src)
		cur, ok := cursorAt(source, pos)
		if !ok {
			t.Fatal("invalid test cursor")
		}
		if tokens, i, hint := relationTokenSite(&Document{Content: source}, cur); tokens != nil || i != -1 || hint {
			t.Errorf("ordinary request entered the relation lexer: %q", src)
		}
	}
}

func BenchmarkEditorRelation(b *testing.B) {
	for _, sel := range []struct{ key, body string }{{"directives", "@|"}, {"prefix", "@vi|"}, {"path", "@via(memberships.t|eam)"}, {"incomplete", "@via(memberships.|)"}, {"target", "@by(external -> |)"}, {"plain", ""}} {
		src := strings.Replace(relationDocument, "@via(memberships.team)", sel.body, 1)
		if sel.key == "plain" {
			src += "\nfn foo(): Int { ret|urn 1 }"
		}
		b.Run(sel.key, func(b *testing.B) {
			srv, doc, pos := relationFixture(b, src)
			b.ReportAllocs()
			for b.Loop() {
				_ = srv.getCompletions(doc, pos)
			}
		})
	}
}

func TestRelationUnresolvedAndIncomplete(t *testing.T) {
	for _, query := range []string{"@via(memberships.unknown|)", "@via(memberships.unknown.|)", "@via(memberships -> |)", "@by(teamId, |)", "@by(teamId |)", "@by(|", "@by(x.|)", "@by(teamId -> mi|ssing)", "@via( |)"} {
		srv, doc, pos := relationFixture(t, "model M { x: Int "+query+" }")
		if got := srv.getCompletions(doc, pos); len(got) != 0 {
			t.Fatalf("%s: %v", query, labelsOf(got))
		}
	}
	for _, input := range []string{"@via(memberships.mi|ssing)", "@by(mi|ssing -> id)"} {
		srv, doc, pos := relationFixture(t, strings.Replace(relationDocument, "@via(memberships.team)", input, 1))
		if s := srv.resolveHover(doc, "missing", pos); s != "" {
			t.Fatal(s)
		}
		if loc := srv.resolveDefinition(doc, "missing", pos); loc != nil {
			t.Fatal(loc)
		}
	}
	for _, decl := range []string{"teams: Team @via(|)", "teams: [Team]? @via(|)", "teams: [Record] @via(|)"} {
		srv, doc, pos := relationFixture(t, strings.Replace(relationDocument, "teams: [Team] @via(memberships.team)", decl, 1))
		if got := srv.getCompletions(doc, pos); len(got) != 0 {
			t.Fatal(got)
		}
	}
	srv, doc, _ := relationFixture(t, "model User { id: Int @id }|")
	for _, p := range []Position{{Line: -1}, {Character: -1}, {Line: 2}, {Character: 100}} {
		if got := srv.getCompletions(doc, p); len(got) != 0 {
			t.Fatal(p, got)
		}
	}
}

func TestRelationOpenSiblingsAndInheritance(t *testing.T) {
	parts := strings.Split(relationDocument, "model Membership")
	srv, _ := newTestServer()
	srv.docs.Open("file:///origin/shop/member.luxo", 1, "model Membership"+parts[1])
	source, pos := markedPosition(t, strings.Replace(parts[0], "@via(memberships.team)", "@via(memberships.t|)", 1))
	doc := srv.docs.Open("file:///origin/shop/user.luxo", 1, source)
	if got := labelsOf(srv.getCompletions(doc, pos)); !slices.Equal(got, []string{"team"}) {
		t.Fatal(got)
	}
	source, pos = markedPosition(t, strings.Replace(parts[0], "@via(memberships.team)", "@via(memberships.t|eam)", 1))
	doc = srv.docs.Open(doc.URI, 2, source)
	def := srv.resolveDefinition(doc, "team", pos)
	if def == nil || !strings.HasSuffix(def.File, "/shop/member.luxo") {
		t.Fatal(def)
	}
}

func TestRelationCommentIsolation(t *testing.T) {
	for _, input := range []string{"// @by(a -> id|)", "// @via(foo.|)", "api foo(): String { return \"@by(x -> i|)\" }", "api foo(): String @via(|) { return \"x\" }"} {
		srv, doc, pos := relationFixture(t, input)
		if got := srv.getCompletions(doc, pos); len(got) != 0 {
			t.Fatalf("%s yielded %v", input, labelsOf(got))
		}
	}
	for _, input := range []string{"@byword(|)", "@viaSomething(|)", "@via |", "// @via example\n@visible(|)"} {
		_, doc, pos := relationFixture(t, input)
		cursor, _ := cursorAt(doc.Content, pos)
		if _, active := relationQueryAt(doc, cursor); active {
			t.Fatal(input)
		}
	}
}

func TestRelationHoverIncludesArguments(t *testing.T) {
	srv, doc, pos := relationFixture(t, strings.Replace(relationDocument, "@via(memberships.team)", "@via(memberships.t|eam)", 1))
	hover := srv.resolveHover(doc, "team", pos)
	if !strings.Contains(hover, "@by(teamId -> id)") {
		t.Fatal(hover)
	}
	if text := formatFieldHover("User", doc.File.Models[1].Fields[6]); !strings.Contains(text, "@via(memberships.team)") {
		t.Fatal(text)
	}
}

func TestOnlyOfferApplicableRelationAnnotations(t *testing.T) {
	for _, tc := range []struct {
		typ     string
		by, via bool
	}{
		{"String", false, false}, {"[String]", false, false}, {"Int?", false, false},
		{"Team", true, false}, {"Team?", true, false}, {"[Team]", true, true},
		{"[Team]?", true, false}, {"[Team] @by(id -> id)", false, false},
		{"[Team] @via(memberships.team)", false, false},
	} {
		src := "model Team { id: Int @id }\nmodel User { id: Int @id teams: " + tc.typ + " @| }"
		srv, doc, pos := relationFixture(t, src)
		names := labelsOf(srv.getCompletions(doc, pos))
		if slices.Contains(names, "by") != tc.by || slices.Contains(names, "via") != tc.via || slices.Contains(names, "stream") || !slices.Contains(names, "hidden") {
			t.Errorf("invalid annotation set for %q: %v", tc.typ, names)
		}
	}
}

func TestEditorEncryptionDirectiveCompatibility(t *testing.T) {
	for _, tc := range []struct {
		field           string
		absent, present []string
	}{
		{"String @encrypt", []string{"encrypt", "hash", "id", "index", "filterable", "unique", "varchar"}, []string{"hidden", "mask", "beforeSave"}},
		{"String? @encrypt(/* protected */)", []string{"index", "hash"}, []string{"mask"}},
		{"String @hash @hidden", []string{"encrypt"}, []string{"mask"}},
		{"String @hash @beforeSave { it.trim() }", []string{"encrypt"}, []string{"mask"}},
		{"String @id", []string{"encrypt"}, []string{"hash"}},
		{"String @varchar(/* size */ 32)", []string{"encrypt"}, []string{"hash"}},
		{"String @mask", nil, []string{"encrypt"}},
	} {
		srv, doc, pos := relationFixture(t, "model Account { id: Int @id value: "+tc.field+" @| }")
		names := labelsOf(srv.getCompletions(doc, pos))
		for _, name := range tc.absent {
			if slices.Contains(names, name) {
				t.Errorf("%s incorrectly offered @%s", tc.field, name)
			}
		}
		for _, name := range tc.present {
			if !slices.Contains(names, name) {
				t.Errorf("%s omitted @%s", tc.field, name)
			}
		}
	}
}

func TestEditorTriggerContext(t *testing.T) {
	for _, tc := range []struct{ text, trigger, want string }{
		{"fn test() { if count >| 1 { return } }", ">", ""},
		{"fn test() { read(|) }", "(", ""},
		{strings.Replace(relationDocument, "@via(memberships.team)", "@via(|)", 1), "(", "memberships"},
		{strings.Replace(relationDocument, "@by(teamId -> id)", "@by(teamId ->|)", 1), ">", "id"},
		{strings.Replace(relationDocument, "@via(memberships.team)", "@via( |)", 1), "", "memberships"},
		{"model User { title: String @vi| }", "@", "visible"},
	} {
		src, pos := markedPosition(t, tc.text)
		srv, out := newTestServer()
		doc := srv.docs.Open("file:///origin/user.luxo", 1, src)
		codeActionMessage(t, srv, out, "textDocument/completion", map[string]any{
			"textDocument": TextDocumentID{URI: doc.URI}, "position": pos,
			"context": map[string]any{"triggerCharacter": tc.trigger},
		}, true)
		var msg struct{ Result CompletionList }
		decodeCodeActionMessage(t, out, &msg)
		if got := strings.Join(labelsOf(msg.Result.Items), ","); msg.Result.Items == nil || got != tc.want {
			t.Errorf("%s: got %q, nil=%t", tc.trigger, got, msg.Result.Items == nil)
		}
	}
}

func TestRelationEditorMissingCloseAndFollowup(t *testing.T) {
	for _, src := range []string{
		"model Team { id: UUID @id }\nmodel Member { teamId: UUID team: Team @by(tea|",
		"model Team { id: UUID @id }\nmodel Member { teamId: UUID team: Team @by(tea| }",
	} {
		srv, doc, pos := relationFixture(t, src)
		if got := labelsOf(srv.getCompletions(doc, pos)); !slices.Equal(got, []string{"teamId"}) {
			t.Errorf("incomplete: %v", got)
		}
	}
	for _, prefix := range []string{"// @via(unfinished\n", "// @by(unfinished\n", "model A { x: Int } @by(" + "} \n"} {
		srv, doc, pos := relationFixture(t, prefix+"mo|")
		if got := labelsOf(srv.getCompletions(doc, pos)); !slices.Contains(got, "model") {
			t.Errorf("%q: %v", prefix, got)
		}
	}
	for _, prefix := range []string{"if", "transaction"} {
		srv, doc, pos := relationFixture(t, prefix+"|")
		srv.snippets.Store(true)
		items := srv.getCompletions(doc, pos)
		if len(items) == 0 || items[0].InsertTextFormat != 2 || !strings.Contains(items[0].InsertText, "$0") {
			t.Errorf("%s: %v", prefix, items)
		}
	}
	srv, doc, pos := relationFixture(t, "model U @noTime @withAuth { id: Int @id }|")
	if findWithAuthModelName(doc) != "U" || doc.IsInsideScopeDirective(Position{Character: pos.Character + 10}) {
		t.Error("unexpected directive lookup")
	}
	if got := srv.getCompletions(doc, Position{Character: pos.Character + 10}); len(got) != 0 {
		t.Fatal(len(got))
	}
}

func TestRelationDoesNotSuggestWriteColumn(t *testing.T) {
	for _, call := range []string{"User.create(|)", "user.update(|)"} {
		srv, doc, pos := relationFixture(t, relationDocument+"\nfn save(user: User) { "+call+" }")
		got := labelsOf(srv.getCRUDCompletions(doc, pos))
		if !slices.Contains(got, "accountId") || slices.Contains(got, "teams") || slices.Contains(got, "memberships") {
			t.Error(call, got)
		}
	}
}

func TestMemberCompletionWhileTyping(t *testing.T) {
	for _, tc := range []struct{ expr, want string }{
		{"crypto.randomH|ex(4)", "randomHex"},
		{"crypto.ra|xxx(1)", "randomBytes,randomHex"},
		{"crypto.en|crypt()", ""},
		{"user.te|ams", "teams"},
		{"user?.te|ams", "teams"},
		{"Team.na|me", "name"},
	} {
		s, doc, pos := relationFixture(t, relationDocument+"\nfn sample(user: User) { val x = "+tc.expr+" }")
		if got := strings.Join(labelsOf(s.getCompletions(doc, pos)), ","); got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.expr, got, tc.want)
		}
	}
}

func TestCompilerBackedSnippets(t *testing.T) {
	edits := map[string]string{
		"find":        "${1:Model}.find(${2:key})",
		"create":      "${1:Model}.create(${2:field}: ${3:value})",
		"update":      "${1:record}.update(${2:field}: ${3:value})",
		"delete":      "${1:record}.delete()",
		"emit":        "emit ${1:EventName}($0)",
		"transaction": "transaction {\n\t$0\n}",
	}
	for _, item := range getBuiltinFunctionCompletions("", true) {
		if want, ok := edits[item.Label]; !ok || item.InsertText != want {
			t.Errorf("unexpected snippet %s %q", item.Label, item.InsertText)
		}
		delete(edits, item.Label)
	}
	if len(edits) > 0 {
		t.Errorf("missing snippets: %v", edits)
	}
	hint := builtinFunctionDescription("find")
	if !strings.Contains(hint, "Model.find(key)") || !strings.Contains(hint, "column named `id`") {
		t.Errorf("find must distinguish a positional key from a filter by column name: %s", hint)
	}
	if !strings.Contains(keywordDescription("when"), "else") || !strings.Contains(keywordDescription("if"), "if !") || !strings.Contains(directiveDescription("by"), "@encrypt") {
		t.Error("missing exhaustiveness, negated guard or encrypted-key guidance")
	}
}

func TestCreateManyIsAStaticModelOperation(t *testing.T) {
	const models = `model Tag @noTime { id: Int @id name: String }
model Record @noTime { id: Int @id createMany: String }
type Box { Tag: Tag }
`
	for _, test := range []struct {
		name, source, other string
		want                bool
	}{
		{"static", "fn probe(records: [Tag]) { Tag.|createMany(records) }", "where", true},
		{"instance parameter", "fn probe(record: Tag) { val value = record.|name }", "name", false},
		{"nullable parameter", "fn probe(record: Tag?) { val value = record?.|name }", "name", false},
		{"list parameter", "fn probe(records: [Tag]) { val count = records.|size }", "size", false},
		{"instance variable", "fn probe(record: Tag) { val row = record val value = row.|name }", "save", false},
		{"query variable", "fn probe() { val q = Tag.where(id: 1) val window = q.|limit(1) }", "limit", false},
		{"safe access on model", "fn probe() { val value = Tag?.|name }", "name", false},
		{"parameter shadows model", "fn probe(Tag: Tag) { val value = Tag.|name }", "name", false},
		{"local shadows model", "fn probe(record: Tag) { val Tag = record val value = Tag.|name }", "name", false},
		{"model name copied to a local", "fn probe() { val row = Tag val value = row.|name }", "name", false},
		{"model name copied to a shadow", "fn probe() { val Tag = Tag val value = Tag.|name }", "name", false},
		{"nested local shadows model", "fn probe(record: Tag) { if true { val Tag = record val value = Tag.|name } }", "name", false},
		{"nested binding does not escape", "fn probe(records: [Tag]) { if false { val Tag = records.first } Tag.|createMany(records) }", "where", true},
		{"loop binding shadows model", "fn probe(records: [Tag]) { for Tag in records { val value = Tag.|name } }", "name", false},
		{"loop binding does not escape", "fn probe(records: [Tag]) { for Tag in records { val value = Tag.name } Tag.|createMany(records) }", "where", true},
		{"static call in shadow initializer", "fn probe(records: [Tag]) { val Tag = Tag.|createMany(records) }", "where", true},
		{"api parameter shadows model", "api probe(Tag: Tag): String { return Tag.|name }", "name", false},
		{"middleware local shadows model", "middleware probe { val Tag = Tag.find(id: 1) val value = Tag.|name }", "name", false},
		{"listener binding shadows model", "event Changed(record: Tag) on Changed { Tag -> val value = Tag.|record }", "", false},
		{"model inside a listener payload", "event Changed(record: Tag) on Changed { Tag -> val value = Tag.record.|name }", "name", false},
		{"lambda parameter shadows model", "fn probe(records: [Tag]) { val values = records.map { Tag -> Tag.|name } }", "name", false},
		{"transaction local shadows model", "fn probe(record: Tag) { transaction { val Tag = record val value = Tag.|name } }", "name", false},
		{"async local shadows model", "fn probe(record: Tag) { async { val Tag = record val value = Tag.|name } }", "name", false},
		{"await local shadows model", "fn probe(record: Tag) { val value = await { val Tag = record Tag.|name } }", "name", false},
		{"member named like model", "fn probe(box: Box) { val value = box.Tag.|name }", "name", false},
		{"field named createMany", "fn probe(record: Record) { val value = record.|createMany }", "createMany", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, doc, pos := relationFixture(t, models+test.source)
			if doc.File == nil || len(doc.File.Functions)+len(doc.File.APIs)+len(doc.File.Middlewares)+len(doc.File.Listeners) != 1 {
				t.Fatal("fixture must retain the enclosing declaration")
			}
			if len(doc.File.Functions) == 1 && doc.File.Functions[0].Body == nil {
				t.Fatal("fixture must retain the enclosing function body")
			}
			found := false
			items := s.getCompletions(doc, pos)
			for _, item := range items {
				if item.Label == "createMany" && item.Kind == 2 {
					found = true
					if test.want && !strings.Contains(item.Detail, "createMany(records: [Tag]): [Tag]") {
						t.Errorf("wrong input/output shape in completion: %q", item.Detail)
					}
				}
			}
			if found != test.want {
				t.Errorf("createMany method present = %t, want %t", found, test.want)
			}
			if test.other != "" && !slices.Contains(labelsOf(items), test.other) {
				t.Errorf("missing existing completion %q", test.other)
			}
		})
	}
	if !strings.Contains(memberMethodDescription("createMany"), "Model.createMany(records)") {
		t.Error("missing createMany hover")
	}
}

func TestEncryptedColumnCompletionIsContextual(t *testing.T) {
	const model = "model Vault @noTime { id: Int @id label: String secret: String @encrypt }\n"
	for _, tc := range []struct {
		source  string
		writing bool
	}{
		{"Vault.find(|)", false}, {"Vault.where(|)", false}, {"Vault.orderBy(|)", false},
		{"Vault.create(|)", true},
	} {
		server, doc, pos := relationFixture(t, model+"fn run() { "+tc.source+" }")
		got := labelsOf(server.getCRUDCompletions(doc, pos))
		if !slices.Contains(got, "label") || slices.Contains(got, "secret") != tc.writing {
			t.Errorf("%s: got %v", tc.source, got)
		}
	}
	modelServer, modelDoc, modelPos := relationFixture(t, model+"fn probe() { Vault.| }")
	methods := labelsOf(modelServer.getCompletions(modelDoc, modelPos))
	for _, invalid := range []string{"update", "upsert"} {
		if slices.Contains(methods, invalid) {
			t.Errorf("unimplemented encrypted write %s", invalid)
		}
	}
	if !slices.Contains(methods, "create") || !slices.Contains(methods, "createMany") || !slices.Contains(methods, "updateMany") {
		t.Errorf("missing typed writes: %v", methods)
	}
	server, doc, pos := relationFixture(t, model+"api getVaultBy|")
	items := labelsOf(server.getInferredAPICompletions(doc, pos, "getVaultBy"))
	if !slices.Contains(items, "getVaultByLabel") {
		t.Errorf("missing plain label: %v", items)
	}
	for _, name := range items {
		if strings.Contains(name, "Secret") || strings.Contains(name, "CreatedAt") || strings.Contains(name, "UpdatedAt") {
			t.Errorf("invalid inferred query %s", name)
		}
	}
}
