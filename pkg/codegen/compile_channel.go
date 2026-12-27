package codegen

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
)

func nullableChannelType(ref *ast.TypeRef) bool {
	return ref != nil && ref.Name == "Channel" && ref.Nullable && !ref.IsList
}

// Channel values carry their own nil state. Resolver ABI pointers are
// converted at the boundary without changing the channel's identity.
func unwrapNullableChannel(value string, ref *ast.TypeRef) string {
	pointerType := resolveGoType(ref)
	channelType := strings.TrimPrefix(pointerType, "*")
	return fmt.Sprintf("func(value %s) %s { if value == nil { return nil }; return *value }(%s)", pointerType, channelType, value)
}

func wrapNullableChannel(value string, ref *ast.TypeRef, nullable bool) string {
	if value == "nil" {
		return value
	}
	if !nullable {
		return "new(" + value + ")"
	}
	pointerType := resolveGoType(ref)
	channelType := strings.TrimPrefix(pointerType, "*")
	return fmt.Sprintf("func(value %s) %s { if value == nil { return nil }; return &value }(%s)", channelType, pointerType, value)
}

type selectReceive struct {
	channel string
	element valType
}

// Only ordinary channels with a different model element layout need the
// compiled reference representation for value slots.
func (c *compiler) channelNeedsModelReferences(ref *ast.TypeRef) bool {
	for ref != nil && ref.Name == "Channel" && len(ref.TypeArgs) == 1 {
		if ref.LegacyModelChannel {
			return false
		}
		ref = ref.TypeArgs[0]
	}
	return ref != nil && c.models[ref.Name] != nil && (!ref.Nullable || ref.IsList)
}

func nativeValueChannel(ref *ast.TypeRef) bool {
	for ref != nil && ref.Name == "Channel" && len(ref.TypeArgs) == 1 {
		if ref.LegacyModelChannel {
			return true
		}
		ref = ref.TypeArgs[0]
	}
	return false
}

// Capture multiple operands before later receivers can change earlier values.
func (c *compiler) prepareSelectReceive(condition ast.Expr, capture bool) selectReceive {
	receive, valid := condition.(*ast.UnaryExpr)
	if !valid || receive.Op != "<-" {
		panic(&InternalCompilerError{Detail: "channel receive binding requires a receive expression"})
	}
	element := c.loopElementType(receive.Value)
	value := c.compileExpr(receive.Value)
	if capture {
		c.resultTmp++
		name := "_selectChannel" + strconv.Itoa(c.resultTmp)
		c.write("%s := %s", name, value)
		value = name
	}
	return selectReceive{channel: value, element: element}
}

func (c *compiler) compileSelectBranch(branch *ast.WhenBranch, receive selectReceive) {
	binding, incoming := "", ""
	var previous lexicalBinding
	var nativeNullable *ast.TypeRef
	if lambda, ok := branch.Body.(*ast.LambdaExpr); ok && len(lambda.Params) > 0 {
		name := lambda.Params[0]
		previous = c.saveBinding(name)
		c.vars[name] = receive.element
		delete(c.paginationTotals, name)
		binding = c.bindings.name(name)
		// The captured element already records the native channel layout.
		if receive.element.isValue && nullableChannelType(receive.element.typeRef) {
			nativeNullable = receive.element.typeRef
		}
		incoming = c.channelElementBinding(binding, nativeNullable)
		c.write("case %s := <-%s:", incoming, receive.channel)
	} else {
		c.write("case <-%s:", receive.channel)
	}
	indent := c.indent
	c.indent += "\t"
	if binding != "" {
		c.compileReceivedChannelBinding("", binding, incoming, nativeNullable)
		c.write("_ = %s", binding)
	}
	c.compileValueBranch(branch.Body)
	if binding != "" {
		c.restoreBinding(previous)
	}
	c.indent = indent
}

func (c *compiler) compileChannelValue(s *ast.ValStmt) bool {
	if !c.isChannelConstructor(s.Value) {
		return false
	}
	ref := s.Type
	if ref == nil {
		ref = c.genericTypeRef(s.Value)
	}
	if ref == nil || ref.Name != "Channel" || len(ref.TypeArgs) != 1 {
		panic(&InternalCompilerError{Detail: "Channel constructor missing explicit element type"})
	}
	call := s.Value.(*ast.CallExpr)
	capacity := "0"
	if len(call.Args) > 0 {
		capacity = "_luxoCapacity" + s.Name
		c.write("%s := int64(%s)", capacity, c.compileExpr(call.Args[0].Value))
		c.write("if %s < 0 || uint64(%s) > uint64(^uint(0)>>1) {", capacity, capacity)
		c.writeErrorReturn("\t", "errors.BadRequest")
		c.write("}")
	}
	c.write("%s := make(%s, %s)", c.bindings.name(s.Name), compiledFunctionGoType(ref, c.models), capacity)
	c.vars[s.Name] = valType{isChan: true, name: "Channel", typeRef: ref}
	return true
}

func (c *compiler) channelTypeRef(expr ast.Expr) *ast.TypeRef {
	if ref := c.genericTypeRef(expr); ref != nil {
		return ref
	}
	if value, ok := unwrapQuestion(expr); ok {
		return unwrapResultType(c.channelTypeRef(value))
	}
	if name, ok := expr.(*ast.Ident); ok {
		return c.vars[name.Name].typeRef
	}
	if call, ok := expr.(*ast.CallExpr); ok {
		if name, ok := call.Func.(*ast.Ident); ok && c.functions[name.Name] != nil {
			return c.functions[name.Name].ReturnType
		}
	}
	if receive, ok := expr.(*ast.UnaryExpr); ok && receive.Op == "<-" {
		if ref := c.channelTypeRef(receive.Value); ref != nil && len(ref.TypeArgs) == 1 {
			return ref.TypeArgs[0]
		}
	}
	return nil
}

func (c *compiler) genericTypeRef(expr ast.Expr) *ast.TypeRef {
	if c.generator == nil {
		return nil
	}
	return c.generator.genericExprTypes[expr]
}

func (c *compiler) compileChannelSendValue(channel, value ast.Expr) string {
	ref := c.channelTypeRef(channel)
	if ref == nil || len(ref.TypeArgs) != 1 {
		return c.compileExpr(value)
	}
	expression := c.compileAssignedValue(value, ref.TypeArgs[0])
	element := ref.TypeArgs[0]
	if ref.LegacyModelChannel && !element.IsList {
		if nullableChannelType(element) {
			return wrapNullableChannel(expression, element, value.IsNullable())
		}
		return "*(" + expression + ")"
	}
	return expression
}

func (c *compiler) receivedModelNeedsReference(expr *ast.UnaryExpr) bool {
	if expr.Op != "<-" || !expr.IsModelType() || expr.IsListType() {
		return false
	}
	ref := c.channelTypeRef(expr.Value)
	return ref != nil && ref.LegacyModelChannel
}

// Materialize both operands before suspending so a channel wait never retains
// the generated memory lock and operand evaluation stays synchronized.
func (c *compiler) compileAwaitChannelSend(expr *ast.BinaryExpr) {
	channel := c.captureAwaitChannel(expr.Left)
	value := c.compileChannelSendValue(expr.Left, expr.Right)
	c.resultTmp++
	sent := "_awaitSent" + strconv.Itoa(c.resultTmp)
	c.write("%s := api.ChannelSendValue(%s, %s)", sent, channel, value)
	beforeIO := c.b.Len() + 1
	c.write("%s <- %s", channel, sent)
	c.awaitPhasePrefix.cut.suspensions = append(c.awaitPhasePrefix.cut.suspensions, awaitSuspension{
		beforeIO: beforeIO, afterIO: c.b.Len() + 1, channelSend: true,
	})
}

func (c *compiler) compileAwaitChannelReceive(expr *ast.UnaryExpr) string {
	channel := c.captureAwaitChannel(expr.Value)
	c.resultTmp++
	received := "_awaitReceived" + strconv.Itoa(c.resultTmp)
	beforeIO := c.b.Len() + 1
	c.write("%s := <-%s", received, channel)
	c.awaitPhasePrefix.cut.suspensions = append(c.awaitPhasePrefix.cut.suspensions, awaitSuspension{beforeIO: beforeIO, afterIO: c.b.Len() + 1})
	if c.receivedModelNeedsReference(expr) {
		return "(&" + received + ")"
	}
	if element := c.nativeNullableChannelElement(expr.Value); element != nil {
		return unwrapNullableChannel(received, element)
	}
	return received
}

func (c *compiler) compileAwaitChannelRangeHeader(loop *ast.ForStmt) {
	channel := c.captureAwaitChannel(loop.Collection)
	c.markLoopHeader()
	c.write("for {")
	c.resultTmp++
	index := strconv.Itoa(c.resultTmp)
	open, failure := "_awaitOpen"+index, "_awaitRangeErr"+index
	name := c.bindings.name(loop.VarName)
	element := c.nativeNullableChannelElement(loop.Collection)
	incoming := c.channelElementBinding(name, element)
	beforeIO := c.b.Len() + 1
	c.write("\t%s, %s, %s := api.ChannelRangeReceive(ctx, %s)", incoming, open, failure, channel)
	c.write("\tif %s != nil {", failure)
	c.writeErrorReturn("\t\t", failure)
	c.write("\t}")
	prefix := c.awaitPhasePrefix
	prefix.cut.suspensions = append(prefix.cut.suspensions, awaitSuspension{beforeIO: beforeIO, afterIO: c.b.Len() + 1})
	c.write("\tif !%s { break }", open)
	c.compileReceivedChannelBinding("\t", name, incoming, element)
}

func (c *compiler) captureAwaitChannel(expr ast.Expr) string {
	operand := c.compileExpr(expr)
	c.resultTmp++
	channel := "_awaitChannel" + strconv.Itoa(c.resultTmp)
	c.write("%s := %s", channel, operand)
	return channel
}

func (c *compiler) nativeNullableChannelElement(channel ast.Expr) *ast.TypeRef {
	ref := c.channelTypeRef(channel)
	if ref != nil && ref.LegacyModelChannel && len(ref.TypeArgs) == 1 && nullableChannelType(ref.TypeArgs[0]) {
		return ref.TypeArgs[0]
	}
	return nil
}

func (c *compiler) channelElementBinding(name string, nativeNullable *ast.TypeRef) string {
	if nativeNullable == nil {
		return name
	}
	c.resultTmp++
	return "_receivedChannel" + strconv.Itoa(c.resultTmp)
}

func (c *compiler) compileReceivedChannelBinding(indent, name, incoming string, nativeNullable *ast.TypeRef) {
	if nativeNullable != nil {
		c.write("%s%s := %s", indent, name, unwrapNullableChannel(incoming, nativeNullable))
	}
}

// Channel iteration binds its declared payload, including nullability and nested types.
func (c *compiler) loopElementType(collection ast.Expr) valType {
	if channel := c.channelTypeRef(collection); channel != nil && channel.Name == "Channel" && !channel.IsList && len(channel.TypeArgs) == 1 {
		element := channel.TypeArgs[0]
		return valType{
			name: element.Name, typeRef: element, isList: element.IsList, nullable: element.Nullable,
			isChan:  element.Name == "Channel" && !element.IsList,
			isModel: c.models[element.Name] != nil,
			isValue: channel.LegacyModelChannel && !element.IsList,
		}
	}
	item, _ := c.valTypeFromExpr(collection)
	item.isList, item.nullable = false, false
	return item
}
