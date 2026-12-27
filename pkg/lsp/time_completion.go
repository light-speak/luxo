package lsp

import (
	"slices"
	"strings"

	"github.com/light-speak/luxo/internal/builtin"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

func isIntDurationCompletion(tokens []token.Token, dot, index int, exact bool) bool {
	if index == 0 {
		return false
	}
	previous := tokens[index-1]
	if previous.Type == token.Int {
		return exact && tokens[index].Type == token.Dot
	}
	// The lexer keeps "7." as a float until the first member letter is typed.
	return previous.Type == token.Float && previous.Pos.Offset+len(previous.Val) == dot+1 && strings.HasSuffix(previous.Val, ".")
}

func getIntDurationProperties() []CompletionItem {
	units := [...]string{"days", "hours", "minutes", "seconds", "milliseconds"}
	items := make([]CompletionItem, len(units))
	for i, name := range units {
		items[i] = CompletionItem{Label: name, Kind: 10, Detail: name + ": Duration"}
	}
	return items
}

var (
	nullableDurationUnits   = nullableTimeResults(getIntDurationProperties())
	nullableDateTimeMembers = nullableTimeResults(getDateTimeMethods())
)

func nullableTimeResults(items []CompletionItem) []CompletionItem {
	for i := range items {
		signature, description, hasDescription := strings.Cut(items[i].Detail, " — ")
		items[i].Detail = signature + "?"
		if hasDescription {
			items[i].Detail += " — " + description
		}
	}
	return items
}

type timeCompletionType struct {
	name     string
	nullable bool
}

func (s *Server) timeMemberCompletions(scope queryCompletionScope, dot int, receiver ast.Expr, repaired *ast.File) ([]CompletionItem, bool) {
	operator := scope.doc.Tokens[dot]
	safe := operator.Type == token.SafeDot
	var name string
	var typ timeCompletionType
	if hasNamedQueryReceiver(scope.doc.Tokens, dot) {
		name = scope.doc.Tokens[dot-1].Val
	}
	if name != "" && (receiver == nil || receiver.GetTypeTag() == "") {
		typ = scope.timeCompletionNamedType(name, operator.Pos.Offset)
	} else {
		typ = scope.timeCompletionValueType(receiver)
	}
	switch typ.name {
	case "Int", "DateTime":
		if safe {
			if typ.name == "Int" {
				return slices.Clone(nullableDurationUnits), true
			}
			return slices.Clone(nullableDateTimeMembers), true
		}
		if typ.nullable && !scope.nonNullTimeReceiver(receiver, typ.name, repaired) {
			return nil, true
		}
		if typ.name == "Int" {
			return getIntDurationProperties(), true
		}
		return getDateTimeMethods(), true
	}
	if name == "time" {
		if receiver := scope.doc.Result.Types[typ.name]; receiver != nil {
			return s.getTypeMemberCompletions(receiver, typ.name), true
		}
	}
	return nil, false
}

func (scope queryCompletionScope) nonNullTimeReceiver(receiver ast.Expr, typeName string, repaired *ast.File) bool {
	name, ok := receiver.(*ast.Ident)
	if !ok {
		return false
	}
	// Only the detached, repaired callable prefix needs semantic analysis.
	// A complete document already has the checker's flow facts on its AST.
	if name.GetTypeTag() == "" && repaired != nil && !firstTimeMemberInBody(scope.body, receiver) {
		semantic.Analyze([]*ast.File{repaired})
	}
	return name.GetTypeTag() == typeName && !name.IsNullable() && !name.IsListType()
}

// Direct access before any other statement cannot use prior null narrowing.
func firstTimeMemberInBody(body *ast.Block, receiver ast.Expr) bool {
	if len(body.Stmts) != 1 {
		return false
	}
	var expression ast.Expr
	switch first := body.Stmts[0].(type) {
	case *ast.ValStmt:
		expression = first.Value
	case *ast.ExprStmt:
		expression = first.Expr
	case *ast.ReturnStmt:
		expression = first.Value
	}
	member, ok := expression.(*ast.MemberExpr)
	return ok && member.Object == receiver
}

func (scope queryCompletionScope) timeCompletionNamedType(name string, before int) timeCompletionType {
	if value, bound := queryCompletionLocal(scope.body, name, before); bound {
		if declaration, ok := value.(*ast.ValStmt); ok {
			if declaration.Type != nil {
				return timeCompletionScalarRef(declaration.Type)
			}
			return scope.timeCompletionValueType(declaration.Value)
		}
		return timeCompletionType{}
	}
	if param := scope.param(name); param != nil {
		return timeCompletionScalarRef(param.Type)
	}
	if scope.listenerBinds(name) {
		return timeCompletionType{}
	}
	if catalog := scope.doc.Result.Scope; catalog != nil {
		if binding := catalog.LookupReadOnly(name); binding != nil && binding.Kind == semantic.SymVariable && binding.Type != nil && !binding.Type.IsList {
			return timeCompletionType{binding.Type.Name, binding.Type.Nullable}
		}
	}
	return timeCompletionType{}
}

func timeCompletionScalarRef(ref *ast.TypeRef) timeCompletionType {
	if ref == nil || ref.IsList {
		return timeCompletionType{}
	}
	return timeCompletionType{ref.Name, ref.Nullable}
}

// A repaired prefix has no type tags. Infer the built-in values that can
// continue a time expression until the user supplies a valid member.
func (scope queryCompletionScope) timeCompletionValueType(expression ast.Expr) timeCompletionType {
	if expression == nil || expression.IsListType() {
		return timeCompletionType{}
	}
	if known := expression.GetTypeTag(); known != "" {
		// Declared scalar names also have type tags as member receivers.
		// A lexical value with the same name retains its checked type.
		if name, ok := expression.(*ast.Ident); ok && name.Name == known && (known == "DateTime" || known == "Int") &&
			!scope.hasLocalBinding(name.Name, name.Pos.Offset) {
			return scope.timeCompletionNamedType(name.Name, name.Pos.Offset)
		}
		return timeCompletionType{known, expression.IsNullable()}
	}
	switch value := expression.(type) {
	case *ast.Ident:
		return scope.timeCompletionNamedType(value.Name, value.Pos.Offset)
	case *ast.Literal:
		if value.Kind == token.Int {
			return timeCompletionType{name: "Int"}
		}
	case *ast.ObjectExpr:
		return timeCompletionType{name: value.TypeName}
	case *ast.CallExpr:
		return scope.timeCompletionCallType(value)
	case *ast.MemberExpr:
		if scope.timeCompletionValueType(value.Object).name == "DateTime" {
			if signature, known := builtin.DateTimeMember(value.Field); known && signature.MaxArgs == 0 {
				return timeCompletionType{signature.Result, value.SafeCall}
			}
		}
	}
	return timeCompletionType{}
}

func (scope queryCompletionScope) timeCompletionCallType(call *ast.CallExpr) timeCompletionType {
	switch callee := call.Func.(type) {
	case *ast.Ident:
		if (callee.Name == "now" || callee.Name == "today") && !scope.bindsNamespaceName(callee.Name, callee.Pos.Offset) {
			return timeCompletionType{name: "DateTime"}
		}
	case *ast.MemberExpr:
		if name, ok := callee.Object.(*ast.Ident); ok && name.Name == "time" && !scope.bindsNamespaceName(name.Name, name.Pos.Offset) {
			signature, _ := builtin.TimeFunction(callee.Field)
			return timeCompletionType{name: signature.Result}
		}
		if scope.timeCompletionValueType(callee.Object).name == "DateTime" {
			if signature, known := builtin.DateTimeMember(callee.Field); known && signature.MaxArgs != 0 {
				return timeCompletionType{signature.Result, callee.SafeCall}
			}
		}
	}
	return timeCompletionType{}
}
