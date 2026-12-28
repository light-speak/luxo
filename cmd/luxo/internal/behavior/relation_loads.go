package behavior

import (
	"strings"

	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

func (w *walker) generatedRelationLoads(model, action string, pos token.Position) {
	if w.hasSoft && (action == "get" || action == "list") {
		w.relationLoadProjection(model, pos)
	}
}

func (w *walker) analyzedRelationLoads(body *ast.Block, result *ast.TypeRef, includeClient bool, params ...*ast.ParamDecl) {
	if !w.hasSoft || body == nil {
		return
	}
	for _, load := range w.relationLoadInputs().Inspect(body, result, params...) {
		if load.Indirect {
			if len(load.Business) != 0 || includeClient && len(load.Client) != 0 {
				w.step("unknown", "", "relation loading through function result", load.At)
			}
			continue
		}
		for _, path := range load.Business {
			w.relationLoadPath(load.Model, path)
		}
		if includeClient {
			for _, path := range load.Client {
				if model := w.relationLoadPath(load.Model, path); model != "" {
					w.relationLoadProjection(model, load.At)
				}
			}
		}
	}
}

func (w *walker) relationLoadProjection(model string, pos token.Position) {
	object := w.catalog.Models[model]
	if object == nil {
		w.step("unknown", w.modelID(model), "missing relation load model", pos)
		return
	}
	for _, field := range object.Fields {
		if field.Role() == wire.Relation && emitsResponseField(field) {
			context := projectionContext{projectionSource: projectionSource{w.module, model}, loadsRelations: true}
			w.projectionRoot(w.node, context, pos)
			return
		}
	}
}

func (w *walker) relationLoadPath(model string, path []string) string {
	for _, name := range path {
		field := declaredField(w.models[model], name)
		if field == nil || field.Type == nil || w.models[field.Type.Name] == nil {
			return ""
		}
		w.relationLoadFilters(w.node, w.models[model], name, w.models[field.Type.Name])
		model = field.Type.Name
	}
	return model
}

func (b *builder) projectRelationLoad(n *Node, context projectionContext, model *ast.ModelDecl, name string, field wire.Field) {
	if field.Role() != wire.Relation || !emitsResponseField(field) {
		return
	}
	module, _, _ := b.projectedModelField(context, model, name, field)
	if module == "" {
		return
	}
	targetName := strings.Trim(field.Type, "[]?")
	target := b.models[targetName]
	if target == nil {
		n.add("unknown", "", "missing relation load target "+targetName, model.Pos)
		return
	}
	b.relationLoadFilters(n, model, name, target)
	child := projectionContext{projectionSource: projectionSource{module, target.Name}, loadsRelations: true}
	n.add("projection", child.id(), name, model.Pos)
	b.project(child)
}

func (b *builder) relationLoadFilters(n *Node, model *ast.ModelDecl, name string, target *ast.ModelDecl) {
	if field := declaredField(model, name); field != nil {
		if via := directive(field.Directives, "via"); via != nil && !b.relationLoaderHop(n, model, name, target, via) {
			return
		}
	}
	b.softRelationFilter(n, target, name)
}

func (b *builder) relationLoaderHop(n *Node, model *ast.ModelDecl, name string, target *ast.ModelDecl, via *ast.Directive) bool {
	collection, member := via.ViaFields()
	if link := declaredField(model, collection); link != nil && link.Type != nil {
		if through := b.models[link.Type.Name]; through != nil {
			b.softRelationFilter(n, through, name)
			if field := declaredField(through, member); field != nil && field.Type != nil && field.Type.Name == target.Name {
				return true
			}
		}
	}
	n.add("unknown", "", "missing relation loader hop", via.Pos)
	return false
}

func (b *builder) softRelationFilter(n *Node, target *ast.ModelDecl, name string) {
	if target != nil {
		if soft := directive(target.Directives, "soft"); soft != nil {
			n.add("filter", b.fieldID(target.Name, "deletedAt"), "is null when loading "+name, soft.Pos)
		}
	}
}
