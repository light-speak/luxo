package semantic

import (
	"fmt"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
)

const (
	viaCollectionCode = "semantic.via_collection"
	// ViaMemberCode points at the member step's dot in the AST.
	ViaMemberCode = "semantic.via_member"
)

// @via is a public projection. Both hops must be direct relations that could
// be selected by the same caller, including on inherited models.
func (a *Analyzer) validateVia(model *ast.ModelDecl, field *ast.FieldDecl, via *ast.Directive, count int) {
	if count != 1 {
		a.addError(via.Pos, "duplicate @via directive / @via 不能重复声明")
		return
	}
	if field.Type == nil || !field.Type.IsList || field.Type.Nullable || a.types[field.Type.Name].Kind != TypeModel {
		a.addError(via.Pos, "@via requires a non-null model list / @via 结果必须是非空模型列表")
		return
	}
	if field.Computed != nil || field.Default != nil || hasModelDirective(field.Directives, "by") {
		a.addError(via.Pos, "@via cannot have a default, computed body or @by / @via 不能与默认值、计算字段或 @by 并用")
		return
	}
	collection, member := via.ViaFields()
	if collection == "" {
		// The directive checker reports malformed paths before resolving hops.
		return
	}
	root := a.types[model.Name].LookupField(collection)
	if root == nil || root.Type == nil || !root.Type.IsList || root.Type.Kind != TypeModel {
		a.addViaHopError(via, viaCollectionError, "@via requires a list relation '%s.%s' / 路径第一段必须是模型的列表关系", model.Name, collection)
		return
	}
	if !a.viaAccessible(via, viaCollectionError, model.Name, root) {
		return
	}
	edge := a.types[root.Type.Name]
	leaf := edge.LookupField(member)
	if leaf == nil || leaf.Type == nil || leaf.Type.IsList || leaf.Type.Name != field.Type.Name {
		a.addViaHopError(via, viaMemberError, "@via requires a single relation '%s.%s' to '%s' / 路径第二段必须是指向目标模型的单对象关系", edge.Name, member, field.Type.Name)
		return
	}
	if !a.viaAccessible(via, viaMemberError, edge.Name, leaf) {
		return
	}
	owner := a.typeOwners.ownerOf(model.Name)
	const moduleError = "@via must follow relations in the same module / @via 的两段关系必须属于同一模块"
	if owner != a.typeOwners.ownerOf(edge.Name) {
		a.addViaHopError(via, viaCollectionError, moduleError)
	} else if owner != a.typeOwners.ownerOf(leaf.Type.Name) {
		a.addViaHopError(via, viaMemberError, moduleError)
	}
}

func (a *Analyzer) viaAccessible(via *ast.Directive, code errorCode, model string, field *FieldInfo) bool {
	for _, name := range field.Directives {
		if inferred.BlocksViaHop(name) {
			a.addViaHopError(via, code, "@via requires a directly accessible relation: '%s.%s' uses @%s / 路径不能经过其他 @via、隐藏或有条件可见的关系", model, field.Name, name)
			return false
		}
	}
	return true
}

func (a *Analyzer) addViaHopError(via *ast.Directive, code errorCode, message string, args ...any) {
	// Reaching this point requires ViaFields to have validated both operands.
	member := via.Args[0].Value.(*ast.MemberExpr)
	pos := member.Pos
	if code == viaCollectionError {
		pos = member.Object.GetPos()
	}
	a.errors = append(a.errors, Error{metadata: code, Pos: pos, Message: fmt.Sprintf(message, args...)})
}
