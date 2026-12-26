package lsp

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
)

func requestFieldReferences(t *testing.T, s *Server, out *synchronizedBuffer, uri string, at Position, include bool) []Location {
	t.Helper()
	codeActionMessage(t, s, out, "textDocument/references", map[string]any{
		"textDocument": TextDocumentID{URI: uri}, "position": at, "context": map[string]bool{"includeDeclaration": include},
	}, true)
	var response struct{ Result []Location }
	decodeCodeActionMessage(t, out, &response)
	return response.Result
}

func expectedLocation(t *testing.T, uri, marked, word string) Location {
	t.Helper()
	_, start := markedPosition(t, marked)
	end := start
	end.Character += len(utf16.Encode([]rune(word)))
	return Location{URI: uri, Range: Range{Start: start, End: end}}
}

func TestCompositeKeyNavigation(t *testing.T) {
	const uri = "file:///origin/links.luxo"
	const declaration = `model Owner @noTime { |账号: String }
model Member : Owner @noTime @unique(fields: ["账号", teamId]) @index(fields: [teamId, 账号]) {
  id: Int @id
  teamId: Int
}
model Other { 账号: String }`
	text, pos := markedPosition(t, declaration)
	srv, out := newTestServer()
	doc := srv.docs.Open(uri, 1, text)
	refs := requestFieldReferences(t, srv, out, uri, pos, false)
	for i, marked := range []string{strings.Replace(text, `"账号"`, `"|账号"`, 1), strings.Replace(text, ", 账号]", ", |账号]", 1)} {
		expected := expectedLocation(t, uri, marked, "账号")
		if len(refs) != 2 || refs[i] != expected {
			t.Fatalf("key references: %+v", refs)
		}
		if p := srv.resolveDefinition(doc, "账号", expected.Range.Start); p == nil || p.Offset != strings.Index(text, "账号") {
			t.Fatalf("wrong inherited definition: %+v", p)
		}
		if hover := srv.resolveHover(doc, "账号", expected.Range.Start); !strings.Contains(hover, "Owner.账号") {
			t.Fatalf("wrong field hover: %q", hover)
		}
		if got := requestFieldReferences(t, srv, out, uri, expected.Range.Start, true); len(got) != 3 {
			t.Fatalf("missing references from key site: %+v", got)
		}
	}
}

func TestFieldDeclarationLookupUsesTheCurrentFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "origin", "inventory")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	text, pos := markedPosition(t, `model Order { id: Int @id |label: String }`)
	// Both labels have the same spelling and byte offset.
	if err := os.WriteFile(filepath.Join(dir, "other.luxo"), []byte(strings.Replace(text, "Order", "Stock", 1)), 0644); err != nil {
		t.Fatal(err)
	}
	server, _ := newTestServer()
	doc := server.docs.Open(PathToURI(filepath.Join(dir, "orders.luxo")), 1, text)
	if len(doc.Result.Files) != 2 || len(doc.Result.Errors) != 0 {
		t.Fatalf("expected a two-file project, got %d files and %v", len(doc.Result.Files), doc.Result.Errors)
	}
	view := *doc
	result := *doc.Result
	result.Files = slices.Clone(result.Files)
	view.Result = &result
	for range 2 {
		if name, ok := modelFieldAt(&view, pos, "label"); !ok || name != "Order" {
			t.Fatalf("declaration resolved to %q (found=%t)", name, ok)
		}
		slices.Reverse(result.Files)
	}
}

func TestRelationReferencesFromUnopenedFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "demo #1", "origin", "users")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	const decl = `model Team @noTime { name: String = "中文𠮷" |编号: Int @id }
model Other @noTime { 编号: Int @id }
fn key(team: Team): Int { return team.编号 }
fn otherKey(team: Other): Int { return team.编号 }`
	const caller = `model Membership @noTime {
  id: Int @id
  teamId: Int
  team: Team @by(teamId -> |编号)
}`
	memberURI := PathToURI(filepath.Join(dir, "caller.luxo"))
	target := filepath.Join(dir, "team.luxo")
	teamURI := PathToURI(target)
	source, targetPos := markedPosition(t, decl)
	if err := os.WriteFile(target, []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
	text, pos := markedPosition(t, caller)
	srv, out := newTestServer()
	doc := srv.docs.Open(memberURI, 1, text)
	if len(doc.Result.Errors) > 0 || len(doc.Diagnostics()) > 0 {
		t.Fatalf("bad fixture: %v / %v", doc.Result.Errors, doc.Diagnostics())
	}
	wantDef := expectedLocation(t, teamURI, decl, "编号")
	usage := expectedLocation(t, teamURI, strings.Replace(source, "team.编号", "team.|编号", 1), "编号")
	ref := expectedLocation(t, memberURI, caller, "编号")
	requestDefinition(srv, out, memberURI, pos)
	var result struct{ Result Location }
	decodeCodeActionMessage(t, out, &result)
	if result.Result != wantDef {
		t.Errorf("definition = %+v want %+v", result.Result, wantDef)
	}
	check := func(uri string, at Position, include bool) {
		t.Helper()
		got := requestFieldReferences(t, srv, out, uri, at, include)
		n := 2
		if include {
			n++
		}
		if len(got) != n || !slices.Contains(got, ref) || !slices.Contains(got, usage) || slices.Contains(got, wantDef) != include {
			t.Errorf("references from %s, declarations=%v: %+v", uri, include, got)
		}
	}
	check(memberURI, pos, true)
	check(memberURI, pos, false)
	srv.docs.Open(teamURI, 1, source)
	check(teamURI, targetPos, false)
	check(teamURI, targetPos, true)
	// A navigation request uses exactly one published revision, never a mixture.
	srv.docs.Update(teamURI, 2, "\n"+source)
	defer srv.docs.Close(teamURI)
	if got := requestFieldReferences(t, srv, out, memberURI, pos, true); len(got) > 0 {
		t.Error("stale references", got)
	}
	out.Reset()
	if body := requestDefinition(srv, out, memberURI, pos); !strings.Contains(body, "\"result\":null") {
		t.Error("stale definition", body)
	}
}

func TestProjectionReferencesUseOwner(t *testing.T) {
	const source = `model User @noTime {
 id: Int @id
 members: [Member] @by(id -> userId)
 teams: [Team] @via(members.|team)
}
model Member @noTime {
 id: Int @id
 userId: Int
 teamId: Int
 team: Team @by(teamId -> id)
}
model Other @noTime { id: Int @id team: String }
model Team @noTime { id: Int @id }
fn getTeam(m: Member): Team { return m.team }`
	const uri = "file:///origin/shop/team.luxo"
	text, pos := markedPosition(t, source)
	srv, out := newTestServer()
	doc := srv.docs.Open(uri, 1, text)
	if len(doc.Result.Errors) != 0 {
		t.Fatal(doc.Result.Errors)
	}
	for _, at := range []Position{
		pos,
		expectedLocation(t, uri, strings.Replace(text, "team: Team", "|team: Team", 1), "team").Range.Start,
		expectedLocation(t, uri, strings.Replace(text, "return m.team", "return m.|team", 1), "team").Range.Start,
	} {
		got := requestFieldReferences(t, srv, out, uri, at, true)
		if len(got) != 3 || !slices.Contains(got, expectedLocation(t, uri, source, "team")) {
			t.Error("declaration + via + member read", got)
		}
	}
	invalid := strings.Replace(source, "members.|team", "members.|missing", 1)
	text, pos = markedPosition(t, invalid)
	srv.docs.Open(uri, 2, text)
	if got := requestFieldReferences(t, srv, out, uri, pos, true); len(got) > 0 {
		t.Error("invalid relation returned unrelated tokens", got)
	}
}

// Hover must work on either byte of the operator with no spaces, without
// interpreting quoted operators or the arrows in a when expression as @by.
func TestEditorOperatorHover(t *testing.T) {
	for _, tc := range []struct{ input, fragment string }{
		{"api choose(v: Boolean?): Boolean { return v|?:true }", "false"},
		{"api choose(v: Boolean?): Boolean { return v?|:true }", "null"},
		{"api check(b: Boolean) { b!|: throw error.Conflict }", "if blocked"},
		{"api check(b: Boolean) { b |!: throw error.Conflict }", "if blocked"},
		{"model Entry { ownerId: Int owner: Owner @by(ownerId -|> id) }", "localField"},
		{"model Entry { ownerId: Int owner: Owner @by(ownerId /*origin*/ -|> id) }", "localField"},
		{"api f(x: Int): Int { return when x { 1 -|> 2 else -> 3 } }", ""},
		{"api f(): String {return \"中文𠮷 ?|: value\"}", ""},
		{"// a !|: b", ""},
		{"// no help |", ""},
	} {
		source, pos := markedPosition(t, tc.input)
		srv, out := newTestServer()
		uri := "file:///origin/shop/hover.luxo"
		openDoc(srv, out, uri, source)
		requestHover(srv, out, uri, pos)
		var response struct{ Result *Hover }
		decodeCodeActionMessage(t, out, &response)
		if tc.fragment == "" {
			if response.Result != nil {
				t.Errorf("false help on %q: %+v", tc.input, response)
			}
		} else if response.Result == nil || !strings.Contains(response.Result.Contents.Value, tc.fragment) {
			t.Errorf("missing hover %s in %q: %s", tc.fragment, tc.input, out.String())
		}
	}
}

func TestRelationArrowDefinition(t *testing.T) {
	if target := relationArrowDefinition(&Document{}, Position{Line: -1}); target != nil {
		t.Fatal("invalid cursor resolved a relation")
	}
	for _, mapping := range []string{"ownerId /*origin*/ -|> id", "ownerId |-> /*target*/ id"} {
		remote := "model Owner { |id: Int @id }"
		const uri = "file:///origin/shop/owners.luxo"
		want := expectedLocation(t, uri, remote, "id")
		src := strings.ReplaceAll(remote, "|", "") + "\nmodel Entry { ownerId: Int owner: Owner @by(" + mapping + ") }"
		content, pos := markedPosition(t, src)
		srv, out := newTestServer()
		openDoc(srv, out, uri, content)
		requestDefinition(srv, out, uri, pos)
		var response struct{ Result *Location }
		decodeCodeActionMessage(t, out, &response)
		if response.Result == nil || *response.Result != want {
			t.Errorf("%s: got %s want %+v", mapping, out.String(), want)
		}
	}
	for _, source := range []string{
		"model Entry { ownerId: Int owner: Owner @by(ownerId /*origin*/ -|> ) }",
		"model Entry { ownerId: Int owner: Owner @by(ownerId -|> missing) }",
		"api choose(x: Int): Int { return when x { 1 -|> 2 else -> 3 } }",
		"api show(): String { return \"@by(ownerId -|> id)\" }",
	} {
		_, doc, pos := relationFixture(t, "model Owner { id: Int @id }\n"+source)
		if got := relationArrowDefinition(doc, pos); got != nil {
			t.Errorf("resolved target for unrelated or incomplete operator in %s", source)
		}
	}
}

func TestEditorUTF16Member(t *testing.T) {
	for _, src := range []string{
		"fn count(员工: Staff): Int { val 标题 = \"𠮷\" return 员工.编|号 }",
		"fn count(员工: Staff?): Int? { return 员工?.编|号 }",
	} {
		srv, doc, pos := relationFixture(t, "model Staff { 编号: Int @id }\n"+src)
		if got := doc.ObjectBeforeDot(pos); got != "员工" {
			t.Error(got)
		}
		if tok := doc.TokenAt(pos); tok == nil || tok.Val != "编号" {
			t.Error(tok)
		}
		if got := srv.resolveDefinition(doc, "编号", pos); got == nil || got.Line != 1 {
			t.Error(got)
		}
	}
	_, doc, pos := relationFixture(t, `// 你好 𠮷 it.名|字`)
	if !doc.IsAfterItDot(pos) || doc.TokenAt(pos) != nil {
		t.Error("bad cursor segmentation")
	}
}

func TestNavigationRevisionAndUnknownSource(t *testing.T) {
	srv, out := newTestServer()
	const uri = "file:///origin/main/u.luxo"
	doc := srv.docs.Open(uri, 1, "model User { id: Int @id }")
	if _, ok := modelFieldAt(&Document{}, Position{}, "id"); ok {
		t.Error("empty result")
	}
	if src := srv.docs.navigation(doc, "unknown.luxo"); src.uri != "" {
		t.Error(src.uri)
	}
	doc.Result.Types["User"].Pos.File = "missing.luxo"
	if got := requestDefinition(srv, out, uri, Position{Character: 7}); !strings.Contains(got, "\"result\":null") {
		t.Error(got)
	}
	srv.docs.Open(uri, 2, "model User { id: UUID @id }")
	if src := srv.docs.navigation(doc, doc.sourcePath()); src.uri != "" {
		t.Error("mixed revisions")
	}
}

func TestPrecedingEditorAnnotation(t *testing.T) {
	for _, src := range []string{
		"model A { title: String @visible(allowed()) @| }",
		"model A { id: Int @id @| }",
		"enum Color { RED GREEN }\nmodel A { color: Color @| }",
	} {
		srv, doc, pos := relationFixture(t, src)
		names := labelsOf(srv.getCompletions(doc, pos))
		if slices.Contains(names, "by") || slices.Contains(names, "via") {
			t.Error(src, names)
		}
	}
	srv, doc, pos := relationFixture(t, "model A { id: Int @id }\napi a(): A @by(id -> n|)")
	if items := srv.getCompletions(doc, pos); len(items) != 0 {
		t.Error(items)
	}
}

func TestFormatCurrentRelationBuffer(t *testing.T) {
	for _, published := range []bool{false, true} {
		srv, out := newTestServer()
		const uri = "file:///origin/main/shop.luxo"
		const previous = "model Old { stale: String }"
		const current = "model  Current {\n teams: [Team] @via(\n  // 跳过已删除的成员\n  memberships.team)\n owner: User @by(ownerId /*key*/ -> id)\n} // 中文𠮷"
		srv.docs.Open(uri, 1, previous)
		if published {
			srv.docs.Open(uri, 2, current)
		} else {
			srv.docs.Update(uri, 2, current)
			defer srv.docs.Close(uri)
		}
		codeActionMessage(t, srv, out, "textDocument/formatting", FormattingParams{TextDocument: TextDocumentID{URI: uri}}, true)
		var response struct{ Result []TextEdit }
		decodeCodeActionMessage(t, out, &response)
		if len(response.Result) != 1 {
			t.Fatalf("expected formatted current text, got %s", out.String())
		}
		edit := response.Result[0]
		for _, s := range []string{"Current", "// 跳过已删除的成员\n", "memberships.team", "/*key*/", "中文𠮷"} {
			if !strings.Contains(edit.NewText, s) {
				t.Errorf("published=%v: missing %q in %q", published, s, edit.NewText)
			}
		}
		_, end := markedPosition(t, current+"|")
		if edit.Range.End != end {
			t.Errorf("%v: expected UTF16 end %+v, got %+v", published, end, edit.Range.End)
		}
	}
}
