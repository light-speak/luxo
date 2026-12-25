package lsp

import (
	"slices"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

type queryReceiverKind uint8

const (
	queryModel queryReceiverKind = iota + 1
	queryRow
	queryValue
	queryBuilder
)

type queryReceiver struct {
	model *semantic.ResolvedType
	kind  queryReceiverKind
}

type queryCompletionScope struct {
	doc    *Document
	params []*ast.ParamDecl
	body   *ast.Block
}

func (s *Server) queryAwareMemberCompletions(doc *Document, pos Position, cursor editorCursor) []CompletionItem {
	view := doc
	if doc.analysisRevision == 0 && doc.Result != nil {
		// A dot can trigger completion before the debounced analysis publishes
		// its tokens. Keep the resolved declarations and use current offsets.
		current := *doc
		current.Tokens, _ = lexer.New(doc.Content, doc.sourcePath()).Tokenize()
		current.File = nil
		view = &current
	}
	dot := cursor.start - 1
	if dot > 0 && cursor.source[dot-1] == '?' {
		dot--
	}
	index, ok := tokenIndex(view.Tokens, dot)
	if ok && isQueryDot(view.Tokens[index].Type) && view.Result != nil {
		params, body := queryCompletionBody(view.File, dot)
		if body == nil {
			if receiver := unshadowedModelBeforeDot(view, index); receiver.model != nil {
				return s.modelQueryCompletions(receiver)
			}
			params, body = queryCompletionBody(repairMissingMember(view, index), dot)
		}
		receiver := queryReceiverAtDot(view, params, body, index)
		if receiver.model != nil {
			return s.modelQueryCompletions(receiver)
		}
	}
	return slices.DeleteFunc(s.getMemberCompletions(doc, pos), isQueryMethodCompletion)
}

func isQueryMethodCompletion(item CompletionItem) bool {
	return item.Kind == 2 && strings.HasPrefix(item.SortText, "c_")
}

func (s *Server) modelQueryCompletions(receiver queryReceiver) []CompletionItem {
	items := s.getTypeMemberCompletions(receiver.model, receiver.model.Name)
	items = slices.DeleteFunc(items, func(item CompletionItem) bool {
		if !isQueryMethodCompletion(item) {
			return false
		}
		return !receiver.allowsMethod(item.Label)
	})
	if !receiver.allowsMethod("update") {
		return items
	}
	for _, item := range items {
		if item.Label == "update" && isQueryMethodCompletion(item) {
			return items
		}
	}
	// Encrypted models exclude static update from their method list. The
	// generated query and instance mutations can still set encrypted fields.
	return append(items, CompletionItem{Label: "update", Kind: 2, Detail: "update(field: value) — update stored fields / 更新持久字段", SortText: "c_update"})
}

func (receiver queryReceiver) allowsMethod(name string) bool {
	switch name {
	case "save":
		return receiver.kind == queryRow || receiver.kind == queryValue
	case "delete", "update":
		return receiver.kind == queryRow || receiver.kind == queryBuilder
	case "create", "createMany":
		return receiver.kind == queryModel
	default:
		return receiver.kind == queryModel || receiver.kind == queryBuilder
	}
}

// A bare model name can use its declaration when its callable prefix
// contains no matching identifier that could shadow it.
func unshadowedModelBeforeDot(doc *Document, dot int) queryReceiver {
	if !hasNamedQueryReceiver(doc.Tokens, dot) || doc.Result.Scope == nil {
		return queryReceiver{}
	}
	name := doc.Tokens[dot-1].Val
	symbol := doc.Result.Scope.LookupReadOnly(name)
	if symbol == nil || symbol.Kind != semantic.SymModel {
		return queryReceiver{}
	}
	for i := dot - 2; i >= 0; i-- {
		item := doc.Tokens[i]
		if item.Type == token.Api || item.Type == token.Fn {
			break
		}
		if item.Type == token.Ident && item.Val == name {
			return queryReceiver{}
		}
	}
	return modelQueryReceiver(doc, name, queryModel)
}

// A trailing dot makes the parser drop the declaration. Recover its prefix
// from the existing tokens so earlier bindings survive an unfinished body.
func repairMissingMember(doc *Document, dot int) *ast.File {
	start := dot
	for start >= 0 && doc.Tokens[start].Type != token.Api && doc.Tokens[start].Type != token.Fn {
		start--
	}
	if start < 0 {
		return nil
	}
	prefix := doc.Tokens[start : dot+1]
	var stack [16]token.Type
	closers := stack[:0]
	for _, item := range prefix {
		switch item.Type {
		case token.LParen:
			closers = append(closers, token.RParen)
		case token.LBrace:
			closers = append(closers, token.RBrace)
		case token.LBracket:
			closers = append(closers, token.RBracket)
		case token.RParen, token.RBrace, token.RBracket:
			if len(closers) != 0 && closers[len(closers)-1] == item.Type {
				closers = closers[:len(closers)-1]
			}
		}
	}
	tokens := make([]token.Token, 0, len(prefix)+len(closers)+1)
	tokens = append(tokens, prefix...)
	position := doc.Tokens[dot].Pos
	position.Offset++
	position.Col++
	tokens = append(tokens, token.Token{Type: token.Ident, Val: "_completion", Pos: position})
	for _, closer := range slices.Backward(closers) {
		tokens = append(tokens, token.Token{Type: closer, Pos: position})
	}
	file, _ := parser.New(tokens).Parse(doc.sourcePath())
	return file
}

func queryCompletionBody(file *ast.File, offset int) ([]*ast.ParamDecl, *ast.Block) {
	if file == nil {
		return nil, nil
	}
	for _, api := range file.APIs {
		if queryBlockContains(api.Body, offset) {
			return api.Params, api.Body
		}
	}
	for _, fn := range file.Functions {
		if queryBlockContains(fn.Body, offset) {
			return fn.Params, fn.Body
		}
	}
	return nil, nil
}

func queryBlockContains(block *ast.Block, offset int) bool {
	return block != nil && block.Pos.Offset < offset && offset <= block.EndPos.Offset
}

func hasNamedQueryReceiver(tokens []token.Token, dot int) bool {
	return dot > 0 && tokens[dot-1].Type == token.Ident && (dot < 2 || !isQueryDot(tokens[dot-2].Type))
}

func queryReceiverAtDot(doc *Document, params []*ast.ParamDecl, body *ast.Block, dot int) queryReceiver {
	offset := doc.Tokens[dot].Pos.Offset
	var expression ast.Expr
	ast.WalkExprs(body, func(expr ast.Expr) {
		if member, ok := expr.(*ast.MemberExpr); ok && member.Pos.Offset == offset {
			expression = member.Object
		}
	})
	if expression == nil && hasNamedQueryReceiver(doc.Tokens, dot) {
		expression = &ast.Ident{Name: doc.Tokens[dot-1].Val, Pos: doc.Tokens[dot-1].Pos}
	}
	scope := queryCompletionScope{doc, params, body}
	return scope.receiver(expression, offset)
}

func (scope queryCompletionScope) receiver(expression ast.Expr, before int) queryReceiver {
	if expression == nil || expression.IsListType() {
		return queryReceiver{}
	}
	switch expr := expression.(type) {
	case *ast.Ident:
		return scope.name(expr.Name, before)
	case *ast.CallExpr:
		return scope.call(expr, before)
	}
	return modelQueryReceiver(scope.doc, expression.GetTypeTag(), queryValue)
}

func modelQueryReceiver(doc *Document, name string, kind queryReceiverKind) queryReceiver {
	typ := doc.Result.Types[name]
	if typ != nil && typ.Kind == semantic.TypeModel {
		return queryReceiver{model: typ, kind: kind}
	}
	return queryReceiver{}
}

func (scope queryCompletionScope) name(name string, before int) queryReceiver {
	if value := queryCompletionLocal(scope.body, name, before); value != nil {
		if value.Type != nil {
			return queryCompletionDeclared(scope.doc, value.Type)
		}
		receiver := scope.receiver(value.Value, value.Pos.Offset)
		if receiver.kind == queryValue {
			receiver.kind = queryRow
		}
		return receiver
	}
	for _, param := range scope.params {
		if param.Name == name {
			return queryCompletionDeclared(scope.doc, param.Type)
		}
	}
	if scope.doc.Result.Scope != nil {
		if symbol := scope.doc.Result.Scope.LookupReadOnly(name); symbol != nil && symbol.Type != nil && !symbol.Type.IsList {
			if symbol.Kind == semantic.SymModel {
				return modelQueryReceiver(scope.doc, symbol.Type.Name, queryModel)
			}
			return modelQueryReceiver(scope.doc, symbol.Type.Name, queryRow)
		}
	}
	return queryReceiver{}
}

func queryCompletionDeclared(doc *Document, typ *ast.TypeRef) queryReceiver {
	if typ == nil || typ.IsList {
		return queryReceiver{}
	}
	return modelQueryReceiver(doc, typ.Name, queryRow)
}

func queryCompletionLocal(body *ast.Block, name string, before int) *ast.ValStmt {
	if body == nil {
		return nil
	}
	for _, stmt := range slices.Backward(body.Stmts) {
		if stmt.GetPos().Offset >= before {
			continue
		}
		var inner *ast.Block
		switch statement := stmt.(type) {
		case *ast.ValStmt:
			if statement.Name == name {
				return statement
			}
		case *ast.IfStmt:
			inner = statement.Then
		case *ast.ForStmt:
			inner = statement.Body
		}
		if queryBlockContains(inner, before) {
			if value := queryCompletionLocal(inner, name, before); value != nil {
				return value
			}
		}
	}
	return nil
}

func (scope queryCompletionScope) call(call *ast.CallExpr, before int) queryReceiver {
	if target, ok := call.Func.(*ast.MemberExpr); ok {
		switch target.Field {
		case "where", "orderBy", "limit", "offset", "select":
			receiver := scope.receiver(target.Object, before)
			if receiver.kind == queryModel || receiver.kind == queryBuilder {
				receiver.kind = queryBuilder
				return receiver
			}
			return queryReceiver{}
		case "find", "findFirst", "first", "create":
			if target.Field == "find" && slices.ContainsFunc(call.Args, func(arg *ast.NamedArg) bool { return arg.Name == "where" }) {
				return queryReceiver{}
			}
			receiver := scope.receiver(target.Object, before)
			if receiver.kind == queryModel || receiver.kind == queryBuilder {
				receiver.kind = queryValue
				return receiver
			}
			return queryReceiver{}
		}
	}
	return modelQueryReceiver(scope.doc, call.GetTypeTag(), queryValue)
}

func getQueryArgumentContext(doc *Document, pos Position) (string, queryReceiver) {
	cursor, valid := cursorAt(doc.Content, pos)
	if !valid || doc.Result == nil {
		return "", queryReceiver{}
	}
	open := queryArgumentOpen(doc.Tokens, cursor.offset)
	if open < 1 {
		return "", queryReceiver{}
	}
	name := doc.Tokens[open-1].Val
	params, body := queryCompletionBody(doc.File, doc.Tokens[open].Pos.Offset)
	if open >= 2 && isQueryDot(doc.Tokens[open-2].Type) {
		return name, queryReceiverAtDot(doc, params, body, open-2)
	}
	if doc.Result.Scope != nil && doc.Result.Scope.LookupReadOnly(name) != nil {
		return "", queryReceiver{}
	}
	if open+1 < len(doc.Tokens) && doc.Tokens[open+1].Type == token.Ident {
		model := doc.Tokens[open+1]
		scope := queryCompletionScope{doc, params, body}
		return name, scope.name(model.Val, model.Pos.Offset)
	}
	return "", queryReceiver{}
}

func isQueryDot(kind token.Type) bool {
	return kind == token.Dot || kind == token.SafeDot
}

func queryArgumentOpen(tokens []token.Token, offset int) int {
	end, _ := tokenIndex(tokens, offset)
	depth := 0
	for i := end - 1; i >= 0; i-- {
		switch tokens[i].Type {
		case token.RParen:
			depth++
		case token.LParen:
			if depth == 0 {
				return i
			}
			depth--
		}
	}
	return -1
}

func queryFieldCompletions(model *semantic.ResolvedType, method string, params []CompletionItem) []CompletionItem {
	items := make([]CompletionItem, len(params), len(params)+len(model.Fields))
	copy(items, params)
	write := method == "create" || method == "update" || method == "updateMany"
	for _, fields := range append([]*semantic.ResolvedType{model}, model.Parents...) {
		for name, field := range fields.Fields {
			if field != model.LookupField(name) || field.Computed || field.IsMethod || field.Type == nil ||
				field.Type.Kind == semantic.TypeModel || !write && slices.Contains(field.Directives, "encrypt") ||
				write && method != "create" && (name == "where" || slices.Contains(field.Directives, "immutable")) {
				continue
			}
			items = append(items, CompletionItem{Label: name, Kind: 5, Detail: field.Type.Name})
		}
	}
	return items
}
