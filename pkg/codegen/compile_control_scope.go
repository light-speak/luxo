package codegen

import (
	"maps"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
)

type controlScope struct {
	label  string
	header int
	indent string
	prefix string
}

// A Go expression closure that contains an outward return must remain in the
// enclosing function. Only its generated value completion uses this target.
type inlineValueScope struct {
	controlScope
	outer           *inlineValueScope
	result          string
	when            *ast.WhenExpr
	branch          bool
	page            string
	yield           bool
	firstSuspension int
}

func (c *compiler) expressionCompiler(expr ast.Expr) *compiler {
	if !containsAwaitReturn(expr) {
		return c.valueCompiler()
	}
	return c.inlineExpressionCompiler()
}

func (c *compiler) inlineExpressionCompiler() *compiler {
	sub := c.statementCompiler()
	sub.resultTmp++
	sub.inlineValue = &inlineValueScope{
		controlScope:    controlScope{prefix: "_inlineExit", indent: c.indent},
		outer:           c.inlineValue,
		result:          "_inlineValue" + strconv.Itoa(sub.resultTmp),
		firstSuspension: c.awaitSuspensionCount(),
	}
	return &sub
}

func containsAwaitReturn(expr ast.Expr) bool {
	found := false
	ast.WalkExpr(expr, func(value ast.Expr) {
		if await, ok := value.(*ast.AwaitExpr); ok && !found {
			ast.Walk(await.Body, ast.Visitor{Stmt: func(stmt ast.Stmt) {
				if _, returned := stmt.(*ast.ReturnStmt); returned {
					found = true
				}
			}})
		}
	})
	return found
}

func (c *compiler) writeValueCompletion(indent, value string) {
	if c.inlineValue == nil {
		c.writeValueReturn(indent, "", value)
		return
	}
	c.writeInlineValue(c.inlineValue, indent, value)
}

func (c *compiler) writeValueReturn(indent, prefix, value string) {
	c.b.WriteString(c.indent)
	c.b.WriteString(indent)
	c.b.WriteString("return ")
	c.b.WriteString(prefix)
	c.b.WriteString(value)
	c.b.WriteByte('\n')
}

func (c *compiler) writeConditionalValue(condition, value string) {
	if c.inlineValue == nil {
		c.b.WriteString(c.indent)
		c.b.WriteString("if ")
		c.b.WriteString(condition)
		c.b.WriteString(" { return ")
		c.b.WriteString(value)
		c.b.WriteString(" }\n")
		return
	}
	c.write("if %s {", condition)
	c.writeValueCompletion("\t", value)
	c.write("}")
}

func (c *compiler) writeInlineValue(scope *inlineValueScope, indent, value string) {
	c.write("%s%s = %s", indent, scope.result, value)
	c.write("%sbreak %s", indent, c.controlLabel(&scope.controlScope))
}

func (c *compiler) writeYieldResult(prefix, value string) {
	for scope := c.inlineValue; scope != nil; scope = scope.outer {
		if scope.yield {
			c.writeInlineValue(scope, "", prefix+value)
			return
		}
	}
	c.writeValueReturn("", prefix, value)
}

func (c *compiler) inlineWhenReturn() *inlineValueScope {
	for scope := c.inlineValue; scope != nil; scope = scope.outer {
		if scope.branch {
			return scope
		}
	}
	return nil
}

func (c *compiler) writeInlineWhenValue(scope *inlineValueScope, expr ast.Expr) {
	value := "nil"
	if expr != nil {
		when := scope.when
		var expected *ast.TypeRef
		if when.IsNullable() {
			expected = &ast.TypeRef{Name: when.GetTypeTag(), IsList: when.IsListType(), Nullable: true}
		}
		value = c.compileValueResult(expr, expected, scope.page, expected == nil && c.models[when.GetTypeTag()] != nil)
	}
	c.writeInlineValue(scope, "", value)
}

func (c *compiler) writeInlineValueScope(sub *compiler, goType, body string) string {
	scope := sub.inlineValue
	c.closureError = sub.closureError
	c.write("var %s %s", scope.result, goType)
	if scope.label != "" {
		c.write("%s:", scope.label)
	}
	c.write("switch {")
	c.write("default:")
	c.shiftAwaitSuspensions(scope.firstSuspension, c.b.Len())
	c.b.WriteString(body)
	c.write("}")
	return scope.result
}

func (c *compiler) controlLabel(scope *controlScope) string {
	if scope.label == "" {
		c.resultTmp++
		scope.label = scope.prefix + strconv.Itoa(c.resultTmp)
	}
	return scope.label
}

func writeControlScope(target *strings.Builder, body string, scope *controlScope) {
	if scope.label == "" {
		target.WriteString(body)
		return
	}
	target.WriteString(body[:scope.header])
	target.WriteString(scope.indent + scope.label + ":\n")
	target.WriteString(body[scope.header:])
}

func (c *compiler) withLoopScope(emit func()) {
	var body strings.Builder
	parent, previous := c.b, c.loopScope
	scope := &controlScope{prefix: "_loop", indent: c.indent}
	firstSuspension := c.awaitSuspensionCount()
	c.b, c.loopScope = &body, scope
	emit()
	c.b, c.loopScope = parent, previous
	c.appendAwaitControlScope(body.String(), scope, firstSuspension)
}

func (c *compiler) awaitSuspensionCount() int {
	if prefix := c.awaitPhasePrefix; prefix != nil {
		return len(prefix.cut.suspensions)
	}
	return 0
}

func (c *compiler) appendAwaitControlScope(body string, scope *controlScope, firstSuspension int) {
	if c.awaitPhasePrefix != nil {
		offset := c.b.Len()
		// Verified suspension sites occur inside the scope, after its label.
		if scope.label != "" {
			offset += len(scope.indent) + len(scope.label) + len(":\n")
		}
		c.shiftAwaitSuspensions(firstSuspension, offset)
	}
	writeControlScope(c.b, body, scope)
}

func (c *compiler) shiftAwaitSuspensions(firstSuspension, offset int) {
	if prefix := c.awaitPhasePrefix; prefix != nil {
		for index := firstSuspension; index < len(prefix.cut.suspensions); index++ {
			prefix.cut.suspensions[index].beforeIO += offset
			prefix.cut.suspensions[index].afterIO += offset
		}
	}
}

func (c *compiler) markLoopHeader() {
	if c.loopScope != nil {
		c.loopScope.header = c.b.Len()
	}
}

func (c *compiler) compileLoopJump(keyword string) {
	if c.loopScope == nil {
		c.write("%s", keyword)
		return
	}
	c.write("%s %s", keyword, c.controlLabel(c.loopScope))
}

func (c *compiler) compileLoopHeader(loop *ast.ForStmt) {
	if loop.VarName == "" {
		c.markLoopHeader()
		c.write("for {")
		if loop.Collection != nil {
			indent := c.indent
			c.indent += "\t"
			condition := c.compileBooleanValue(loop.Collection)
			c.write("if !(%s) { break }", condition)
			c.indent = indent
		}
		return
	}
	name := c.bindings.name(loop.VarName)
	if bounds, ok := loop.Collection.(*ast.RangeExpr); ok {
		c.compileRangeLoopHeader(name, bounds)
		return
	}
	collection := c.compileMaterializedValue(loop.Collection, nil)
	c.markLoopHeader()
	if c.isChannelVar(loop.Collection) {
		element := c.nativeNullableChannelElement(loop.Collection)
		incoming := c.channelElementBinding(name, element)
		c.write("for %s := range %s {", incoming, collection)
		c.compileReceivedChannelBinding("\t", name, incoming, element)
	} else {
		c.write("for _, %s := range %s {", name, collection)
	}
}

// Statement branches retain their enclosing Go return/error and loop scopes.
func (c *compiler) statementCompiler() compiler {
	sub := *c
	sub.b = &strings.Builder{}
	sub.vars = maps.Clone(c.vars)
	sub.paginationTotals = maps.Clone(c.paginationTotals)
	return sub
}

func (c *compiler) compileWhenStatement(expr *ast.WhenExpr) {
	sub := c.statementCompiler()
	firstSuspension := c.awaitSuspensionCount()
	sub.inlineWhen = false
	sub.statementWhen = nil
	scope := &controlScope{prefix: "_when", indent: c.indent}
	subject := ""
	if expr.Subject != nil {
		subject = sub.compileBooleanValue(expr.Subject)
		if hasWhenMembershipPattern(expr) {
			subject = sub.captureExpressionValue(expr.Subject, subject, sub.goTypeForExpr(expr.Subject))
		} else if !isStaticallyNull(expr.Subject) {
			sub.resultTmp++
			name := "_subject" + strconv.Itoa(sub.resultTmp)
			sub.write("%s := %s", name, subject)
			subject = name
		}
	}
	sub.statementWhen = scope
	scope.header = sub.b.Len()
	sub.write("switch {")
	sub.write("default:")
	sub.indent += "\t"
	if expr.Subject == nil && c.hasChannelBranch(expr) {
		sub.compileSelectBody(expr)
	} else if sub.sealedWhenOwner(expr) != nil {
		sub.compileSealedWhenBranches(expr, subject)
	} else if untypedWhenTypeSwitch(expr) {
		sub.compileWhenSwitch(expr, subject+".(type)")
	} else {
		sub.compileWhenConditions(expr, subject)
	}
	sub.indent = c.indent
	sub.write("}")
	c.resultTmp = max(c.resultTmp, sub.resultTmp)
	c.closureError = sub.closureError
	c.appendAwaitControlScope(sub.b.String(), scope, firstSuspension)
}

// Untyped internal expressions can already name Go types. Analyzed Luxo
// values use static matching rather than a Go interface type switch.
func untypedWhenTypeSwitch(expr *ast.WhenExpr) bool {
	subject := expr.Subject
	return subject != nil && subject.GetTypeTag() == "" && !subject.IsListType() && hasWhenTypeBranch(expr)
}

func hasWhenTypeBranch(expr *ast.WhenExpr) bool {
	for _, branch := range expr.Branches {
		if branch.IsType != "" {
			return true
		}
	}
	return false
}
