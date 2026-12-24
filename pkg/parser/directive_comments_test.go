package parser

import (
	"slices"
	"testing"

	"github.com/light-speak/luxo/pkg/lexer"
)

func TestDirectiveArgumentComments(t *testing.T) {
	const src = `model Account @noTime @index(fields: [ /*indexes*/ id, code ]) {
 id: Int @id
 code: String
 links: [Link] @by(/* local */ id // map
    -> /*remote*/ accountId /* tail */ )
 teams: [Team] @via(
   // relation path
   links /*join*/ . // target
   team)
 /// Public field
 label: String
}
api all(): [Account] @cache( key: format(")", /*nested*/ "a"), // ttl
  ttl: 60 ) { return [] }
`
	tokens, errs := lexer.New(src, "membership.luxo").Tokenize()
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	before := slices.Clone(tokens)
	file, parserErrors := New(tokens).Parse("membership.luxo")
	if len(parserErrors) != 0 {
		t.Fatal(parserErrors)
	}
	if !slices.Equal(before, tokens) {
		t.Fatal("parser mutated original formatter tokens")
	}
	fields := file.Models[0].Fields
	if local, remote := fields[2].Directives[0].ByFields(); local == nil || local.Name != "id" || remote.Name != "accountId" || remote.Pos.Line != 5 {
		t.Fatalf("keys: %v %v", local, remote)
	}
	if root, member := fields[3].Directives[0].ViaFields(); root != "links" || member != "team" {
		t.Fatalf("path: %q %q", root, member)
	}
	if fields[4].Doc != "Public field" || len(file.APIs[0].Directives[0].Args) != 2 {
		t.Fatal("lost declaration or arguments")
	}
}

func TestDirectiveCommentsRetainSyntaxErrors(t *testing.T) {
	for _, test := range []struct{ source, code string }{
		{"@by(id, /*order*/ key)", "parser.by_legacy_order"},
		{"@by(// src\n id -> )", "parser.by_invalid_mapping"},
		{"@via(edge./*wrong*/ 123)", "parser.syntax"},
		{"@by(/*missing*/ id -> key", "parser.by_invalid_mapping"},
		{"@via(edge. // key\n item", "parser.syntax"},
	} {
		src := "model Owner { links: [Link] " + test.source + " }\nmodel After { id: Int @id }"
		tokens, _ := lexer.New(src, "test.luxo").Tokenize()
		file, issues := New(tokens).Parse("test.luxo")
		if len(issues) == 0 || issues[0].DiagnosticCode() != test.code {
			t.Errorf("%s: %v", test.source, issues)
		}
		if len(file.Models) == 0 || file.Models[len(file.Models)-1].Name != "After" {
			t.Errorf("%s lost the following model", test.source)
		}
	}
}

func TestDirectiveEmptyLineComments(t *testing.T) {
	const src = `model Account {
  links: [Link] @by(id -> //
    accountId)
  teams: [Team] @via(//
    links.//
    team)
}`
	tokens, lexErrors := lexer.New(src, "membership.luxo").Tokenize()
	if len(lexErrors) != 0 {
		t.Fatal(lexErrors)
	}
	file, parseErrors := New(tokens).Parse("membership.luxo")
	if len(parseErrors) != 0 {
		t.Fatal(parseErrors)
	}
	fields := file.Models[0].Fields
	if local, remote := fields[0].Directives[0].ByFields(); local == nil || remote == nil || local.Name != "id" || remote.Name != "accountId" || remote.Pos.Line != 3 {
		t.Fatalf("keys: %v %v", local, remote)
	}
	if root, member := fields[1].Directives[0].ViaFields(); root != "links" || member != "team" {
		t.Fatalf("path: %q %q", root, member)
	}
}
