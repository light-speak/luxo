package lsp

import (
	"github.com/light-speak/luxo/internal/compilerdiag"
	"github.com/light-speak/luxo/internal/sourcecontext"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

// Navigation must use the same text as the semantic result, including files the
// editor has not opened. Never read newer bytes from disk for an old position.
type navigationSource struct {
	uri    string
	text   string
	tokens []token.Token
}

func (s *DocumentStore) navigation(doc *Document, path string) navigationSource {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if doc.analysisRevision != s.revision {
		return navigationSource{}
	}
	for _, opened := range s.docs {
		if opened.sourcePath() == path {
			return navigationSource{opened.URI, opened.Content, opened.Tokens}
		}
	}
	for _, other := range s.siblingCache {
		if other.path == path {
			return navigationSource{uri: PathToURI(path), text: other.content}
		}
	}
	return navigationSource{}
}

func (f navigationSource) location(p token.Position, word string) Location {
	span := compilerdiag.Span(f.text, p, len(word))
	return Location{URI: f.uri, Range: Range{Start: Position(span.Start), End: Position(span.End)}}
}

func modelFieldAt(doc *Document, pos Position, word string) (string, bool) {
	if doc.Result == nil {
		return "", false
	}
	if owner, _, handled := relationReference(doc, pos, word); handled {
		return owner, true
	}
	cur, _ := cursorAt(doc.Content, pos)
	path, offset := doc.sourcePath(), cur.start
	if cur.after('.') {
		if p := findMemberFieldDefinition(doc, word, pos); p != nil {
			path, offset = p.File, p.Offset
		}
	}
	for _, file := range doc.Result.Files {
		if file.Name != path {
			continue
		}
		for _, model := range file.Models {
			if f := relationField(model, word); f != nil && f.Pos.Offset == offset {
				return model.Name, true
			}
		}
	}
	return "", false
}

func (s *DocumentStore) fieldReferences(doc *Document, owner, word string, include bool) []Location {
	t := doc.Result.Types[owner]
	if t == nil {
		return nil
	}
	var refs []Location
	if include {
		if field := t.LookupField(word); field != nil {
			source := s.navigation(doc, field.Pos.File)
			if source.uri != "" {
				refs = append(refs, source.location(field.Pos, word))
			}
		}
	}
	usage := sourcecontext.Lookup(doc.Result, semantic.FileToModule(t.Pos.File).Name, owner, word)
	// Sites are grouped by file and offset. Tokenize unopened siblings once,
	// and report a compound assignment's read and write as a single location.
	var current string
	var src navigationSource
	for _, site := range usage.Sites {
		if site.File != current {
			current = site.File
			src = s.navigation(doc, current)
			if src.uri != "" && src.tokens == nil {
				src.tokens, _ = lexer.New(src.text, current).Tokenize()
			}
		}
		if field, ok := sourcecontext.FieldToken(src.tokens, site, word); ok {
			loc := src.location(field.Pos, word)
			if len(refs) == 0 || refs[len(refs)-1] != loc {
				refs = append(refs, loc)
			}
		}
	}
	return refs
}

func relationArrow(tokens []token.Token, arrow int) bool {
	at := precedingRelationAnnotation(tokens, tokens[arrow].Pos.Offset)
	if at < 0 || at+2 >= arrow || tokens[at+1].Val != "by" || tokens[at+2].Type != token.LParen {
		return false
	}
	first := token.SkipComments(tokens, at+3)
	return first < arrow && skipRelationToken(tokens, first, token.Ident) == arrow
}

func relationArrowDefinition(doc *Document, pos Position) *ast.FieldDecl {
	c, ok := cursorAt(doc.Content, pos)
	if !ok {
		return nil
	}
	t := doc.tokenAtOffset(c.offset)
	if t == nil || t.Type != token.Arrow {
		return nil
	}
	arrow, _ := tokenIndex(doc.Tokens, t.Pos.Offset)
	right := token.SkipComments(doc.Tokens, arrow+1)
	if right == len(doc.Tokens) || doc.Tokens[right].Type != token.Ident || !relationArrow(doc.Tokens, arrow) {
		return nil
	}
	target := doc.Tokens[right]
	c.start, c.offset = target.Pos.Offset, target.Pos.Offset
	c.end = c.start + len(target.Val)
	q, _ := relationQueryAt(doc, c)
	return relationField(q.candidates(), target.Val)
}

// Restrict operator help to lexer tokens so quoted examples and comments
// cannot acquire the semantics of an expression.
func (d *Document) operatorHover(c editorCursor) *Hover {
	if c.offset == len(c.source) {
		return nil
	}
	switch c.source[c.offset] {
	case '?', '!', ':', '-', '>':
	default:
		return nil
	}
	t := d.tokenAtOffset(c.offset)
	if t == nil {
		return nil
	}
	var text string
	switch t.Type {
	case token.Elvis:
		text = "`value ?: fallback` uses the fallback only for `null`. It preserves `false`. Use parentheses when mixing `?:` with a comparison or logical operator.\n\n只有值为 `null` 才会使用右侧表达式。布尔守卫用 `if !allowed { throw ... }`。"
	case token.BangElvis:
		text = "`!:` was removed. Write the condition explicitly, e.g. `if blocked { throw ... }`.\n\n请显式写出抛错条件。"
	case token.Arrow:
		i, _ := tokenIndex(d.Tokens, t.Pos.Offset)
		if !relationArrow(d.Tokens, i) {
			return nil
		}
		text = directiveDescription("by")
	default:
		return nil
	}
	r := navigationSource{text: d.Content}.location(t.Pos, t.Val).Range
	return &Hover{Contents: MarkupContent{Kind: "markdown", Value: text}, Range: &r}
}
