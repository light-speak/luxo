package sourcecontext

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/token"
)

func TestFieldTokenKeepsNamedLabelsWithinTheirArgument(t *testing.T) {
	for _, tc := range []struct {
		source, siteText, field string
		want                    bool
	}{
		{"Order.update(price: compute(a, status: b).x + c)", "+", "price", true},
		{"Order.update(price: compute(a, status: b).x + c)", "+", "status", false},
		{"value", "value", "value", false},
		{"a(value", "value", "value", false},
		{"a(other: x, value)", "value", "other", false},
	} {
		index := strings.Index(tc.source, tc.siteText)
		tokens := siteTokenStream(t, tc.source)
		item, ok := FieldToken(tokens, Site{Named: true, Position: token.Position{Offset: index}}, tc.field)
		if ok != tc.want || ok && item.Pos.Offset != strings.Index(tc.source, tc.field) {
			t.Fatalf("source %q, name %q: %+v / %v", tc.source, tc.field, item, ok)
		}
	}
}

func TestFieldTokenLocatesUnicodePathsAtDirectAndMemberPositions(t *testing.T) {
	const source = "rows?.团队\n@via(集合.\n   𐐀组)"
	tokens := siteTokenStream(t, source)
	for _, tc := range []struct{ position, field string }{
		{"?.", "团队"}, {"集合", "集合"}, {".\n", "𐐀组"},
	} {
		index := strings.Index(source, tc.position)
		item, found := FieldToken(tokens, Site{Position: token.Position{Offset: index}}, tc.field)
		if !found || item.Val != tc.field || item.Pos.Offset != strings.Index(source, tc.field) {
			t.Fatalf("wrong token for %s: %+v / %v", tc.field, item, found)
		}
	}
	if _, found := FieldToken(tokens, Site{Position: token.Position{Offset: len(source) + 1}}, "missing"); found {
		t.Fatal("resolved a position outside the token stream")
	}
}

func siteTokenStream(t *testing.T, source string) []token.Token {
	t.Helper()
	tokens, errs := lexer.New(source, "origin/shop/relations.luxo").Tokenize()
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	return tokens
}
