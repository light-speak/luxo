package parser

import (
	"strconv"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

// ========== Top-level Parsers ==========

func (p *Parser) parseModel() *ast.ModelDecl {
	pos := p.current().Pos
	doc := p.takeDoc()
	p.expect(token.Model)

	model := &ast.ModelDecl{
		Pos:  pos,
		Doc:  doc,
		Name: p.expectIdent(),
	}

	// inheritance: : Base, Searchable
	if p.match(token.Colon) {
		for {
			model.Parents = append(model.Parents, p.expectIdent())
			if !p.match(token.Comma) {
				break
			}
		}
	}

	// model-level directives: @crud
	model.Directives = p.parseDirectives(false)

	// fields
	var parsed parsedList[*ast.FieldDecl]
	p.expect(token.LBrace)
	for !p.check(token.RBrace) && !p.isEOF() {
		p.consumeDoc()

		// skip regular comments inside model body
		if p.check(token.Comment) {
			p.advance()
			continue
		}

		// scope declaration
		if p.check(token.Ident) && p.current().Val == "scope" {
			model.Scopes = append(model.Scopes, p.parseScope())
			continue
		}

		// computed field: val postCount: Int get { ... }
		if p.check(token.Val) {
			parsed.add(p.parseComputedField())
			continue
		}

		// @index(fields: [field1, field2]) - model-level directive
		if p.check(token.At) {
			model.Directives = append(model.Directives, p.parseDirective(false))
			continue
		}

		parsed.add(p.parseField(true))
	}
	p.expect(token.RBrace)
	model.Fields = parsed.values()
	return model
}

func (p *Parser) parseInterface() *ast.InterfaceDecl {
	pos := p.current().Pos
	doc := p.takeDoc()
	p.expect(token.Interface)

	iface := &ast.InterfaceDecl{
		Pos:  pos,
		Doc:  doc,
		Name: p.expectIdent(),
	}

	var parsed parsedList[*ast.FieldDecl]
	p.expect(token.LBrace)
	for !p.check(token.RBrace) && !p.isEOF() {
		p.consumeDoc()
		if p.check(token.Fn) {
			iface.Methods = append(iface.Methods, p.parseFn())
		} else if p.check(token.Val) {
			parsed.add(p.parseComputedField())
		} else {
			parsed.add(p.parseField(false))
		}
	}
	p.expect(token.RBrace)
	iface.Fields = parsed.values()
	return iface
}

func (p *Parser) parseEnum() *ast.EnumDecl {
	pos := p.current().Pos
	doc := p.takeDoc()
	p.expect(token.Enum)

	enum := &ast.EnumDecl{
		Pos:  pos,
		Doc:  doc,
		Name: p.expectIdent(),
	}

	var parsed parsedList[string]
	p.expect(token.LBrace)
	for !p.check(token.RBrace) && !p.isEOF() {
		parsed.add(p.expectIdent())
	}
	p.expect(token.RBrace)
	enum.Values = parsed.values()
	return enum
}

func (p *Parser) parseSealed() *ast.SealedDecl {
	pos := p.current().Pos
	doc := p.takeDoc()
	p.expect(token.Sealed)

	sealed := &ast.SealedDecl{
		Pos:  pos,
		Doc:  doc,
		Name: p.expectIdent(),
	}

	p.expect(token.LBrace)
	for !p.check(token.RBrace) && !p.isEOF() {
		variant := &ast.SealedVariant{
			Name: p.expectIdent(),
		}
		if p.match(token.LParen) {
			variant.Fields = p.parseParameterList()
		}
		sealed.Variants = append(sealed.Variants, variant)
	}
	p.expect(token.RBrace)
	return sealed
}

func (p *Parser) parseType() *ast.TypeDecl {
	pos := p.current().Pos
	doc := p.takeDoc()
	p.expect(token.KwType)

	td := &ast.TypeDecl{
		Pos:  pos,
		Doc:  doc,
		Name: p.expectIdent(),
	}

	// generic params: <T>
	if p.match(token.Lt) {
		for {
			td.TypeParams = append(td.TypeParams, p.expectIdent())
			if !p.match(token.Comma) {
				break
			}
		}
		p.expect(token.Gt)
	}

	// fields
	var parsed parsedList[*ast.FieldDecl]
	p.expect(token.LBrace)
	for !p.check(token.RBrace) && !p.isEOF() {
		p.consumeDoc()
		if p.check(token.RBrace) || p.isEOF() {
			break
		}
		parsed.add(p.parseField(false))
	}
	p.expect(token.RBrace)
	td.Fields = parsed.values()
	return td
}

func (p *Parser) parseOverrideAPI() *ast.ApiDecl {
	p.advance() // consume 'override'
	if !p.check(token.Api) {
		p.error("expected 'api' after 'override', got %s", p.current().Val)
		return &ast.ApiDecl{}
	}
	api := p.parseAPI()
	api.Override = true
	return api
}

func (p *Parser) parseAPI() *ast.ApiDecl {
	pos := p.current().Pos
	doc := p.takeDoc()
	p.expect(token.Api)

	api := &ast.ApiDecl{
		Pos:  pos,
		Doc:  doc,
		Name: p.expectIdent(),
	}

	// params (optional — inferred APIs can omit)
	if p.check(token.LParen) {
		p.advance()
		api.Params = p.parseParameterList()
	}

	// return type (optional — inferred APIs can omit)
	if p.match(token.Colon) {
		api.ReturnType = p.parseTypeRef()
	}

	// directives
	api.Directives = p.parseDirectives(false)

	// body (optional)
	if p.check(token.LBrace) {
		api.Body = p.parseBlock()
	}

	return api
}

func (p *Parser) parseFn() *ast.FnDecl {
	pos := p.current().Pos
	doc := p.takeDoc()
	p.expect(token.Fn)

	fn := &ast.FnDecl{
		Pos:  pos,
		Doc:  doc,
		Name: p.expectIdent(),
	}

	p.expect(token.LParen)
	fn.Params = p.parseParameterList()

	if p.match(token.Colon) {
		fn.ReturnType = p.parseTypeRef()
	}

	fn.Directives = p.parseDirectives(false)

	if p.check(token.LBrace) {
		fn.Body = p.parseBlock()
	}

	return fn
}

func (p *Parser) parseError() *ast.ErrorDecl {
	pos := p.current().Pos
	doc := p.takeDoc()
	p.expect(token.Error)

	errDecl := &ast.ErrorDecl{
		Pos:  pos,
		Doc:  doc,
		Name: p.expectIdent(),
	}

	// params
	if p.match(token.LParen) {
		errDecl.Fields = p.parseParameterList()
	}

	// body: { code: 404, message: error.not_found, internal: true }
	p.expect(token.LBrace)
	var seen uint8
	for !p.check(token.RBrace) && !p.isEOF() {
		p.parseErrorAttribute(errDecl, &seen)
	}
	p.expect(token.RBrace)
	return errDecl
}

func (p *Parser) parseErrorAttribute(decl *ast.ErrorDecl, seen *uint8) {
	pos := p.current().Pos
	key := p.expectIdent()
	bit := errorAttributeBit(key)
	if bit == 0 || *seen&bit != 0 {
		p.errors.add(Error{Pos: pos, Message: "unknown or duplicate error attribute: " + key})
		panic(bailout{})
	}
	*seen |= bit
	p.expect(token.Colon)
	switch key {
	case "code":
		value := p.expect(token.Int)
		code, err := strconv.Atoi(value.Val)
		if err != nil {
			p.errors.add(Error{Pos: value.Pos, Message: "error code is out of range"})
			return
		}
		decl.Code = code
	case "message":
		if p.check(token.String) {
			decl.Message = p.advance().Val
		} else {
			decl.Message = p.parseQualifiedName()
		}
	case "internal":
		if !p.check(token.True) && !p.check(token.False) {
			p.error("internal must be true or false")
			panic(bailout{})
		}
		decl.Internal = p.advance().Type == token.True
	}
}

func errorAttributeBit(key string) uint8 {
	switch key {
	case "code":
		return 1
	case "message":
		return 2
	case "internal":
		return 4
	default:
		return 0
	}
}

func (p *Parser) parseExtend() *ast.ExtendDecl {
	pos := p.current().Pos
	p.expect(token.Extend)

	ext := &ast.ExtendDecl{
		Pos:  pos,
		Name: p.expectIdent(),
	}

	var parsed parsedList[*ast.FieldDecl]
	p.expect(token.LBrace)
	for !p.check(token.RBrace) && !p.isEOF() {
		parsed.add(p.parseField(true))
	}
	p.expect(token.RBrace)
	ext.Fields = parsed.values()
	return ext
}

// parseUseDispatch handles the unified `use` keyword:
//   - `use http`           → ImportDecl (stdlib import)
//   - `use common.{ ... }` → UseDecl   (module import)
func (p *Parser) parseUseDispatch(file *ast.File) {
	pos := p.current().Pos
	p.expect(token.Use)

	name := p.expectIdentOrKeyword()

	// A dot introduces a module import. A brace without a dot is a
	// destructured import. Both forms have the same name list.
	if p.match(token.Dot) || p.check(token.LBrace) {
		p.expect(token.LBrace)
		var names parsedList[string]
		for !p.check(token.RBrace) && !p.isEOF() {
			names.add(p.expectIdent())
			p.match(token.Comma)
		}
		p.expect(token.RBrace)
		file.Uses = append(file.Uses, &ast.UseDecl{Pos: pos, Module: name, Names: names.values()})
		return
	}

	// Otherwise it's a stdlib import: use http
	file.Imports = append(file.Imports, &ast.ImportDecl{
		Pos:    pos,
		Module: name,
	})
}

func (p *Parser) parseMiddleware() *ast.MiddlewareDecl {
	pos := p.current().Pos
	doc := p.takeDoc()
	p.expect(token.Middleware)

	mw := &ast.MiddlewareDecl{
		Pos:  pos,
		Doc:  doc,
		Name: p.expectIdent(),
	}

	mw.Directives = p.parseDirectives(false)

	if p.check(token.LBrace) {
		mw.Body = p.parseBlock()
	}

	return mw
}

// parseEmitStmt: emit PostCreated(post: post, userId: my.id)
func (p *Parser) parseEmitStmt() *ast.EmitStmt {
	pos := p.current().Pos
	p.expect(token.Emit)
	var parts parsedArguments
	stmt := &ast.EmitStmt{
		Pos:       pos,
		EventName: p.expectIdent(),
	}
	if p.match(token.LParen) {
		for !p.check(token.RParen) && !p.isEOF() {
			arg := ast.NamedArg{}
			name := p.expectIdent()
			p.expect(token.Colon)
			arg.Name = name
			val := p.parseExpr(precNone)
			if val == nil {
				// incomplete expression — skip this arg
				p.match(token.Comma)
				continue
			}
			arg.Value = val
			parts.add(arg)
			p.match(token.Comma)
		}
		p.expect(token.RParen)
	}
	stmt.Args = parts.pointers()
	return stmt
}

// parseEvent: event PostCreated(post: Post, userId: Int)
func (p *Parser) parseEvent() *ast.EventDecl {
	pos := p.current().Pos
	p.expect(token.Event)
	event := &ast.EventDecl{
		Pos:  pos,
		Name: p.expectIdent(),
	}
	if p.match(token.LParen) {
		event.Params = p.parseParameterList()
	}
	return event
}

// parseOn: on PostCreated { ... } or on PostCreated @native
// Also supports lambda-style params: on PostCreated { user -> ... }
func (p *Parser) parseOn() *ast.OnDecl {
	pos := p.current().Pos
	p.expect(token.On)
	on := &ast.OnDecl{
		Pos:       pos,
		EventName: p.expectIdent(),
	}
	if p.check(token.At) {
		dirs := p.parseDirectives(false)
		for _, d := range dirs {
			switch d.Name {
			case "native":
				on.Native = true
			case "broadcast":
				on.Broadcast = true
			}
		}
	}
	if p.check(token.LBrace) {
		on.Params, on.Body = p.parseOnBlock()
	}
	return on
}

// parseOnBlock parses { params -> stmts } or { stmts }.
// It detects the lambda-style param list by scanning for ident (,ident)* -> pattern.
func (p *Parser) parseOnBlock() ([]string, *ast.Block) {
	pos := p.current().Pos
	p.expect(token.LBrace)
	// detect lambda-style params: ident (,ident)* ->
	params := p.tryParseLambdaParams()
	return params, p.parseBlockBody(pos)
}

// tryParseLambdaParams attempts to parse ident (,ident)* -> at the current position.
// Returns the param names if the pattern matches, nil otherwise.
func (p *Parser) tryParseLambdaParams() []string {
	// scan ahead to check for ident (,ident)* -> pattern without consuming tokens
	save := p.pos
	if !p.check(token.Ident) {
		return nil
	}
	var names []string
	names = append(names, p.current().Val)
	p.advance()
	for p.check(token.Comma) {
		p.advance() // skip comma
		if !p.check(token.Ident) {
			p.pos = save
			return nil
		}
		names = append(names, p.current().Val)
		p.advance()
	}
	if !p.check(token.Arrow) {
		p.pos = save
		return nil
	}
	p.advance() // skip ->
	return names
}

func (p *Parser) parseScope() *ast.ScopeDecl {
	pos := p.current().Pos
	p.advance() // skip "scope" (it's an ident, not keyword)

	scope := &ast.ScopeDecl{
		Pos:  pos,
		Name: p.expectIdent(),
	}

	// Optional parameters: scope recent(days: Int) { ... }
	if p.match(token.LParen) {
		scope.Params = p.parseParameterList()
	}

	// Parse scope expression: = expr
	p.expect(token.Assign)
	scope.Expr = p.parseExpr(precNone)
	return scope
}

// ========== Fields & Params ==========

func (p *Parser) parseField(modelField bool) *ast.FieldDecl {
	doc := p.takeDoc()
	pos := p.current().Pos

	field := &ast.FieldDecl{
		Pos:  pos,
		Doc:  doc,
		Name: p.expectIdent(),
	}

	p.expect(token.Colon)
	field.Type = p.parseTypeRef()

	// default value: = "default"
	if p.match(token.Assign) {
		field.Default = p.parseExpr(precNone)
	}

	// directives
	field.Directives = p.parseDirectives(modelField)

	return field
}

func (p *Parser) parseComputedField() *ast.FieldDecl {
	doc := p.takeDoc()
	pos := p.current().Pos
	p.expect(token.Val)

	field := &ast.FieldDecl{
		Pos:  pos,
		Doc:  doc,
		Name: p.expectIdent(),
	}

	p.expect(token.Colon)
	field.Type = p.parseTypeRef()

	// expect "get"
	if p.check(token.Ident) && p.current().Val == "get" {
		p.advance()
		computed := &ast.ComputedField{}

		// @native, @count, @avg, etc.
		computed.Directives = p.parseDirectives(false)

		// body { ... }
		if p.check(token.LBrace) {
			computed.Body = p.parseBlock()
		}

		field.Computed = computed
	}

	return field
}

func (p *Parser) parseParam() *ast.ParamDecl {
	p.consumeDoc()
	param := &ast.ParamDecl{Pos: p.current().Pos, Doc: p.takeDoc()}
	if p.match(token.DotDotDot) {
		param.Spread = true
	}
	param.Name = p.expectIdent()
	p.expect(token.Colon)
	param.Type = p.parseTypeRef()

	if p.match(token.Assign) {
		param.Default = p.parseExpr(precNone)
	}
	return param
}

// ========== Type References ==========

func (p *Parser) parseTypeRef() *ast.TypeRef {
	pos := p.current().Pos

	// Tuple type: (Post, Video, Product)
	if p.check(token.LParen) {
		return p.parseTupleType(pos)
	}

	// List type: [Post], [Role] through UserRole
	if p.match(token.LBracket) {
		inner := p.parseTypeRef()
		p.validateListElement(inner)
		p.expect(token.RBracket)
		ref := &ast.TypeRef{
			Pos:      pos,
			IsList:   true,
			Name:     inner.Name,
			TypeArgs: inner.TypeArgs,
		}
		// Nullable: [Post]?
		if p.match(token.Question) {
			ref.Nullable = true
		}
		return ref
	}

	ref := &ast.TypeRef{
		Pos:  pos,
		Name: p.expectIdent(),
	}

	// Generic args: Page<User>
	if p.match(token.Lt) {
		for {
			ref.TypeArgs = append(ref.TypeArgs, p.parseTypeRef())
			if !p.match(token.Comma) {
				break
			}
		}
		p.expect(token.Gt)
	}

	if p.check(token.LParen) {
		p.error("parenthesized type suffixes are unsupported; use @by(localField -> targetField) for model relations")
		panic(bailout{})
	}

	// Nullable: String?
	if p.match(token.Question) {
		ref.Nullable = true
	}

	return ref
}

func (p *Parser) validateListElement(inner *ast.TypeRef) {
	if inner.IsList || inner.Nullable || len(inner.Tuple) != 0 {
		p.errors.add(Error{
			Pos:     inner.Pos,
			Message: "list elements must be non-null, non-list named types / 列表元素必须是非空、非列表的具名类型",
		})
	}
}

func (p *Parser) parseTupleType(pos token.Position) *ast.TypeRef {
	p.expect(token.LParen)
	var items parsedList[*ast.TypeRef]
	ref := &ast.TypeRef{Pos: pos}
	for {
		items.add(p.parseTypeRef())
		if !p.match(token.Comma) {
			break
		}
	}
	p.expect(token.RParen)
	ref.Tuple = items.values()
	return ref
}

// ========== Directives ==========

func (p *Parser) parseDirectives(modelField bool) []*ast.Directive {
	var directives parsedList[*ast.Directive]
	for p.check(token.At) {
		directives.add(p.parseDirective(modelField))
	}
	return directives.values()
}

func (p *Parser) parseDirective(modelField bool) *ast.Directive {
	pos := p.current().Pos
	p.expect(token.At)

	dir := &ast.Directive{
		Pos:  pos,
		Name: p.expectIdent(),
	}
	if dir.Name == "by" {
		dir.Args = p.parseByFields(modelField)
		return dir
	}
	if p.check(token.LParen) {
		if tokens, end := p.commentedArguments(); tokens != nil {
			dir.Args = p.parseCommentedArguments(tokens, end)
		} else {
			dir.Args = p.parseDirectiveArgs()
		}
	}

	// body: @transform { ... }, @beforeSave { ... }, @visible(expr) { ... }
	// only specific directives have body blocks
	if p.check(token.LBrace) && hasDirectiveBody(dir.Name) {
		dir.Body = p.parseBlock()
	}

	return dir
}

// Ignore comments only inside balanced annotation arguments. Never change
// the lexer's slice: the exact comments and positions also drive the editor.
func (p *Parser) commentedArguments() ([]token.Token, int) {
	start := p.pos
	depth, comments := 1, 0
	for i := start + 1; i < len(p.tokens); i++ {
		switch p.tokens[i].Type {
		case token.LParen:
			depth++
		case token.RParen:
			depth--
			if depth == 0 {
				if comments == 0 {
					return nil, 0
				}
				args := make([]token.Token, 0, i-start+1-comments)
				for j := start; j <= i; j++ {
					j = token.SkipComments(p.tokens, j)
					args = append(args, p.tokens[j])
				}
				return args, i + 1
			}
		case token.Comment, token.DocComment:
			comments++
		}
	}
	return nil, 0
}

// Restore the outer token stream on both success and parser recovery.
func (p *Parser) parseCommentedArguments(args []token.Token, end int) []*ast.NamedArg {
	outer := p.tokens
	defer func() { p.tokens, p.pos = outer, end }()
	p.tokens, p.pos = args, 0
	return p.parseDirectiveArgs()
}

func (p *Parser) parseDirectiveArgs() []*ast.NamedArg {
	p.advance() // (
	var args parsedArguments
	for !p.check(token.RParen) && !p.isEOF() {
		arg := ast.NamedArg{}
		// check if named: key: value
		if p.check(token.Ident) && p.peekType() == token.Colon {
			arg.Name = p.expectIdent()
			p.expect(token.Colon)
		}
		// lambda body for permission: { expr }
		if p.check(token.LBrace) {
			arg.Value = p.parseLambdaExpr()
		} else {
			arg.Value = p.parseExpr(precNone)
		}
		args.add(arg)
		p.match(token.Comma)
	}
	p.expect(token.RParen)
	return args.pointers()
}

func (p *Parser) byKey() *token.Token {
	p.pos = token.SkipComments(p.tokens, p.pos)
	if p.pos >= len(p.tokens) || p.tokens[p.pos].Type != token.Ident && !p.isKeywordUsedAsIdent() {
		return nil
	}
	key := &p.tokens[p.pos]
	p.pos = token.SkipComments(p.tokens, p.pos+1)
	return key
}

// Both key identifiers and their argument slots live as long as the mapping.
func mappedKeys(local, target *token.Token) []*ast.NamedArg {
	pair := new(struct {
		fields [2]ast.Ident
		args   [2]ast.NamedArg
		refs   [2]*ast.NamedArg
	})
	pair.fields = [2]ast.Ident{{Name: local.Val, Pos: local.Pos}, {Name: target.Val, Pos: target.Pos}}
	pair.args = [2]ast.NamedArg{{Value: &pair.fields[0]}, {Value: &pair.fields[1]}}
	pair.refs = [2]*ast.NamedArg{&pair.args[0], &pair.args[1]}
	return pair.refs[:]
}

func (p *Parser) parseByFields(modelField bool) []*ast.NamedArg {
	if p.match(token.LParen) {
		if local := p.byKey(); local != nil {
			switch {
			case p.check(token.Comma):
				message := byLegacyScope
				if modelField {
					message = byLegacyOrder
				}
				p.errors.add(Error{Pos: p.current().Pos, Message: message})
				panic(bailout{})
			case p.check(token.RParen):
				p.errors.add(Error{Pos: local.Pos, Message: byImplicitLocal})
				panic(bailout{})
			case p.match(token.Arrow):
				if target := p.byKey(); target != nil && p.match(token.RParen) {
					return mappedKeys(local, target)
				}
			}
		}
	}
	p.errors.add(Error{Pos: p.current().Pos, Message: byInvalidMapping})
	panic(bailout{})
}

func (p *Parser) parseParameterList() []*ast.ParamDecl {
	var params parsedList[*ast.ParamDecl]
	for !p.check(token.RParen) && !p.isEOF() {
		params.add(p.parseParam())
		p.match(token.Comma)
	}
	p.expect(token.RParen)
	return params.values()
}
