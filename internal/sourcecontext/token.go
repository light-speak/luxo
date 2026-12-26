package sourcecontext

import (
	"cmp"
	"slices"

	"github.com/light-speak/luxo/pkg/token"
)

// FieldToken resolves a site's precise token when its spelling agrees with the
// requested field. A false result leaves the AST position as the only evidence.
func FieldToken(tokens []token.Token, site Site, name string) (token.Token, bool) {
	index, found := slices.BinarySearchFunc(tokens, site.Position.Offset, func(item token.Token, offset int) int {
		return cmp.Compare(item.Pos.Offset, offset)
	})
	if !found {
		return token.Token{}, false
	}
	if site.Named {
		index, found = namedFieldIndex(tokens, index)
	} else if (tokens[index].Type == token.Dot || tokens[index].Type == token.SafeDot) && index+1 < len(tokens) {
		index = token.SkipComments(tokens, index+1)
		found = index < len(tokens)
	}
	if found {
		if item := tokens[index]; item.Type == token.String && item.Val == name && (site.Kind == "index" || site.Kind == "unique") {
			// A quoted field reference starts one byte after the opening quote.
			item.Pos.Offset++
			item.Pos.Col++
			return item, true
		}
		if item := tokens[index]; item.Val == name && (item.Type == token.Ident || token.IsKeyword(item.Type)) {
			return item, true
		}
	}
	return token.Token{}, false
}

// NamedArg retains its value's position, which may be a binary operator or
// member access. Skip nested calls while looking back for the argument label.
func namedFieldIndex(tokens []token.Token, end int) (int, bool) {
	depth := 0
	for i := end - 1; i > 0; i-- {
		switch tokens[i].Type {
		case token.RParen, token.RBracket, token.RBrace:
			depth++
		case token.LParen, token.LBracket, token.LBrace:
			if depth == 0 {
				return 0, false
			}
			depth--
		case token.Comma:
			if depth == 0 {
				return 0, false
			}
		case token.Colon:
			if depth == 0 {
				return i - 1, true
			}
		}
	}
	return 0, false
}
