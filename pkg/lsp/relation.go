package lsp

import (
	"cmp"
	"slices"
	"strings"
	"sync"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

type directiveSite uint8

const (
	anyDirective directiveSite = iota
	modelDirective
	computedDirective
	scalarField
	scalarListField
	autoIntegerField
	autoUUIDField
	numericField
	stringField
	encryptedStringField
	encryptionBlockedStringField
	objectField
	listField
	mappedField
	siteCount
)

func (site directiveSite) accepts(d *semantic.DirectiveDef) bool {
	switch site {
	case anyDirective:
		return true
	case modelDirective:
		return d.Contexts&semantic.OnModel != 0
	case computedDirective:
		return d.Contexts&semantic.OnComputed != 0
	}
	if d.Contexts&semantic.OnField == 0 {
		return false
	}
	if d.Name == "auto" {
		return site == autoIntegerField || site == autoUUIDField
	}
	switch site {
	case autoIntegerField:
		site = numericField
	case autoUUIDField:
		site = scalarField
	case encryptedStringField:
		if d.Name == "encrypt" || semantic.EncryptionConflictsWithDirective(d.Name) {
			return false
		}
		site = stringField
	case encryptionBlockedStringField:
		if d.Name == "encrypt" {
			return false
		}
		site = stringField
	}
	return site.acceptsField(d)
}

func (site directiveSite) acceptsField(d *semantic.DirectiveDef) bool {
	switch d.Name {
	case "length", "uuid":
		return false
	case "by":
		return site == objectField || site == listField
	case "via":
		return site == listField
	case "range":
		return site == numericField
	case "unique", "filterable":
		return site == scalarField || site == numericField || site == stringField
	case "index", "sortable", "brin":
		return site == scalarListField || site == scalarField || site == numericField || site == stringField
	}
	return len(d.TypeConstraint) == 0 || site == stringField && slices.Contains(d.TypeConstraint, "String")
}

// The server only serializes these lists. Prefix matches reuse the sorted,
// immutable registry without rebuilding every item on each keystroke.
var directiveCatalog = sync.OnceValue(func() *[siteCount]struct{ plain, templates []CompletionItem } {
	var catalog [siteCount]struct{ plain, templates []CompletionItem }
	names := semantic.AllDirectiveNames()
	slices.Sort(names)
	for _, name := range names {
		d := semantic.LookupDirective(name)
		plain := CompletionItem{Label: name, Kind: 14, Detail: "@" + name + " — " + d.Description}
		for site := range siteCount {
			if site.accepts(d) {
				catalog[site].plain = append(catalog[site].plain, plain)
				catalog[site].templates = append(catalog[site].templates, directiveTemplate(site, plain))
			}
		}
	}
	return &catalog
})

func directiveTemplate(site directiveSite, item CompletionItem) CompletionItem {
	switch item.Label {
	case "by":
		item.InsertText = "by(${1:localField} -> ${2:targetField})$0"
	case "via":
		item.InsertText = "via(${1:collection}.${2:member})$0"
	case "unique", "index":
		if site == modelDirective {
			item.InsertText = item.Label + "(fields: [${1:firstField}, ${2:secondField}])$0"
		}
	}
	if item.InsertText != "" {
		item.Kind, item.InsertTextFormat = 15, 2
	}
	return item
}

// Skip complete modifiers while looking back to the declared field type.
func precedingAnnotation(tokens []token.Token, at int) (int, directiveSite, bool) {
	site := stringField
	separated := false
	for at >= 2 {
		name := previousNonComment(tokens, at-1)
		// Comments outside annotation arguments may end the field declaration.
		separated = separated || name != at-1
		if name < 1 {
			break
		}
		if tokens[name].Type == token.RBrace {
			name = beforeAnnotationGroup(tokens, name, token.LBrace, token.RBrace)
		}
		if name >= 1 && tokens[name].Type == token.RParen {
			name = beforeAnnotationGroup(tokens, name, token.LParen, token.RParen)
		}
		if name < 1 || tokens[name-1].Type != token.At {
			break
		}
		switch tokens[name].Val {
		case "by", "via":
			return -1, mappedField, separated
		case "encrypt":
			site = encryptedStringField
		default:
			if site != encryptedStringField && semantic.EncryptionConflictsWithDirective(tokens[name].Val) {
				site = encryptionBlockedStringField
			}
		}
		at = name - 1
	}
	return previousNonComment(tokens, at-1), site, separated
}

func beforeAnnotationGroup(tokens []token.Token, close int, openKind, closeKind token.Type) int {
	depth := 1
	for i := close - 1; i >= 0; i-- {
		switch tokens[i].Type {
		case closeKind:
			depth++
		case openKind:
			depth--
			if depth == 0 {
				return previousNonComment(tokens, i-1)
			}
		}
	}
	return -1
}

func previousNonComment(tokens []token.Token, i int) int {
	for i >= 0 && (tokens[i].Type == token.Comment || tokens[i].Type == token.DocComment) {
		i--
	}
	return i
}

// The model header ends at its opening brace.
func modelHeaderStart(tokens []token.Token, i int) int {
	if i >= 0 && tokens[i].Type == token.LBrace {
		i, _, _ = precedingAnnotation(tokens, i)
	}
	for i > 0 && (tokens[i].Type == token.Ident || tokens[i].Type == token.Error) {
		prev := previousNonComment(tokens, i-1)
		if prev < 0 {
			break
		}
		switch tokens[prev].Type {
		case token.Model:
			return prev
		case token.Colon, token.Comma:
			i = previousNonComment(tokens, prev-1)
		default:
			return -1
		}
	}
	return -1
}

func declarationBefore[T any](declarations []*T, offset int, position func(*T) int) *T {
	index, _ := slices.BinarySearchFunc(declarations, offset, func(declaration *T, offset int) int {
		return cmp.Compare(position(declaration), offset)
	})
	if index == 0 {
		return nil
	}
	return declarations[index-1]
}

func hasDirectiveAt(directives []*ast.Directive, offset int) bool {
	_, found := slices.BinarySearchFunc(directives, offset, func(directive *ast.Directive, offset int) int {
		return cmp.Compare(directive.Pos.Offset, offset)
	})
	return found
}

func parsedAnnotationSite(doc *Document, file *ast.File, offset int, site directiveSite) directiveSite {
	if model := declarationBefore(file.Models, offset, func(d *ast.ModelDecl) int { return d.Pos.Offset }); model != nil {
		if hasDirectiveAt(model.Directives, offset) {
			return modelDirective
		}
		if field := parsedFieldAnnotationSite(doc, model.Fields, offset, site); field != anyDirective {
			return field
		}
	}
	if typ := declarationBefore(file.Types, offset, func(d *ast.TypeDecl) int { return d.Pos.Offset }); typ != nil {
		if field := parsedFieldAnnotationSite(doc, typ.Fields, offset, site); field != anyDirective {
			return field
		}
	}
	if iface := declarationBefore(file.Interfaces, offset, func(d *ast.InterfaceDecl) int { return d.Pos.Offset }); iface != nil {
		if field := parsedFieldAnnotationSite(doc, iface.Fields, offset, site); field != anyDirective {
			return field
		}
	}
	if extension := declarationBefore(file.Extends, offset, func(d *ast.ExtendDecl) int { return d.Pos.Offset }); extension != nil {
		return parsedFieldAnnotationSite(doc, extension.Fields, offset, site)
	}
	return anyDirective
}

func parsedFieldAnnotationSite(doc *Document, fields []*ast.FieldDecl, offset int, site directiveSite) directiveSite {
	field := declarationBefore(fields, offset, func(d *ast.FieldDecl) int { return d.Pos.Offset })
	if field == nil {
		return anyDirective
	}
	if field.Computed != nil && hasDirectiveAt(field.Computed.Directives, offset) {
		return computedDirective
	}
	if !hasDirectiveAt(field.Directives, offset) {
		return anyDirective
	}
	return fieldAnnotationSite(doc, field.Type.Name, site, field.Type.IsList, field.Type.Nullable, field.Default != nil)
}

func resolvedAnnotationSite(doc *Document, tokens []token.Token, at int, site directiveSite) directiveSite {
	position := tokens[at].Pos
	if doc.analysisRevision != 0 {
		if found := parsedAnnotationSite(doc, doc.File, position.Offset, site); found != anyDirective {
			return found
		}
		if len(doc.parseErrors) == 0 {
			return anyDirective
		}
	}
	start, brace := containingAnnotationHeader(tokens, at)
	if start < 0 {
		return anyDirective
	}
	header, members := tokens[start:brace+1], tokens[brace+1:at+1]
	// Keep the declaration kind and the current field. An unfinished sibling
	// must neither hide this field nor make each completion parse it again.
	if member := precedingAnnotationField(members); member > 0 {
		members = members[member:]
	}
	prefix := make([]token.Token, 0, len(header)+len(members)+2)
	prefix = append(prefix, header...)
	prefix = append(prefix, members...)
	offset := position.Offset
	position.Offset++
	position.Col++
	prefix = append(prefix, token.Token{Type: token.Ident, Val: "_editor", Pos: position},
		token.Token{Type: token.RBrace, Pos: position})
	file, _ := parser.New(prefix).Parse(doc.sourcePath())
	return parsedAnnotationSite(doc, file, offset, site)
}

func precedingAnnotationField(members []token.Token) int {
	depth := 0
	for i := len(members) - 2; i > 0; i-- {
		switch members[i].Type {
		case token.RBrace, token.RParen, token.RBracket:
			depth++
		case token.LBrace, token.LParen, token.LBracket:
			depth--
		case token.Colon:
			if depth == 0 {
				field := previousNonComment(members, i-1)
				if val := previousNonComment(members, field-1); val >= 0 && members[val].Type == token.Val {
					return val
				}
				return field
			}
		}
	}
	return -1
}

func annotationHeaderStart(tokens []token.Token, brace int) int {
	if model := modelHeaderStart(tokens, brace); model >= 0 {
		return model
	}
	name := previousNonComment(tokens, brace-1)
	if name >= 0 && tokens[name].Type == token.Gt {
		name = beforeAnnotationGroup(tokens, name, token.Lt, token.Gt)
	}
	if name < 1 || tokens[name].Type != token.Ident && tokens[name].Type != token.Error {
		return -1
	}
	keyword := previousNonComment(tokens, name-1)
	if keyword < 0 {
		return -1
	}
	switch tokens[keyword].Type {
	case token.KwType, token.Interface, token.Extend:
		return keyword
	}
	return -1
}

func containingAnnotationHeader(tokens []token.Token, at int) (start, brace int) {
	depth := 0
	for i := at - 1; i >= 0; i-- {
		switch tokens[i].Type {
		case token.RBrace, token.RParen, token.RBracket:
			depth++
		case token.LBrace, token.LParen, token.LBracket:
			if depth == 0 {
				if tokens[i].Type == token.LBrace {
					return annotationHeaderStart(tokens, i), i
				}
				return -1, -1
			}
			depth--
		case token.Model, token.Interface, token.Enum, token.Sealed, token.KwType, token.Api, token.Fn,
			token.Error, token.Event, token.On, token.Middleware, token.Extend, token.Override, token.Use, token.Var:
			if depth == 0 {
				return -1, -1
			}
		}
	}
	return -1, -1
}

// Common field and model headers can be classified directly from tokens.
// Defaults and ambiguous boundaries use the parser's annotation placement.
func annotationSite(doc *Document, tokens []token.Token, at int) directiveSite {
	i, site, separated := precedingAnnotation(tokens, at)
	if site == mappedField && !separated {
		return mappedField
	}
	if modelHeaderStart(tokens, i) >= 0 {
		return modelDirective
	}
	nullable := i >= 0 && tokens[i].Type == token.Question
	if nullable {
		i--
	}
	list := i >= 2 && tokens[i].Type == token.RBracket && tokens[i-2].Type == token.LBracket
	if list {
		i--
	}
	colon := i - 1
	if list {
		colon--
	}
	field := colon >= 1 && tokens[colon].Type == token.Colon && tokens[colon-1].Type != token.RParen && tokens[i].Type == token.Ident
	if separated || !field {
		if found := resolvedAnnotationSite(doc, tokens, at, site); found != anyDirective {
			return found
		}
	}
	if site == mappedField {
		return mappedField
	}
	if !field {
		return anyDirective
	}
	return fieldAnnotationSite(doc, tokens[i].Val, site, list, nullable, false)
}

func fieldAnnotationSite(doc *Document, name string, site directiveSite, list, nullable, hasDefault bool) directiveSite {
	if !list {
		switch name {
		case "String":
			return site
		case "UUID":
			if !hasDefault {
				return autoUUIDField
			}
		case "Int", "Float":
			if name == "Int" && !nullable && !hasDefault {
				return autoIntegerField
			}
			return numericField
		}
	}
	scalar := semantic.IsBuiltinTypeName(name)
	if !scalar && doc.Result != nil {
		typ := doc.Result.Types[name]
		scalar = typ != nil && typ.Kind != semantic.TypeModel
	}
	if scalar {
		if list {
			return scalarListField
		}
		return scalarField
	}
	if list && !nullable {
		return listField
	}
	return objectField
}

func directiveCompletions(site directiveSite, prefix string, snippets bool) []CompletionItem {
	set := directiveCatalog()[site]
	items := set.plain
	if snippets {
		items = set.templates
	}
	if prefix == "" {
		return items
	}
	first, _ := slices.BinarySearchFunc(items, prefix, func(item CompletionItem, name string) int { return cmp.Compare(item.Label, name) })
	last := first
	for last < len(items) && strings.HasPrefix(items[last].Label, prefix) {
		last++
	}
	return items[first:last]
}

func (s *Server) annotationCompletions(doc *Document, c editorCursor) ([]CompletionItem, bool) {
	if c.after('@') {
		tokens, index, found := doc.atToken(c.start - 1)
		if !found {
			return nil, true
		}
		withSnippet := s.snippets.Load() && !hasDirectiveArguments(tokens, index, c.end)
		return directiveCompletions(annotationSite(doc, tokens, index), c.prefix(), withSnippet), true
	}
	query, ok := relationQueryAt(doc, c)
	if !ok {
		return nil, false
	}
	return query.complete(c.prefix()), true
}

// Ignore whitespace and comments without rescanning the document. The cursor
// may be inside the name or immediately after a bare '@'.
func hasDirectiveArguments(tokens []token.Token, at, end int) bool {
	i := at + 1
	if i < len(tokens) && tokens[i].Pos.Offset < end {
		i++
	}
	i = token.SkipComments(tokens, i)
	return i < len(tokens) && tokens[i].Type == token.LParen
}

// During debounce the document carries tokens from the last published version.
// Only re-lex a pending edit if it actually looks like a directive.
func (d *Document) atToken(offset int) ([]token.Token, int, bool) {
	tokens := d.Tokens
	if d.analysisRevision == 0 {
		tokens, _ = lexer.New(d.Content, d.sourcePath()).Tokenize()
	}
	index, found := tokenIndex(tokens, offset)
	return tokens, index, found && tokens[index].Type == token.At
}

type relationQuery struct {
	result                   *semantic.Result
	models                   map[string]*ast.ModelDecl
	owner                    *ast.ModelDecl
	field                    *ast.FieldDecl
	directive, first, target string
}

func relationTokenSite(doc *Document, c editorCursor) ([]token.Token, int, bool) {
	before := c.source[:c.start]
	at := strings.LastIndexByte(before, '@')
	if at < 0 {
		return nil, -1, false
	}
	prefix := before[at:]
	plain := relationPrefix(prefix) && !strings.ContainsAny(prefix, ")}")
	// Text resembling an annotation or its closing delimiter can be inside a
	// comment. Validate such ambiguous prefixes against real lexer tokens.
	if !plain {
		if strings.IndexByte(before, '/') < 0 {
			return nil, -1, false
		}
		if doc.analysisRevision != 0 {
			return doc.Tokens, precedingRelationAnnotation(doc.Tokens, c.start), false
		}
		if !relationCommentPrefix(before) {
			return nil, -1, false
		}
	}
	tokens := doc.Tokens
	if doc.analysisRevision == 0 {
		tokens, _ = lexer.New(doc.Content, doc.sourcePath()).Tokenize()
	}
	if plain {
		if i, found := tokenIndex(tokens, at); found && tokens[i].Type == token.At {
			return tokens, i, true
		}
	}
	i := precedingRelationAnnotation(tokens, c.start)
	return tokens, i, plain && !strings.ContainsRune(prefix, '\n')
}

func relationCommentPrefix(before string) bool {
	at := max(strings.LastIndex(before, "@by"), strings.LastIndex(before, "@via"))
	if at < 0 {
		return false
	}
	prefix := before[at:]
	if close := strings.IndexAny(prefix, ")}"); close >= 0 {
		if strings.Contains(prefix[close:], "*/") {
			return true
		}
		prefix = prefix[:close]
	}
	line := strings.LastIndexByte(before[:at], '\n') + 1
	return strings.Contains(prefix, "/*") || strings.Contains(prefix, "//") || strings.Contains(before[line:at], "//") ||
		strings.LastIndex(before[:at], "/*") > strings.LastIndex(before[:at], "*/")
}

func relationPrefix(prefix string) bool {
	for _, directive := range []string{"@by", "@via"} {
		if after, ok := strings.CutPrefix(prefix, directive); ok {
			return after == "" || strings.ContainsRune("( \t\r\n", rune(after[0]))
		}
	}
	return false
}

func precedingRelationAnnotation(tokens []token.Token, offset int) int {
	i, _ := tokenIndex(tokens, offset)
	for i--; i >= 0; i-- {
		switch tokens[i].Type {
		case token.At:
			if i+1 < len(tokens) && (tokens[i+1].Val == "by" || tokens[i+1].Val == "via") {
				return i
			}
			return -1
		case token.RParen, token.LBrace, token.RBrace:
			return -1
		}
	}
	return -1
}

func cursorInComment(tokens []token.Token, c editorCursor) bool {
	i, exact := tokenIndex(tokens, c.offset)
	if !exact {
		i--
	}
	if i < 0 || (tokens[i].Type != token.Comment && tokens[i].Type != token.DocComment) {
		return false
	}
	comment := tokens[i]
	source := c.source[comment.Pos.Offset:]
	if strings.HasPrefix(source, "/*") {
		return c.offset-comment.Pos.Offset < len(comment.Val)+4
	}
	lineEnd := strings.IndexByte(source, '\n')
	return lineEnd < 0 || c.offset-comment.Pos.Offset <= lineEnd
}

// The only accepted cursors are the two key slots or the two path segments.
func relationQueryAt(doc *Document, c editorCursor) (relationQuery, bool) {
	tokens, i, textHint := relationTokenSite(doc, c)
	if i < 0 {
		return relationQuery{}, textHint
	}
	at := tokens[i].Pos.Offset
	if strings.IndexByte(c.source[at:c.offset], '/') >= 0 && cursorInComment(tokens, c) {
		return relationQuery{}, true
	}
	q, next, active := relationSlot(tokens, i, c.start)
	if next == 0 {
		return relationQuery{}, active
	}
	var files []*ast.File
	if doc.File != nil {
		files = []*ast.File{doc.File}
	}
	if doc.Result != nil && len(doc.Result.Files) > 0 {
		files = doc.Result.Files
	}
	if doc.analysisRevision != 0 {
		q.owner, q.field = relationOwner(doc.File, at)
	}
	if q.field == nil {
		file := completeRelationModel(doc, tokens, i, next)
		q.owner, q.field = relationOwner(file, at)
		if q.field == nil {
			return relationQuery{}, true
		}
		files = append(slices.Clip(files), file)
	}
	q.models = inferred.Models(files)
	q.result = doc.Result
	q.owner = q.models[q.owner.Name]
	return q, true
}

func relationSlot(tokens []token.Token, i, start int) (relationQuery, int, bool) {
	if len(tokens)-i < 3 || tokens[i+2].Type != token.LParen || tokens[i+2].Pos.Offset >= start {
		return relationQuery{}, 0, false
	}
	q := relationQuery{directive: tokens[i+1].Val}
	first := token.SkipComments(tokens, i+3)
	if first == len(tokens) {
		return q, first, true
	}
	separator := skipRelationArgument(tokens, first)
	expected := token.Dot
	if q.directive == "by" {
		expected = token.Arrow
	}
	right, validSeparator := separator, separator < len(tokens) && tokens[separator].Type == expected
	after := separator
	if validSeparator {
		right = token.SkipComments(tokens, separator+1)
		after = skipRelationArgument(tokens, right)
		if q.directive == "by" && after > right {
			q.target = tokens[right].Val
		}
	}
	after = skipRelationToken(tokens, after, token.RParen)
	if tokens[first].Pos.Offset >= start {
		return q, after, true
	}
	if validSeparator && tokens[separator].Pos.Offset < start && (right == len(tokens) || tokens[right].Pos.Offset >= start) {
		q.first = tokens[first].Val
		return q, after, true
	}
	return relationQuery{}, 0, true
}

func skipRelationArgument(tokens []token.Token, i int) int {
	if i+1 < len(tokens) && tokens[i+1].Type == token.Colon {
		return i
	}
	return skipRelationToken(tokens, i, token.Ident)
}

func skipRelationToken(tokens []token.Token, i int, kind token.Type) int {
	if i < len(tokens) && tokens[i].Type == kind {
		return token.SkipComments(tokens, i+1)
	}
	return i
}

func relationOwner(file *ast.File, offset int) (*ast.ModelDecl, *ast.FieldDecl) {
	if file != nil {
		for _, m := range file.Models {
			for _, f := range m.Fields {
				for _, dir := range f.Directives {
					if dir.Pos.Offset == offset {
						return m, f
					}
				}
			}
		}
	}
	return nil, nil
}

// Replace the unfinished argument with a marker. Parse only its containing
// model, keeping all other declarations and the published snapshot unchanged.
func completeRelationModel(doc *Document, tokens []token.Token, at, next int) *ast.File {
	start := at - 1
	for start >= 0 && tokens[start].Type != token.Model {
		start--
	}
	if start < 0 {
		return nil
	}
	last := closingModelBrace(tokens, start)
	if last < next {
		return nil
	}
	patched := make([]token.Token, 0, last-start+2)
	patched = append(patched, tokens[start:at+1]...)
	patched = append(patched, token.Token{Type: token.Ident, Val: "cursor", Pos: tokens[at+1].Pos})
	patched = append(patched, tokens[next:last]...)
	patched = append(patched, token.Token{Type: token.RBrace, Pos: tokens[min(last, len(tokens)-1)].Pos})
	file, _ := parser.New(patched).Parse(doc.sourcePath())
	return file
}

func closingModelBrace(tokens []token.Token, start int) int {
	depth := 0
	for i := start; i < len(tokens); i++ {
		switch tokens[i].Type {
		case token.LBrace:
			depth++
		case token.RBrace:
			depth--
			if depth == 0 {
				return i
			}
		case token.EOF:
			return i
		}
	}
	return len(tokens)
}

func (q relationQuery) candidates() *ast.ModelDecl {
	if q.field == nil || q.field.Type == nil {
		return nil
	}
	if q.first == "" {
		return q.owner
	}
	if q.directive == "by" {
		return q.models[q.field.Type.Name]
	}
	root := relationField(q.owner, q.first)
	if !q.direct(root, true) {
		return nil
	}
	return q.models[root.Type.Name]
}

func relationField(owner *ast.ModelDecl, name string) *ast.FieldDecl {
	if owner != nil {
		for _, field := range owner.Fields {
			if field.Name == name {
				return field
			}
		}
	}
	return nil
}

func (q relationQuery) direct(field *ast.FieldDecl, collection bool) bool {
	if field == nil || field == q.field || field.Computed != nil || field.Type == nil || field.Type.IsList != collection {
		return false
	}
	target := q.models[field.Type.Name]
	if target == nil || target.Pos.File == "" || q.result.ModuleForFile(target.Pos.File).Name != q.result.ModuleForFile(q.owner.Pos.File).Name {
		return false
	}
	for _, d := range field.Directives {
		if inferred.BlocksViaHop(d.Name) {
			return false
		}
	}
	return true
}

func (q relationQuery) leadsToTarget(field *ast.FieldDecl) bool {
	if !q.field.Type.IsList || q.field.Type.Nullable {
		return false
	}
	if q.first != "" {
		return q.direct(field, false) && field.Type.Name == q.field.Type.Name
	}
	if !q.direct(field, true) {
		return false
	}
	for _, leaf := range q.models[field.Type.Name].Fields {
		if q.direct(leaf, false) && leaf.Type.Name == q.field.Type.Name {
			return true
		}
	}
	return false
}

func storedKey(field *ast.FieldDecl) bool {
	if field == nil || field.Type == nil || field.Computed != nil || field.Type.IsList || !inferred.RelationKeyType(field.Type.Name) {
		return false
	}
	for _, directive := range field.Directives {
		if directive.Name == "encrypt" {
			return false
		}
	}
	return true
}

func (q relationQuery) collectKeyTypes(keys map[string]bool) {
	target := q.models[q.field.Type.Name]
	if q.first != "" {
		if local := relationField(q.owner, q.first); storedKey(local) {
			keys[local.Type.Name] = true
		}
		return
	}
	if remote := relationField(target, q.target); remote != nil {
		if storedKey(remote) {
			keys[remote.Type.Name] = true
		}
		return
	}
	for _, f := range target.Fields {
		if storedKey(f) {
			keys[f.Type.Name] = true
		}
	}
}

func (q relationQuery) complete(prefix string) []CompletionItem {
	source := q.candidates()
	if source == nil || q.models[q.field.Type.Name] == nil {
		return nil
	}
	var keys map[string]bool
	if q.directive == "by" {
		keys = make(map[string]bool, 3)
		q.collectKeyTypes(keys)
	}
	var items []CompletionItem
	for _, f := range source.Fields {
		if !strings.HasPrefix(f.Name, prefix) {
			continue
		}
		if q.directive == "via" {
			if !q.leadsToTarget(f) {
				continue
			}
		} else if !storedKey(f) || !keys[f.Type.Name] {
			continue
		}
		items = append(items, CompletionItem{Label: f.Name, Kind: 5, Detail: source.Name + "." + f.Name + ": " + typeRefToString(f.Type), Documentation: f.Doc})
	}
	return items
}

func relationReference(doc *Document, pos Position, word string) (string, *ast.FieldDecl, bool) {
	cursor, _ := cursorAt(doc.Content, pos)
	q, handled := relationQueryAt(doc, cursor)
	source := q.candidates()
	if !handled {
		source = modelKeyOwner(doc, cursor, word)
		if source == nil {
			return "", nil, false
		}
		if len(source.Parents) != 0 {
			q.models = inferred.Models(doc.Result.Files)
			source = q.models[source.Name]
		}
	}
	field := relationField(source, word)
	if field == nil {
		return "", nil, true
	}
	name, start := source.Name, -1
	for _, m := range q.models {
		if m.Pos.File == field.Pos.File && m.Pos.Offset <= field.Pos.Offset && m.Pos.Offset > start && slices.Contains(m.Fields, field) {
			name, start = m.Name, m.Pos.Offset
		}
	}
	return name, field, true
}

func modelKeyOwner(doc *Document, cursor editorCursor, word string) *ast.ModelDecl {
	if doc.File == nil || doc.Result == nil || doc.analysisRevision == 0 {
		return nil
	}
	offset := cursor.start
	if cursor.after('"') {
		offset--
	}
	model := declarationBefore(doc.File.Models, offset, func(m *ast.ModelDecl) int { return m.Pos.Offset })
	if model == nil {
		return nil
	}
	key := declarationBefore(model.Directives, offset, func(d *ast.Directive) int { return d.Pos.Offset })
	for _, item := range key.IndexFields() {
		if item.GetPos().Offset == offset && ast.IndexFieldName(item) == word {
			return model
		}
	}
	return nil
}
