package sourcecontext

import (
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

// Model declarations reference columns without reading a row or reaching an API.
func (a *analysis) scanModelKeys(module string, model *ast.ModelDecl) {
	for _, directive := range model.Directives {
		fields := directive.IndexFields()
		for _, field := range fields {
			if ast.IndexFieldName(field) != a.field.Name || !a.hasField(a.result.Types[model.Name]) {
				continue
			}
			columns := make([]string, len(fields))
			for i, item := range fields {
				columns[i] = ast.IndexFieldName(item)
			}
			pos := field.GetPos()
			a.usage.Sites = append(a.usage.Sites, Site{
				File: pos.File, Position: pos, Kind: directive.Name,
				Subject: module + "." + model.Name + "(" + strings.Join(columns, ", ") + ")",
			})
		}
	}
}

func (a *analysis) canReferenceRelation() bool {
	typ := a.field.Type
	return a.owner.Kind == semantic.TypeModel && typ != nil && !a.field.Computed &&
		(typ.Kind == semantic.TypeModel || (!typ.IsList && inferred.RelationKeyType(typ.Name)))
}

func (a *analysis) scanRelationFields(module, model string, fields []*ast.FieldDecl, extension bool) {
	owner := a.result.Types[model]
	if owner == nil || owner.Kind != semantic.TypeModel {
		// An extension without its owning model cannot identify a local key.
		return
	}
	for _, field := range fields {
		if field.Type == nil || field.Computed != nil || len(field.Directives) == 0 {
			continue
		}
		for _, directive := range field.Directives {
			switch directive.Name {
			case "by", "via":
				a.scanRelationDirective(module, owner, field, directive, extension)
			}
		}
	}
}

func (a *analysis) scanRelationDirective(module string, owner *semantic.ResolvedType, field *ast.FieldDecl, directive *ast.Directive, extension bool) {
	destination := a.result.Types[field.Type.Name]
	if destination == nil || destination.Kind != semantic.TypeModel {
		// An unresolved target cannot identify the declaring field.
		return
	}
	if extension {
		// A projection of an existing foreign relation does not add a mapping.
		if existing := owner.LookupField(field.Name); existing != nil && existing.Pos != field.Pos {
			return
		}
	}
	if directive.Name == "by" {
		local, remote := directive.ByFields()
		if local != nil {
			a.relationSite(module, owner, owner, field.Name, local.Name, local.Pos)
			a.relationSite(module, owner, destination, field.Name, remote.Name, remote.Pos)
		}
		return
	}
	a.scanViaPath(module, owner, destination, field.Name, directive)
}

func (a *analysis) scanViaPath(module string, owner, destination *semantic.ResolvedType, field string, directive *ast.Directive) {
	collection, member := directive.ViaFields()
	if (a.field.Name != collection && a.field.Name != member) || a.result.ModuleForFile(owner.Pos.File).Name != module ||
		a.result.ModuleForFile(destination.Pos.File).Name != module {
		return
	}
	// ViaFields already established the shape of the path. As with a member
	// access, the AST retains the dot's position rather than the suffix token.
	path := directive.Args[0].Value.(*ast.MemberExpr)
	a.relationSite(module, owner, owner, field, collection, path.Object.GetPos())
	if a.field.Name == member {
		// Semantic analysis has resolved both same-module hops. Keep the nil
		// guard for partial field metadata supplied by callers.
		if first := owner.LookupField(collection); first != nil && first.Type != nil {
			a.relationSite(module, owner, a.result.Types[first.Type.Name], field, member, path.Pos)
		}
	}
}

func (a *analysis) relationSite(module string, owner, receiver *semantic.ResolvedType, relation, name string, pos token.Position) {
	if name != a.field.Name || !a.hasField(receiver) {
		return
	}
	a.usage.Sites = append(a.usage.Sites, Site{
		File: pos.File, Position: pos, Subject: module + "." + owner.Name + "." + relation, Kind: "relation",
	})
}
