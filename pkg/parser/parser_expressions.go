package parser

import (
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

// ========== Pratt Expression Parser ==========

func (p *Parser) parseExpr(prec int) ast.Expr {
	return p.parseExprInArm(prec, nil)
}

func (p *Parser) parseExprInArm(prec int, arm *whenReceiveArm) ast.Expr {
	expr, _ := p.parseExpression(prec, arm)
	return expr
}

// Track a root whose grouping is explicit or has already been diagnosed.
func (p *Parser) parseExpression(prec int, arm *whenReceiveArm) (ast.Expr, bool) {
	grouped := p.check(token.LParen)
	left := p.parsePrefixExpr(arm)
	if left == nil {
		return nil, false
	}

	left, grouped = p.parseInfixTail(left, grouped, prec, arm)
	if prec == precNone {
		p.rejectAdjacentSubscript()
	}
	return left, grouped
}

// Do not turn an attempted subscript into an unrelated list expression.
func (p *Parser) rejectAdjacentSubscript() {
	if !p.check(token.LBracket) {
		return
	}
	prev := p.tokens[p.pos-1]
	end := prev.Pos.Offset + len(prev.Val)
	// A plain string omits both quotes. A template tail omits } and the closing quote.
	if prev.Type == token.String || prev.Type == token.StringEnd {
		end += 2
	}
	if end == p.current().Pos.Offset {
		p.error("list subscripts are unsupported, use a collection operation / 不支持列表下标，请使用集合操作")
		panic(bailout{})
	}
}

func (p *Parser) parseInfixTail(left ast.Expr, grouped bool, prec int, arm *whenReceiveArm) (ast.Expr, bool) {
	for next := p.currentPrec(); prec < next; next = p.currentPrec() {
		startPos := p.pos
		left, grouped = p.parseInfixExpr(left, grouped, next, arm)
		if p.pos == startPos {
			break // prevent infinite loop
		}
	}
	return left, grouped
}

func (p *Parser) parsePrefixExpr(arm *whenReceiveArm) ast.Expr {
	pos := p.current().Pos

	switch {
	case p.check(token.Int), p.check(token.Float), p.check(token.String),
		p.check(token.Duration), p.check(token.True), p.check(token.False),
		p.check(token.Null):
		return p.parseLiteral(pos)

	case p.check(token.StringStart):
		return p.parseTemplateString(pos)

	case p.check(token.My):
		tok := p.advance()
		return &ast.Ident{Pos: pos, Name: tok.Val}

	case p.check(token.Ident) || p.isKeywordUsedAsIdent():
		return p.parseIdentOrConstruction(pos)

	case p.check(token.Bang), p.check(token.Minus),
		p.check(token.Throw), p.check(token.ChanSend):
		return p.parsePrefixUnary(pos, arm)

	case p.check(token.LParen):
		return p.parseParenExpr()

	case p.check(token.LBracket):
		return p.parseListExpr(pos)

	case p.check(token.When):
		return p.parseWhenExpr(pos)

	case p.check(token.Yield), p.check(token.Async), p.check(token.Await):
		return p.parseConcurrencyExpr(pos, arm)

	case p.check(token.For):
		return p.parseForStmt()

	default:
		p.error("expected expression, got %s", p.current().Type)
		p.advance()
		return nil
	}
}

// parseIdentOrConstruction parses an identifier or object construction expression.
func (p *Parser) parseIdentOrConstruction(pos token.Position) ast.Expr {
	tok := p.advance()
	if p.check(token.LBrace) && p.isTypeName(tok.Val) {
		return p.parseObjectConstruction(pos, tok.Val)
	}
	ident := &ast.Ident{Pos: pos, Name: tok.Val}
	if p.check(token.Lt) && p.constructorTypeCallAhead() {
		return p.parseConstructorCall(pos, ident)
	}
	return ident
}

func (p *Parser) parseConstructorCall(pos token.Position, ident *ast.Ident) *ast.CallExpr {
	p.expect(token.Lt)
	arguments := make([]*ast.TypeRef, 0)
	for !p.check(token.Gt) {
		arguments = append(arguments, p.parseTypeRef())
		if !p.match(token.Comma) {
			break
		}
	}
	p.expect(token.Gt)
	call := p.parseCallArgs(pos, ident)
	call.TypeArgs = arguments
	return call
}

// Look ahead without creating AST nodes or diagnostics for ordinary comparisons.
func (p *Parser) constructorTypeCallAhead() bool {
	end, ok := p.scanConstructorTypeList(p.pos+1, token.Gt, true)
	return ok && p.constructorToken(end) == token.LParen
}

func (p *Parser) constructorToken(index int) token.Type {
	if index >= len(p.tokens) {
		return token.EOF
	}
	return p.tokens[index].Type
}

func (p *Parser) scanConstructorTypeList(index int, closing token.Type, empty bool) (int, bool) {
	if p.constructorToken(index) == closing {
		return index + 1, empty
	}
	for {
		end, ok := p.scanConstructorType(index)
		if !ok {
			return end, false
		}
		if p.constructorToken(end) == closing {
			return end + 1, true
		}
		if p.constructorToken(end) != token.Comma {
			return end, false
		}
		index = end + 1
	}
}

func (p *Parser) scanConstructorType(index int) (int, bool) {
	if p.constructorToken(index) == token.LParen {
		return p.scanConstructorTypeList(index+1, token.RParen, false)
	}
	if p.constructorToken(index) == token.LBracket {
		end, ok := p.scanConstructorType(index + 1)
		if !ok || p.constructorToken(end) != token.RBracket {
			return end, false
		}
		index = end + 1
	} else {
		probe := *p
		probe.pos = index
		if !probe.check(token.Ident) && !probe.isKeywordUsedAsIdent() {
			return index, false
		}
		index++
		if p.constructorToken(index) == token.Lt {
			end, ok := p.scanConstructorTypeList(index+1, token.Gt, false)
			if !ok {
				return end, false
			}
			index = end
		}
	}
	if p.constructorToken(index) == token.Question {
		index++
	}
	return index, true
}

// parsePrefixUnary parses a unary prefix expression (!, -, throw, <-).
func (p *Parser) parsePrefixUnary(pos token.Position, arm *whenReceiveArm) ast.Expr {
	tok := p.advance()
	switch tok.Type {
	case token.Bang:
		return &ast.UnaryExpr{Pos: pos, Op: "!", Value: p.parseExprInArm(precUnary, arm)}
	case token.Minus:
		return &ast.UnaryExpr{Pos: pos, Op: "-", Value: p.parseExprInArm(precUnary, arm)}
	case token.ChanSend:
		return &ast.UnaryExpr{Pos: pos, Op: "<-", Value: p.parseExprInArm(precUnary, arm)}
	default: // token.Throw
		return &ast.UnaryExpr{Pos: pos, Op: "throw", Value: p.parseArmValue(arm)}
	}
}

// In a receive arm a send cannot supply a value for throw or yield.
// Leave a following <- to the arm parser, which can see its delimiter.
func (p *Parser) parseArmValue(arm *whenReceiveArm) ast.Expr {
	if arm != nil {
		return p.parseExprInArm(precSend, arm)
	}
	return p.parseExpr(precNone)
}

// parseParenExpr parses a parenthesized expression.
func (p *Parser) parseParenExpr() ast.Expr {
	p.advance()
	expr := p.parseExpr(precNone)
	p.expect(token.RParen)
	return expr
}

// parseConcurrencyExpr parses yield, async, or await expressions.
func (p *Parser) parseConcurrencyExpr(pos token.Position, arm *whenReceiveArm) ast.Expr {
	tok := p.advance()
	switch tok.Type {
	case token.Yield:
		return &ast.YieldExpr{Pos: pos, Value: p.parseArmValue(arm)}
	case token.Async:
		return &ast.AsyncExpr{Pos: pos, Body: p.parseBlock()}
	default: // token.Await
		return &ast.AwaitExpr{Pos: pos, Body: p.parseBlock()}
	}
}

// parseTemplateString parses a string template: "text ${expr} more ${expr} end"
// Tokens arrive as: StringStart, expr..., StringMid, expr..., StringEnd
func (p *Parser) parseTemplateString(pos token.Position) ast.Expr {
	var parts parsedList[ast.Expr]

	// StringStart: "text ${"
	start := p.advance()
	if start.Val != "" {
		parts.add(&ast.Literal{Pos: start.Pos, Kind: token.String, Value: start.Val})
	}

	// Parse the first interpolated expression
	parts.add(p.parseExpr(0))

	// Loop: StringMid or StringEnd
	for p.check(token.StringMid) {
		mid := p.advance()
		if mid.Val != "" {
			parts.add(&ast.Literal{Pos: mid.Pos, Kind: token.String, Value: mid.Val})
		}
		parts.add(p.parseExpr(0))
	}

	// StringEnd: "} text"
	if p.check(token.StringEnd) {
		end := p.advance()
		if end.Val != "" {
			parts.add(&ast.Literal{Pos: end.Pos, Kind: token.String, Value: end.Val})
		}
	} else {
		p.error("expected end of template string")
	}

	return &ast.TemplateString{Pos: pos, Parts: parts.values()}
}

// parseLiteral parses a literal expression (Int, Float, String, Duration, True, False, Null).
func (p *Parser) parseLiteral(pos token.Position) ast.Expr {
	switch {
	case p.check(token.Int):
		tok := p.advance()
		return &ast.Literal{Pos: pos, Kind: token.Int, Value: tok.Val}
	case p.check(token.Float):
		tok := p.advance()
		return &ast.Literal{Pos: pos, Kind: token.Float, Value: tok.Val}
	case p.check(token.String):
		tok := p.advance()
		return &ast.Literal{Pos: pos, Kind: token.String, Value: tok.Val}
	case p.check(token.Duration):
		tok := p.advance()
		return &ast.Literal{Pos: pos, Kind: token.Duration, Value: tok.Val}
	case p.check(token.True):
		p.advance()
		return &ast.Literal{Pos: pos, Kind: token.True, Value: "true"}
	case p.check(token.False):
		p.advance()
		return &ast.Literal{Pos: pos, Kind: token.False, Value: "false"}
	default: // token.Null
		p.advance()
		return &ast.Literal{Pos: pos, Kind: token.Null, Value: "null"}
	}
}

func (p *Parser) parseInfixExpr(left ast.Expr, grouped bool, prec int, arm *whenReceiveArm) (ast.Expr, bool) {
	operator := p.current()
	pos := operator.Pos

	switch operator.Type {
	// Member access: user.name
	case token.Dot:
		p.advance()
		field := p.expectIdent()
		if p.check(token.LParen) {
			if call := p.parseMemberCall(ast.MemberExpr{Pos: pos, Object: left, Field: field}, arm); call != nil {
				return call, false
			}
		}
		member := &ast.MemberExpr{Pos: pos, Object: left, Field: field}

		// Lambda call: items.map { it.name } or items.map { x -> x.name }
		// Skip in condition context (noBraceLambda) to avoid consuming if/for block
		if p.check(token.LBrace) && !p.noBraceLambda {
			return p.parseTrailingLambdaCall(pos, member), false
		}
		return member, false

	// Safe member access: user?.name
	case token.SafeDot:
		p.advance()
		field := p.expectIdent()
		return &ast.MemberExpr{Pos: pos, Object: left, Field: field, SafeCall: true}, false

	// Postfix ? operator: riskyOperation(id)?
	case token.Question:
		p.advance()
		return &ast.UnaryExpr{Pos: pos, Op: "?", Value: left}, false

	// Function call: find(User, id: 1)
	case token.LParen:
		if call := p.parseCallArgsInArm(pos, left, arm); call != nil {
			return call, false
		}
		return left, grouped

	// Trailing lambda: items.filter { it.active } or { x -> x.active }
	case token.LBrace:
		if p.isCallable(left) {
			return p.parseTrailingLambdaCall(pos, left), false
		}

	// Elvis: expr ?: fallback
	case token.Elvis:
		p.advance()
		right, rightGrouped := p.parseExpression(precElvis, arm)
		mixed := mixesElvisWith(left, grouped) || mixesElvisWith(right, rightGrouped)
		if mixed {
			p.elvisGroupingError(pos)
		}
		return &ast.ElvisExpr{Pos: pos, Left: left, Right: right}, mixed

	// Recognize the old token to report the migration at its source.
	case token.BangElvis:
		p.errors.add(Error{Pos: pos, Message: removedBangElvis})
		p.advance()
		p.parseExprInArm(precElvis, arm)
		return left, grouped

	// Range: 1..10
	case token.DotDot:
		p.advance()
		return &ast.RangeExpr{Pos: pos, Start: left, End: p.parseExprInArm(precRange, arm)}, false

	// Channel send: ch <- 42
	case token.ChanSend:
		if arm != nil && p.whenArmStartsLine() {
			return p.parseWhenSend(left, grouped, arm)
		}
		p.advance()
		return &ast.BinaryExpr{Pos: pos, Left: left, Op: operator.Val, Right: p.parseExprInArm(prec, arm)}, false

	case token.Plus, token.Minus, token.Star, token.Slash, token.Percent,
		token.Eq, token.Neq, token.Gt, token.Gte, token.Lt, token.Lte,
		token.And, token.Or, token.In, token.Is:
		return p.parseBinaryExpr(operator, left, grouped, prec, arm), false
	}
	return left, grouped
}

func (p *Parser) parseBinaryExpr(operator token.Token, left ast.Expr, grouped bool, prec int, arm *whenReceiveArm) ast.Expr {
	if arm != nil && operator.Type == token.Minus && p.whenArmStartsLine() {
		arm.boundary = p.pos
	}
	p.advance()
	right, rightGrouped := p.parseExpression(prec, arm)
	if prec >= precOr && prec <= precComparison {
		p.requireGroupedElvis(left, grouped)
		p.requireGroupedElvis(right, rightGrouped)
	}
	return &ast.BinaryExpr{Pos: operator.Pos, Left: left, Op: operator.Val, Right: right}
}

func mixesElvisWith(operand ast.Expr, grouped bool) bool {
	if grouped {
		return false
	}
	binary, ok := operand.(*ast.BinaryExpr)
	if !ok {
		return false
	}
	switch binary.Op {
	case "&&", "||", "==", "!=", "<", "<=", ">", ">=", "in", "is":
		return true
	}
	return false
}

func (p *Parser) requireGroupedElvis(operand ast.Expr, grouped bool) {
	if elvis, ok := operand.(*ast.ElvisExpr); ok && !grouped {
		p.elvisGroupingError(elvis.Pos)
	}
}

func (p *Parser) elvisGroupingError(pos token.Position) {
	p.errors.add(Error{Pos: pos, Message: elvisGrouping})
}

func (p *Parser) parseTrailingLambdaCall(pos token.Position, fn ast.Expr) *ast.CallExpr {
	return singleArgumentCall(pos, fn, ast.NamedArg{Value: p.parseLambdaExpr()})
}

func singleArgumentCall(pos token.Position, fn ast.Expr, argument ast.NamedArg) *ast.CallExpr {
	// The single argument and its pointer slice belong to the same call.
	node := &struct {
		call      ast.CallExpr
		argument  ast.NamedArg
		arguments [1]*ast.NamedArg
	}{call: ast.CallExpr{Pos: pos, Func: fn}, argument: argument}
	node.arguments[0] = &node.argument
	node.call.Args = node.arguments[:]
	return &node.call
}

func (p *Parser) parseCallArgs(pos token.Position, fn ast.Expr) *ast.CallExpr {
	return p.parseCallArgsInArm(pos, fn, nil)
}

func (p *Parser) parseCallArgsInArm(pos token.Position, fn ast.Expr, arm *whenReceiveArm) *ast.CallExpr {
	var args parsedArguments
	if p.parseCallArguments(&args, arm) {
		return nil
	}
	if args.count == 1 && args.arguments == nil {
		return singleArgumentCall(pos, fn, args.local[0])
	}
	return &ast.CallExpr{Pos: pos, Func: fn, Args: args.pointers()}
}

func (p *Parser) parseMemberCall(member ast.MemberExpr, arm *whenReceiveArm) *ast.CallExpr {
	var args parsedArguments
	if p.parseCallArguments(&args, arm) {
		return nil
	}
	if args.count == 1 && args.arguments == nil {
		callee := member
		return singleArgumentCall(member.Pos, &callee, args.local[0])
	}
	// The member expression is owned by this call.
	node := &struct {
		call   ast.CallExpr
		member ast.MemberExpr
	}{call: ast.CallExpr{Pos: member.Pos, Args: args.pointers()}, member: member}
	node.call.Func = &node.member
	return &node.call
}

// A single positional receive on a new line can instead be a grouped arm.
func (p *Parser) parseCallArguments(args *parsedArguments, arm *whenReceiveArm) bool {
	grouped := arm != nil && p.whenArmStartsLine()
	start := p.pos
	errorCount := p.errors.len()
	p.expect(token.LParen)
	for !p.check(token.RParen) && !p.isEOF() {
		arg := ast.NamedArg{}
		// named arg: key: value
		if p.check(token.Ident) && p.peekType() == token.Colon {
			arg.Name = p.expectIdent()
			p.expect(token.Colon)
			// incomplete: `where: )` — no expression after colon
			if p.check(token.RParen) {
				p.error("expected expression for named argument %q", arg.Name)
				break
			}
		}
		val := p.parseExpr(precNone)
		if val == nil {
			break
		}
		if grouped && args.count == 0 && arg.Name == "" && p.check(token.RParen) {
			// Only a single positional expression can stand on its own as a group.
			arm.boundary = start
			if receive, ok := val.(*ast.UnaryExpr); ok && receive.Op == "<-" && p.peekType() == token.Arrow {
				p.advance()
				p.completeWhenReceive(arm, val, errorCount)
				return true
			}
		}
		arg.Value = val
		args.add(arg)
		p.match(token.Comma)
	}
	p.expect(token.RParen)

	// trailing lambda: find(User, id: 1) { ... } or { x -> ... }
	// but NOT inside if/for conditions (noBraceLambda flag)
	if p.check(token.LBrace) && !p.noBraceLambda {
		args.add(ast.NamedArg{
			Value: p.parseLambdaExpr(),
		})
	}
	return false
}

func (p *Parser) parseListExpr(pos token.Position) ast.Expr {
	p.expect(token.LBracket)
	var parts parsedList[ast.Expr]
	list := &ast.ListExpr{Pos: pos}
	for !p.check(token.RBracket) && !p.isEOF() {
		parts.add(p.parseExpr(precNone))
		p.match(token.Comma)
	}
	p.expect(token.RBracket)
	list.Items = parts.values()
	return list
}

func (p *Parser) parseWhenExpr(pos token.Position) ast.Expr {
	p.expect(token.When)
	var parts parsedList[*ast.WhenBranch]
	var pending whenReceiveArm
	when := &ast.WhenExpr{Pos: pos}

	// when(subject) { ... } or when subject { ... } or when { ... }
	if p.match(token.LParen) {
		when.Subject = p.parseExpr(precNone)
		p.expect(token.RParen)
	} else if !p.check(token.LBrace) {
		// when subject { ... } — parse subject expression stopping before {
		when.Subject = p.parseConditionExpr()
	}

	p.expect(token.LBrace)
	for !p.check(token.RBrace) && !p.isEOF() {
		if when.Else != nil {
			p.error("when cannot have a branch after else / when 的 else 之后不能再写分支")
		}
		// else -> ...
		if p.match(token.Else) {
			p.expect(token.Arrow)
			body := p.parseWhenBody(nil)
			if when.Else == nil {
				when.Else = body
			}
			continue
		}

		branch := &ast.WhenBranch{}

		// is Type -> ...
		if p.match(token.Is) {
			branch.IsType = p.expectIdent()
		} else if p.check(token.In) {
			operator := p.advance()
			branch.Condition = &ast.BinaryExpr{
				Pos:   operator.Pos,
				Op:    "in",
				Right: p.parseWhenArmExpr(false, nil),
			}
		} else if pending.condition != nil {
			branch.Condition = pending.condition
			for _, issue := range pending.errors {
				p.errors.add(issue)
			}
		} else {
			branch.Condition = p.parseWhenArmExpr(false, nil)
		}

		p.expect(token.Arrow)
		receive, direct := branch.Condition.(*ast.UnaryExpr)
		pending = whenReceiveArm{selectArm: when.Subject == nil && direct && receive.Op == "<-"}
		branch.Body = p.parseWhenBody(&pending)
		parts.add(branch)
	}
	p.expect(token.RBrace)
	when.Branches = parts.values()
	return when
}

func (p *Parser) parseWhenBody(arm *whenReceiveArm) ast.Expr {
	if p.check(token.LBrace) {
		return p.parseLambdaExpr()
	}
	start, errorCount := p.pos, p.errors.len()
	body := p.parseWhenArmExpr(true, arm)
	if arm == nil || arm.condition != nil || arm.boundary == 0 || !p.check(token.Arrow) {
		return body
	}
	// A bare value can absorb a call or a subtraction from the next line. The next
	// arrow disambiguates the arms. Keep the longest complete preceding value
	// so a multiline call before the new condition stays part of that value.
	end := arm.boundary
	value, errors, complete := p.probeWhenArm(start, end)
	if !complete {
		return body
	}
	p.pos = end
	p.errors.truncate(errorCount)
	for _, issue := range errors {
		p.errors.add(issue)
	}
	return value
}

func (p *Parser) probeWhenArm(start, end int) (ast.Expr, []Error, bool) {
	// A trial boundary can truncate a complete construct, such as a for
	// condition with its arguments on the next line. Leave the outer parse
	// untouched when the trial expects more tokens.
	defer func() {
		if recovered := recover(); recovered != nil {
			if _, expected := recovered.(bailout); !expected {
				panic(recovered)
			}
		}
	}()
	prefix := Parser{tokens: p.tokens[:end], pos: start, noBraceLambda: p.noBraceLambda}
	value := prefix.parseWhenArmExpr(true, nil)
	return value, prefix.errors.values(), prefix.pos == end
}

func canEndWhenValue(typ token.Type) bool {
	switch typ {
	case token.Ident, token.Error, token.My, token.Int, token.Float, token.String,
		token.Duration, token.True, token.False, token.Null, token.RParen, token.RBracket,
		token.RBrace, token.StringEnd, token.Question:
		return true
	}
	return false
}

type whenReceiveArm struct {
	// Last infix operator on a new line that can start a standalone condition.
	// Nested calls and groups parse their contents without the outer arm.
	boundary  int
	selectArm bool
	condition ast.Expr
	errors    []Error
}

func (p *Parser) whenArmStartsLine() bool {
	return newWhenLine(p.tokens[p.pos-1], p.current().Pos.Line)
}

func newWhenLine(previous token.Token, line int) bool {
	if previous.Pos.Line >= line || !canEndWhenValue(previous.Type) {
		return false
	}
	if previous.Type == token.String || previous.Type == token.StringEnd {
		return previous.Pos.Line+strings.Count(previous.Val, "\n") < line
	}
	return true
}

func (p *Parser) completeWhenReceive(arm *whenReceiveArm, condition ast.Expr, errorCount int) {
	arm.condition = condition
	if p.errors.len() > errorCount {
		arm.errors = append([]Error(nil), p.errors.values()[errorCount:]...)
		p.errors.truncate(errorCount)
	}
}

// After a newline, the send operator may start a receive arm. Parse the unary
// operand once. The arrow confirms the arm, while any remaining operators can
// continue a send value using its normal precedence.
func (p *Parser) parseWhenSend(left ast.Expr, grouped bool, arm *whenReceiveArm) (ast.Expr, bool) {
	errorCount := p.errors.len()
	operator := p.advance()
	start := p.pos
	rightArm := arm
	if !possibleSendTarget(left) {
		rightArm = nil
	}
	operand, operandGrouped := p.parseExpression(precUnary, rightArm)
	right := operand
	if operand != nil {
		right, _ = p.parseInfixTail(operand, operandGrouped, precSend, rightArm)
		// In an ordinary when, a complete send can precede a separate
		// parenthesized or negative condition. Keep that existing boundary.
		if arm.condition == nil && p.check(token.Arrow) &&
			(arm.selectArm || rightArm == nil || arm.boundary < start) {
			if condition := whenReceiveCondition(right, operand, operator.Pos); condition != nil {
				p.completeWhenReceive(arm, condition, errorCount)
				return left, grouped
			}
		}
	}
	return &ast.BinaryExpr{Pos: operator.Pos, Left: left, Op: operator.Val, Right: right}, false
}

// A following parenthesized receive can be a separate arm after a send.
// Only allow that split when the preceding expression could be a channel.
func possibleSendTarget(value ast.Expr) bool {
	switch expr := value.(type) {
	case *ast.Literal, *ast.ListExpr, *ast.ObjectExpr, *ast.TemplateString,
		*ast.RangeExpr, *ast.BinaryExpr, *ast.AsyncExpr, *ast.YieldExpr, *ast.ForStmt:
		return false
	case *ast.UnaryExpr:
		return expr.Op == "<-" || expr.Op == "?"
	}
	return true
}

// The unary operand is the first part of the tentative send value. Wrap it
// in place so lower-precedence operators stay outside the receive.
func whenReceiveCondition(value, operand ast.Expr, pos token.Position) ast.Expr {
	first := &value
	for *first != operand {
		switch expr := (*first).(type) {
		case *ast.BinaryExpr:
			if expr.Op == "is" {
				return nil // A top-level is starts a different when pattern.
			}
			first = &expr.Left
		case *ast.ElvisExpr:
			first = &expr.Left
		case *ast.RangeExpr:
			first = &expr.Start
		default:
			return nil
		}
	}
	*first = &ast.UnaryExpr{Pos: pos, Op: "<-", Value: operand}
	return value
}

// A bare arm body stops before the next membership pattern. A condition can
// contain a membership expression before its delimiter.
func (p *Parser) parseWhenArmExpr(body bool, arm *whenReceiveArm) ast.Expr {
	grouped := p.check(token.LParen)
	left := p.parsePrefixExpr(arm)
	if left == nil {
		return nil
	}
	for !p.check(token.Arrow) && !p.check(token.LBrace) && !p.check(token.RBrace) &&
		!p.check(token.Else) && !p.check(token.Is) && (!body || !p.check(token.In)) {
		prec := p.currentPrec()
		if prec == precNone {
			break
		}
		left, grouped = p.parseInfixExpr(left, grouped, prec, arm)
	}
	p.rejectAdjacentSubscript()
	return left
}

func hasDirectiveBody(name string) bool {
	switch name {
	case "transform", "beforeSave", "visible", "apply":
		return true
	}
	return false
}

// parseConditionExpr parses an expression that stops before '{'.
// Used in if/for conditions where '{' starts the block, not a lambda.
func (p *Parser) parseConditionExpr() ast.Expr {
	old := p.noBraceLambda
	p.noBraceLambda = true
	defer func() { p.noBraceLambda = old }()

	return p.parseExpr(precNone)
}
