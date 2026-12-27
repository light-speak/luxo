package lsp

import (
	"slices"
	"strings"

	"github.com/light-speak/luxo/internal/builtin"
	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lexer"
	"github.com/light-speak/luxo/pkg/parser"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

type queryReceiverKind uint8

const (
	queryFields queryReceiverKind = iota
	queryModel
	queryRow
	queryValue
	queryBuilder
	queryGrouped
	queryBlockedGroup
	queryList
)

type queryReceiver struct {
	model *semantic.ResolvedType
	kind  queryReceiverKind
}

type queryCompletionScope struct {
	doc      *Document
	params   []*ast.ParamDecl
	body     *ast.Block
	api      *ast.ApiDecl
	listener *ast.OnDecl
}

func queryCompletionView(doc *Document) *Document {
	if doc.analysisRevision != 0 || doc.Result == nil {
		return doc
	}
	// Keep resolved declarations while token and AST positions catch up.
	current := *doc
	current.Tokens, _ = lexer.New(doc.Content, doc.sourcePath()).Tokenize()
	current.File = nil
	return &current
}

func (s *Server) queryAwareMemberCompletions(doc *Document, pos Position, cursor editorCursor, dot int) ([]CompletionItem, bool) {
	view := queryCompletionView(doc)
	index, ok := tokenIndex(view.Tokens, dot)
	if isIntDurationCompletion(view.Tokens, dot, index, ok) {
		return getIntDurationProperties(), true
	}
	memberContext := ok && isQueryDot(view.Tokens[index].Type)
	if memberContext && view.Result != nil {
		scope := queryCompletionScopeAt(view, view.File, dot)
		var repaired *ast.File
		if scope.body == nil {
			if receiver := unshadowedModelBeforeDot(view, index); receiver.model != nil {
				return s.modelQueryCompletions(receiver.forAccess(view.Tokens[index].Type == token.SafeDot), false), true
			}
			repaired = repairMissingMember(view, index)
			scope = queryCompletionScopeAt(view, repaired, dot)
		}
		if namespace, direct := reservedNamespaceAtDot(scope, index); namespace != "" {
			if direct && (namespace == "json" || namespace == "time" || builtin.UtilityNamespace(namespace)) {
				return getStdlibModuleMethods(namespace), true
			}
			return nil, true
		}
		receiver, expression := scope.receiverAtDot(index)
		if receiver.model != nil {
			return s.modelQueryCompletions(receiver, scope.excludesLoad(receiver)), true
		}
		if completions, handled := s.timeMemberCompletions(scope, index, expression, repaired); handled {
			return completions, true
		}
		if scope.body != nil && hasNamedQueryReceiver(view.Tokens, index) {
			// A lexical binding with the model's name must not get its fields
			// from the fallback's global type lookup.
			if typ := view.Result.Types[view.Tokens[index-1].Val]; typ != nil && typ.Kind == semantic.TypeModel {
				return nil, true
			}
		}
		if enum := scope.enumDeclarationAtDot(index); enum != nil {
			if view.Tokens[index].Type == token.SafeDot {
				return nil, true
			}
			return getEnumMemberCompletions(enum), true
		}
	}
	if !memberContext && !cursor.after('.') {
		return nil, false
	}
	return slices.DeleteFunc(s.getMemberCompletions(doc, pos), isQueryMethodCompletion), true
}

func (scope queryCompletionScope) enumDeclarationAtDot(dot int) *semantic.ResolvedType {
	doc := scope.doc
	if !hasNamedQueryReceiver(doc.Tokens, dot) {
		return nil
	}
	name := doc.Tokens[dot-1].Val
	enum := doc.Result.Types[name]
	if enum == nil || enum.Kind != semantic.TypeEnum || doc.Result.Scope == nil {
		return nil
	}
	symbol := doc.Result.Scope.LookupReadOnly(name)
	if symbol == nil || symbol.Kind != semantic.SymEnum || scope.hasLocalBinding(name, doc.Tokens[dot].Pos.Offset) {
		return nil
	}
	return enum
}

func isQueryMethodCompletion(item CompletionItem) bool {
	return item.Kind == 2 && strings.HasPrefix(item.SortText, "c_")
}

func (s *Server) modelQueryCompletions(receiver queryReceiver, excludeLoad bool) []CompletionItem {
	switch receiver.kind {
	case queryGrouped:
		return []CompletionItem{{Label: "select", Kind: 2, Detail: "select { ... } — grouped projection / 分组投影"}}
	case queryBlockedGroup:
		return nil
	case queryRow, queryValue:
		if !receiver.model.HasDeclaredPrimaryKey() {
			receiver.kind = queryFields
		}
	}
	items := s.getTypeMemberCompletions(receiver.model, receiver.model.Name)
	items = slices.DeleteFunc(items, func(item CompletionItem) bool {
		if !isQueryMethodCompletion(item) {
			return false
		}
		return !receiver.allowsMethod(item.Label)
	})
	if receiver.kind == queryModel {
		if excludeLoad {
			return items
		}
		return append(items, CompletionItem{
			Label: "load", Kind: 2, SortText: "c_load",
			Detail: "load(field: value) — batch by named keys or pass a declared primary key / 按命名字段批量读取，也可传入已声明的主键值",
		})
	}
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
		return receiver.kind == queryRow || receiver.kind == queryValue || receiver.kind == queryBuilder
	case "create", "createMany":
		return receiver.kind == queryModel
	default:
		return receiver.kind == queryModel || receiver.kind == queryBuilder
	}
}

func (receiver queryReceiver) forAccess(safe bool) queryReceiver {
	if safe && receiver.kind == queryModel {
		receiver.kind = queryFields
	}
	return receiver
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
		if isQueryCompletionCallable(item.Type) {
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
	position := doc.Tokens[dot].Pos
	position.Offset++
	position.Col++
	return repairQueryPrefix(doc, dot+1, position, token.Token{Type: token.Ident, Val: "_completion", Pos: position})
}

func repairQueryPrefix(doc *Document, end int, position token.Position, suffix ...token.Token) *ast.File {
	start := end - 1
	for start >= 0 && !isQueryCompletionCallable(doc.Tokens[start].Type) && doc.Tokens[start].Type != token.Model {
		start--
	}
	if start < 0 {
		return nil
	}
	prefix := doc.Tokens[start:end]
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
	tokens := make([]token.Token, 0, len(prefix)+len(closers)+len(suffix))
	tokens = append(tokens, prefix...)
	tokens = append(tokens, suffix...)
	for _, closer := range slices.Backward(closers) {
		tokens = append(tokens, token.Token{Type: closer, Pos: position})
	}
	file, _ := parser.New(tokens).Parse(doc.sourcePath())
	return file
}

func isQueryCompletionCallable(kind token.Type) bool {
	return kind == token.Api || kind == token.Fn || kind == token.Middleware || kind == token.On
}

func queryCompletionScopeAt(doc *Document, file *ast.File, offset int) queryCompletionScope {
	scope := queryCompletionScope{doc: doc}
	if file == nil {
		return scope
	}
	for _, api := range file.APIs {
		if queryBlockContains(api.Body, offset) {
			scope.params, scope.body, scope.api = api.Params, api.Body, api
			return scope
		}
	}
	for _, fn := range file.Functions {
		if queryBlockContains(fn.Body, offset) {
			scope.params, scope.body = fn.Params, fn.Body
			return scope
		}
	}
	for _, middleware := range file.Middlewares {
		if queryBlockContains(middleware.Body, offset) {
			scope.body = middleware.Body
			return scope
		}
	}
	for _, listener := range file.Listeners {
		if queryBlockContains(listener.Body, offset) {
			scope.listener, scope.body = listener, listener.Body
			return scope
		}
	}
	for _, model := range file.Models {
		for _, field := range model.Fields {
			for _, directive := range field.Directives {
				if queryBlockContains(directive.Body, offset) {
					scope.body = directive.Body
					return scope
				}
			}
		}
	}
	return scope
}

func (scope queryCompletionScope) excludesLoad(receiver queryReceiver) bool {
	if receiver.kind != queryModel || scope.api == nil || scope.api.ReturnType == nil {
		return false
	}
	model, result := receiver.model.Name, scope.api.ReturnType.Name
	var bound bool
	for _, directive := range scope.api.Directives {
		switch directive.Name {
		case "native":
			return false
		case "scope":
			if len(directive.Args) == 0 {
				return false
			}
			for _, arg := range directive.Args {
				if inferred.ScopeApplicationName(arg) == "" {
					return false
				}
				// Scalar APIs use the compiler's binding. A repaired
				// model-returning API can identify the model by its return type.
				bound = bound || result == model || arg.Value.GetTypeTag() == model
			}
		}
	}
	return bound
}

func queryBlockContains(block *ast.Block, offset int) bool {
	return block != nil && block.Pos.Offset < offset && offset <= block.EndPos.Offset
}

func hasNamedQueryReceiver(tokens []token.Token, dot int) bool {
	return dot > 0 && tokens[dot-1].Type == token.Ident && (dot < 2 || !isQueryDot(tokens[dot-2].Type))
}

func (scope queryCompletionScope) receiverAtDot(dot int) (queryReceiver, ast.Expr) {
	doc := scope.doc
	offset := doc.Tokens[dot].Pos.Offset
	var expression ast.Expr
	var inCollectionLambda bool
	ast.WalkExprs(scope.body, func(expr ast.Expr) {
		if expression != nil {
			return
		}
		switch node := expr.(type) {
		case *ast.MemberExpr:
			if node.Pos.Offset == offset {
				expression = node.Object
			}
		case *ast.CallExpr:
			inCollectionLambda = inCollectionLambda || queryCollectionLambdaContains(node, offset)
		}
	})
	memberReceiver := expression
	if expression == nil && hasNamedQueryReceiver(doc.Tokens, dot) {
		expression = &ast.Ident{Name: doc.Tokens[dot-1].Val, Pos: doc.Tokens[dot-1].Pos}
	}
	if call, ok := expression.(*ast.CallExpr); ok {
		if group, ok := call.Func.(*ast.MemberExpr); ok && group.Field == "groupBy" {
			receiver := scope.receiver(group.Object, offset).forAccess(group.SafeCall)
			if receiver.kind == queryModel || receiver.kind == queryBuilder {
				receiver.kind = queryGrouped
				if inCollectionLambda {
					receiver.kind = queryBlockedGroup
				}
				return receiver, memberReceiver
			}
		}
	}
	receiver := scope.receiver(expression, offset)
	if receiver.kind == queryList {
		return queryReceiver{}, memberReceiver
	}
	return receiver.forAccess(doc.Tokens[dot].Type == token.SafeDot), memberReceiver
}

// Recognize the executable callback body even in the repaired, untyped AST.
func queryCollectionLambdaContains(call *ast.CallExpr, offset int) bool {
	if len(call.Args) != 1 || call.Args[0].Name != "" {
		return false
	}
	lambda, ok := call.Args[0].Value.(*ast.LambdaExpr)
	if !ok || !queryBlockContains(lambda.Body, offset) {
		return false
	}
	member, ok := call.Func.(*ast.MemberExpr)
	return ok && builtin.CollectionMethod(member.Field) == builtin.CollectionLambda
}

func groupedSelectHover(doc *Document, pos Position) string {
	cursor, valid := cursorAt(doc.Content, pos)
	if !valid || doc.File == nil {
		return ""
	}
	index, exact := tokenIndex(doc.Tokens, cursor.start)
	if !exact || index == 0 || !isQueryDot(doc.Tokens[index-1].Type) {
		return ""
	}
	dot := index - 1
	scope := queryCompletionScopeAt(doc, doc.File, doc.Tokens[dot].Pos.Offset)
	if receiver, _ := scope.receiverAtDot(dot); receiver.kind == queryGrouped {
		return memberMethodDescription("select")
	}
	return ""
}

func (scope queryCompletionScope) receiver(expression ast.Expr, before int) queryReceiver {
	if expression == nil {
		return queryReceiver{}
	}
	if expression.IsListType() {
		if expression.IsModelType() && !expression.IsQueryBuilderType() {
			return modelQueryReceiver(scope.doc, expression.GetTypeTag(), queryList)
		}
		return queryReceiver{}
	}
	switch expr := expression.(type) {
	case *ast.Ident:
		if receiver := scope.name(expr.Name, before); receiver.model != nil {
			return receiver
		}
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
	// A declared value can shadow a namespace. Only expose its actual fields.
	if typ != nil && typ.Kind == semantic.TypeCustom && (kind == queryRow || kind == queryValue) {
		return queryReceiver{model: typ, kind: queryFields}
	}
	return queryReceiver{}
}

func (scope queryCompletionScope) name(name string, before int) queryReceiver {
	if value, bound := queryCompletionLocal(scope.body, name, before); bound {
		switch declaration := value.(type) {
		case *ast.ValStmt:
			return scope.localValue(declaration)
		case *ast.ForStmt:
			receiver := scope.receiver(declaration.Collection, declaration.Pos.Offset)
			if receiver.kind == queryList {
				receiver.kind = queryRow
				return receiver
			}
		}
		return queryReceiver{}
	}
	if param := scope.param(name); param != nil {
		return queryCompletionDeclared(scope.doc, param.BindingType())
	}
	if scope.listenerBinds(name) {
		return queryReceiver{}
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

func (scope queryCompletionScope) localValue(value *ast.ValStmt) queryReceiver {
	if value.Type != nil {
		return queryCompletionDeclared(scope.doc, value.Type)
	}
	receiver := scope.receiver(value.Value, value.Pos.Offset)
	switch receiver.kind {
	case queryModel:
		// Naming the model in a local initializer does not declare a model.
		receiver.kind = queryFields
	case queryValue:
		receiver.kind = queryRow
	}
	return receiver
}

func (scope queryCompletionScope) listenerBinds(name string) bool {
	if scope.listener == nil {
		return false
	}
	return slices.Contains(scope.listener.Params, name) || len(scope.listener.Params) == 0 && name == "it"
}

func (scope queryCompletionScope) param(name string) *ast.ParamDecl {
	for _, param := range scope.params {
		if param.Name == name {
			return param
		}
	}
	return nil
}

func (scope queryCompletionScope) hasLocalBinding(name string, before int) bool {
	_, bound := queryCompletionLocal(scope.body, name, before)
	return bound || scope.param(name) != nil || scope.listenerBinds(name)
}

func queryCompletionDeclared(doc *Document, typ *ast.TypeRef) queryReceiver {
	if typ == nil {
		return queryReceiver{}
	}
	if typ.IsList {
		return modelQueryReceiver(doc, typ.Name, queryList)
	}
	return modelQueryReceiver(doc, typ.Name, queryRow)
}

// A binding without a val declaration can still shadow a model or built-in.
func queryCompletionLocal(body *ast.Block, name string, before int) (ast.Stmt, bool) {
	if body == nil {
		return nil, false
	}
	active := true
	for i, stmt := range slices.Backward(body.Stmts) {
		if stmt.GetPos().Offset >= before {
			continue
		}
		if active {
			active = false
			inner, loop, shadows, inside := queryCompletionInner(body.Stmts[i:i+1], name, before)
			if value, bound := queryCompletionLocal(inner, name, before); bound {
				return value, true
			}
			if loop != nil {
				return loop, true
			}
			if shadows {
				return nil, true
			}
			// A local only enters scope after its initializer. In
			// val Row = Row.where(...), the right-hand Row is still the model.
			if inside {
				continue
			}
		}
		if statement, ok := stmt.(*ast.ValStmt); ok {
			if statement.Name == name {
				return statement, true
			}
			if slices.Contains(statement.Names, name) {
				return nil, true
			}
		}
	}
	return nil, false
}

// Find the outermost nested block that contains the cursor. Its own locals
// take precedence over a loop iterator or lambda parameter.
func queryCompletionInner(stmts []ast.Stmt, name string, before int) (inner *ast.Block, loop *ast.ForStmt, shadows, inside bool) {
	check := func(block *ast.Block, iterator *ast.ForStmt, matches bool) {
		if inner == nil && queryBlockContains(block, before) {
			inner, shadows = block, matches
			if matches {
				loop = iterator
			}
		}
	}
	ast.Walk(&ast.Block{Stmts: stmts}, ast.Visitor{
		Stmt: func(stmt ast.Stmt) {
			switch statement := stmt.(type) {
			case *ast.IfStmt:
				check(statement.Then, nil, false)
			case *ast.ForStmt:
				check(statement.Body, statement, statement.VarName == name)
			}
		},
		Expr: func(expr ast.Expr) {
			inside = inside || expr.GetPos().Offset >= before
			switch expression := expr.(type) {
			case *ast.LambdaExpr:
				check(expression.Body, nil, slices.Contains(expression.Params, name) || len(expression.Params) == 0 && name == "it")
			case *ast.TransactionExpr:
				check(expression.Body, nil, false)
			case *ast.AsyncExpr:
				check(expression.Body, nil, false)
			case *ast.AwaitExpr:
				check(expression.Body, nil, false)
			}
		},
	})
	return inner, loop, shadows, inside
}

func (scope queryCompletionScope) call(call *ast.CallExpr, before int) queryReceiver {
	if target, ok := call.Func.(*ast.MemberExpr); ok {
		switch target.Field {
		case "where", "orderBy", "limit", "offset":
			receiver := scope.receiver(target.Object, before).forAccess(target.SafeCall)
			if receiver.kind == queryModel || receiver.kind == queryBuilder {
				receiver.kind = queryBuilder
				return receiver
			}
			return queryReceiver{}
		case "all", "findMany", "createMany", "find", "findFirst", "first", "create":
			receiver := scope.receiver(target.Object, before).forAccess(target.SafeCall)
			if receiver.kind == queryModel || receiver.kind == queryBuilder {
				receiver.kind = queryValue
				switch target.Field {
				case "all", "findMany", "createMany":
					receiver.kind = queryList
				case "find":
					if slices.ContainsFunc(call.Args, func(arg *ast.NamedArg) bool { return arg.Name == "where" }) {
						receiver.kind = queryList
					}
				}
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
	if doc.analysisRevision == 0 && !strings.ContainsRune(cursor.source[:cursor.offset], '(') {
		return "", queryReceiver{}
	}
	doc = queryCompletionView(doc)
	open := queryArgumentOpen(doc.Tokens, cursor.offset)
	if open < 1 {
		return "", queryReceiver{}
	}
	name := doc.Tokens[open-1].Val
	switch name {
	case "find", "findMany", "findFirst", "where", "orderBy", "create", "update", "updateMany", "deleteMany":
	default:
		return "", queryReceiver{}
	}
	position := doc.Tokens[open].Pos
	scope := queryCompletionScopeAt(doc, doc.File, position.Offset)
	if dot := open - 2; dot >= 0 && isQueryDot(doc.Tokens[dot].Type) {
		if scope.body == nil {
			if receiver := unshadowedModelBeforeDot(doc, dot); receiver.model != nil {
				return name, receiver.forAccess(doc.Tokens[dot].Type == token.SafeDot)
			}
			scope = queryCompletionScopeAt(doc, repairMissingMember(doc, dot), doc.Tokens[dot].Pos.Offset)
		}
		receiver, _ := scope.receiverAtDot(dot)
		return name, receiver
	}
	if open+1 >= len(doc.Tokens) || doc.Tokens[open+1].Type != token.Ident ||
		doc.Result.Scope != nil && doc.Result.Scope.LookupReadOnly(name) != nil {
		return "", queryReceiver{}
	}
	if scope.body == nil {
		scope = queryCompletionScopeAt(doc, repairQueryPrefix(doc, open, position), position.Offset)
	}
	if _, local := queryCompletionLocal(scope.body, name, position.Offset); local || scope.param(name) != nil || scope.listenerBinds(name) {
		return "", queryReceiver{}
	}
	model := doc.Tokens[open+1]
	return name, scope.name(model.Val, model.Pos.Offset)
}

func isQueryDot(kind token.Type) bool {
	return kind == token.Dot || kind == token.SafeDot
}

func queryArgumentOpen(tokens []token.Token, offset int) int {
	end, _ := tokenIndex(tokens, offset)
	depth := 0
	for i := end - 1; i >= 0; i-- {
		switch tokens[i].Type {
		case token.RParen, token.RBrace, token.RBracket:
			depth++
		case token.LParen, token.LBrace, token.LBracket:
			if depth == 0 {
				// Nested object and list entries aren't labels of the outer call.
				if tokens[i].Type != token.LParen {
					return -1
				}
				return i
			}
			depth--
		}
	}
	return -1
}

func queryFieldCompletions(result *semantic.Result, model *semantic.ResolvedType, method string, params []CompletionItem) []CompletionItem {
	items := make([]CompletionItem, len(params), len(params)+len(model.Fields))
	copy(items, params)
	if method == "create" || method == "update" || method == "updateMany" {
		result.VisitMutationSetterFields(model, method == "create", func(name string, field *semantic.FieldInfo) {
			items = append(items, CompletionItem{Label: name, Kind: 5, Detail: field.Type.Name})
		})
		return items
	}
	for _, fields := range append([]*semantic.ResolvedType{model}, model.Parents...) {
		for name, field := range fields.Fields {
			if field != model.LookupField(name) || !field.IsStoredQueryColumn() || slices.Contains(field.Directives, "encrypt") {
				continue
			}
			if method != "orderBy" && (field.Type.IsList ||
				slices.ContainsFunc(params, func(param CompletionItem) bool { return param.Label == name })) {
				continue
			}
			items = append(items, CompletionItem{Label: name, Kind: 5, Detail: field.Type.Name})
		}
	}
	return items
}
