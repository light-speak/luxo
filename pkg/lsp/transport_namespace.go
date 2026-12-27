package lsp

import (
	"github.com/light-speak/luxo/internal/builtin"
	"github.com/light-speak/luxo/pkg/token"
)

// A lexical binding always wins over a reserved namespace, including in an
// unfinished member expression recovered by the query completion parser.
func reservedNamespaceAtDot(scope queryCompletionScope, dot int) (name string, direct bool) {
	tokens := scope.doc.Tokens
	if dot < 1 || tokens[dot-1].Type != token.Ident {
		return "", false
	}
	receiver := dot - 1
	for receiver >= 2 && isQueryDot(tokens[receiver-1].Type) && tokens[receiver-2].Type == token.Ident {
		receiver -= 2
	}
	if receiver > 0 && isQueryDot(tokens[receiver-1].Type) {
		// The receiver chain starts with a call, index, or other expression.
		return "", false
	}
	name = tokens[receiver].Val
	if !builtin.TransportNamespace(name) && !builtin.UtilityNamespace(name) || scope.bindsNamespaceName(name, tokens[dot].Pos.Offset) {
		return "", false
	}
	return name, receiver == dot-1 && tokens[dot].Type == token.Dot
}

func (scope queryCompletionScope) bindsNamespaceName(name string, before int) bool {
	if _, bound := queryCompletionLocal(scope.body, name, before); bound || scope.param(name) != nil || scope.listenerBinds(name) {
		return true
	}
	return scope.doc.Result.Scope != nil && scope.doc.Result.Scope.LookupReadOnly(name) != nil
}

func transportNamespaceHover(doc *Document, word string, pos Position) (string, bool) {
	cursor, valid := cursorAt(doc.Content, pos)
	if !valid || doc.Result == nil {
		return "", false
	}
	view := queryCompletionView(doc)
	dot, ok := tokenIndex(view.Tokens, cursor.memberDot())
	if !ok || !isQueryDot(view.Tokens[dot].Type) {
		return "", false
	}
	scope := queryCompletionScopeAt(view, view.File, view.Tokens[dot].Pos.Offset)
	namespace, direct := reservedNamespaceAtDot(scope, dot)
	if namespace == "" || builtin.UtilityNamespace(namespace) {
		return "", false
	}
	if namespace == "json" && direct {
		switch word {
		case "valid", "Valid":
			return jsonValidHint, true
		case "rawMessage", "RawMessage":
			return jsonRawMessageHint, true
		}
	}
	return "This built-in access is not supported by the compiler. / 当前编译器不支持此内建访问。", true
}

const (
	jsonValidHint      = "valid(value: Bytes, JSON or null): Boolean — check JSON syntax / 检查 JSON 语法"
	jsonRawMessageHint = "rawMessage(value: Bytes, JSON or null): JSON — reuse the bytes without parsing / 保留原始字节，不解析"
)
