package codegen

import "github.com/light-speak/luxo/pkg/ast"

func scopeLetBlock(call *ast.CallExpr) (*ast.MemberExpr, *ast.LambdaExpr) {
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok || member.Field != "let" || len(call.Args) != 1 {
		return nil, nil
	}
	block, _ := call.Args[0].Value.(*ast.LambdaExpr)
	return member, block
}

func (c *compiler) compileScopeLet(member *ast.MemberExpr, block *ast.LambdaExpr) string {
	receiver := c.valueTypeRef(member.Object)
	value := c.compileMaterializedValue(member.Object, receiver)
	sub := c.valueCompiler()
	sub.indent += "\t"
	parameter := "it"
	if len(block.Params) != 0 {
		parameter = block.Params[0]
	}
	parameterName := c.bindings.name(parameter)
	writeStringParts(sub.b,
		sub.indent, "var ", parameterName, " ", c.scopedValueGoType(receiver), " = ", value, "\n",
		sub.indent, "_ = ", parameterName, "\n",
	)
	parameterType, _ := c.valTypeFromExpr(member.Object)
	parameterType.isValue = false
	parameterType.nullable = receiver.Nullable
	parameterType.isChan = receiver.Name == "Channel" && !receiver.Nullable && !receiver.IsList
	if len(receiver.TypeArgs) > 0 {
		parameterType.typeRef = receiver
	}
	sub.vars[parameter] = parameterType

	result := c.valueTypeRef(block)
	sub.valueResult = result
	sub.compileValueBranch(block)
	return c.finishValueClosure(sub, c.scopedValueGoType(result), sub.b.String())
}

func (c *compiler) scopedValueGoType(ref *ast.TypeRef) string {
	if nativeValueChannel(ref) {
		channel := *ref
		channel.Nullable = false
		return resolveGoType(&channel)
	}
	return compiledFunctionGoType(ref, c.models)
}

func (c *compiler) valueTypeRef(expression ast.Expr) *ast.TypeRef {
	if ref := c.genericTypeRef(expression); ref != nil {
		return ref
	}
	ref := &ast.TypeRef{Name: expression.GetTypeTag(), Nullable: expression.IsNullable(), IsList: expression.IsListType()}
	if name, ok := expression.(*ast.Ident); ok {
		if binding := c.vars[name.Name].typeRef; binding != nil {
			ref.TypeArgs = binding.TypeArgs
			ref.LegacyModelChannel = binding.LegacyModelChannel
		}
	}
	return ref
}
