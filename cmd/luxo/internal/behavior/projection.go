package behavior

import (
	"maps"
	"slices"
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/token"
)

type projectionSource struct {
	module, model string
}

type projectionContext struct {
	projectionSource
	gateway            bool
	loadsRelations     bool
	aggregateSnapshots string
}

func (p projectionContext) id() string {
	id := "projection:" + p.module + "/" + p.model + ".*"
	if !p.gateway {
		id += ":local"
	}
	if p.loadsRelations {
		id += ":load"
	}
	if p.aggregateSnapshots != "" {
		id += ":snapshot"
		if p.aggregateSnapshots != "." {
			id += ":" + p.aggregateSnapshots
		}
	}
	return id
}

// A leading dot denotes the root and separates a field path from its prefix.
// Sibling paths stay distinct even when both fields have the same model type.
func (p projectionContext) childSnapshots(field string) string {
	if p.aggregateSnapshots == "" || p.aggregateSnapshots == ".*" {
		return p.aggregateSnapshots
	}
	prefix := "." + field
	var paths []string
	for path := range strings.SplitSeq(p.aggregateSnapshots, ",") {
		if relative, ok := strings.CutPrefix(path, prefix); ok {
			if relative == "" {
				paths = append(paths, ".")
			} else if relative[0] == '.' {
				paths = append(paths, relative)
			}
		}
	}
	return strings.Join(paths, ",")
}

func (b *builder) projection(n *Node, method *wire.Method, body *ast.Block, pos token.Position) {
	if method == nil {
		n.add("unknown", "", "missing response method", pos)
		return
	}
	name := strings.Trim(method.Result, "[]?")
	context := projectionContext{
		projectionSource: projectionSource{method.Service, name},
		gateway:          b.models[name] != nil && method.Access == "public" && method.Mode != "stream",
	}
	if b.hasAggregates && method.Mode != "stream" && (b.models[name] != nil || b.responseObject(name) != nil) {
		if paths := codegen.AggregateSnapshotPaths(body, b.models); len(paths) != 0 {
			context.aggregateSnapshots = "." + strings.Join(paths, ",.")
		}
	}
	b.projectionRoot(n, context, pos)
}

func (b *builder) projectionRoot(n *Node, context projectionContext, pos token.Position) {
	if !b.linkProjection(n, context, pos, "") {
		return
	}
	if b.projectionRoots == nil {
		b.projectionRoots = make(map[projectionContext]struct{})
	}
	b.projectionRoots[context] = struct{}{}
}

func (b *builder) responseObject(name string) *wire.Object {
	if object := b.catalog.Types[name]; object != nil {
		return object
	}
	return b.catalog.Events[name]
}

func (b *builder) linkProjection(n *Node, context projectionContext, pos token.Position, visibility string) bool {
	name := context.model
	if b.models[name] != nil || b.responseObject(name) != nil {
		n.add("projection", context.id(), visibility, pos)
		return true
	}
	if _, enum := b.catalog.Enums[name]; !enum && !inferred.ScalarColumnType(name) && name != "Void" {
		n.add("unknown", "", "missing response type "+name, pos)
	}
	return false
}

func (b *builder) projections() {
	for model, owner := range b.owners {
		b.project(projectionContext{projectionSource: projectionSource{owner, model}, gateway: true})
	}
	for context := range b.projectionRoots {
		b.project(context)
	}
}

func (b *builder) project(context projectionContext) {
	id := context.id()
	if b.nodes[id] != nil {
		return
	}
	model := b.models[context.model]
	if model == nil {
		b.projectValue(context, id)
		return
	}
	n := b.add(id, model.Pos)
	object := b.catalog.Models[context.model]
	if object == nil {
		n.add("unknown", "", "missing response model", model.Pos)
		return
	}
	for _, name := range slices.Sorted(maps.Keys(object.Fields)) {
		field := object.Fields[name]
		if context.loadsRelations {
			b.projectRelationLoad(n, context, model, name, field)
		} else {
			b.projectModelField(n, context, model, name, field)
		}
	}
}

func (b *builder) projectModelField(n *Node, context projectionContext, model *ast.ModelDecl, name string, field wire.Field) {
	if !emitsResponseField(field) {
		return
	}
	module, decl, federated := b.projectedModelField(context, model, name, field)
	if module == "" {
		return
	}
	conditional := field.Access() == wire.Conditional
	var visibility string
	if federated {
		// The gateway merges a resolver response without the parent's
		// field encoder. A conditional field here needs separate evidence.
		if conditional {
			n.add("unknown", "", "federated field visibility", model.Pos)
			visibility = "visibility unresolved"
		}
	} else {
		var emitted bool
		emitted, visibility = b.responseField(n, module, model.Name, decl, conditional, model.Pos)
		if !emitted {
			return
		}
	}
	fieldID := b.fieldID(model.Name, name)
	f := b.nodes[fieldID]
	if f == nil {
		f = b.add(fieldID, model.Pos)
		f.Origin = "generated"
	}
	kind := "projection"
	if field.Role() == wire.Computed {
		root, _, _ := strings.Cut(context.aggregateSnapshots, ",")
		if root == "." || root == ".*" {
			kind = snapshotProjection
		}
	}
	n.Steps = append(n.Steps, Step{Kind: kind, Target: fieldID, Value: visibility, At: f.At})
	parent := len(n.Steps)
	related := strings.Trim(field.Type, "[]?")
	if field.Role() == wire.Relation && b.models[related] != nil {
		child := projectionContext{projectionSource: projectionSource{module, related}}
		if context.aggregateSnapshots == ".*" {
			child.aggregateSnapshots = context.aggregateSnapshots
		}
		n.Steps = append(n.Steps, Step{Kind: "projection", Target: child.id(), At: f.At, Within: parent})
		b.project(child)
		if federated && b.hasSoft {
			b.relationLoadFilters(n, model, name, b.models[related])
			child.loadsRelations = true
			n.Steps = append(n.Steps, Step{Kind: "projection", Target: child.id(), At: f.At, Within: parent})
			b.project(child)
		}
	}
}

func emitsResponseField(field wire.Field) bool {
	return field.Access() != wire.Hidden && field.Access() != wire.Internal
}

type sealedResponse struct {
	pos    token.Position
	params []*ast.ParamDecl
}

func (b *builder) indexSealedResponses(declarations []*ast.SealedDecl) {
	if len(declarations) == 0 {
		return
	}
	if b.sealedResponses == nil {
		b.sealedResponses = make(map[string]sealedResponse)
	}
	for _, decl := range declarations {
		b.sealedResponses[decl.Name] = sealedResponse{pos: decl.Pos}
		for _, variant := range decl.Variants {
			// A variant has no position of its own in the source AST.
			pos := decl.Pos
			if len(variant.Fields) > 0 {
				pos = variant.Fields[0].Pos
			}
			b.sealedResponses[decl.Name+"."+variant.Name] = sealedResponse{pos, variant.Fields}
		}
	}
}

func (b *builder) sealedResponseFieldPosition(parent sealedResponse, kind, name, typeName string) token.Position {
	pos := parent.pos
	if kind == "sealed" {
		if variant, ok := b.sealedResponses[typeName]; ok {
			pos = variant.pos
		}
	} else {
		for _, param := range parent.params {
			if param.Name == name {
				pos = param.Pos
				break
			}
		}
	}
	return pos
}

func (b *builder) projectValue(context projectionContext, id string) {
	name := context.model
	object := b.responseObject(name)
	sealed, knownSealed := b.sealedResponses[name]
	pos := sealed.pos
	var declarations []*ast.FieldDecl
	var decl *ast.TypeDecl
	if !knownSealed {
		decl = b.responseType(name)
		if decl != nil {
			pos, declarations = decl.Pos, decl.Fields
		}
	}
	n := b.add(id, pos)
	if decl == nil && b.catalog.Types[name] != nil && object.Kind == "" {
		n.add("unknown", "", "missing response type declaration "+name, pos)
	}
	for _, fieldName := range slices.Sorted(maps.Keys(object.Fields)) {
		field := object.Fields[fieldName]
		if !emitsResponseField(field) {
			continue
		}
		decl := inferred.FieldByName(declarations, fieldName)
		fieldPos := pos
		if decl != nil {
			fieldPos = decl.Pos
		} else if knownSealed {
			fieldPos = b.sealedResponseFieldPosition(sealed, object.Kind, fieldName, field.Type)
		}
		emitted, visibility := b.responseField(n, context.module, name, decl, field.Access() == wire.Conditional, fieldPos)
		if !emitted {
			continue
		}
		// The gateway federates only a direct model result. A wrapper is
		// encoded by the method's service, including its nested model values.
		child := projectionContext{
			projectionSource:   projectionSource{context.module, strings.Trim(field.Type, "[]?")},
			aggregateSnapshots: context.childSnapshots(fieldName),
		}
		if b.linkProjection(n, child, fieldPos, visibility) {
			b.project(child)
		}
	}
}

func (b *builder) projectedModelField(context projectionContext, model *ast.ModelDecl, name string, field wire.Field) (module string, decl *ast.FieldDecl, federated bool) {
	if context.gateway && b.federatesField(model, name, field) {
		return field.Source(), nil, true
	}
	if context.module == b.owners[model.Name] {
		if field.Source() == "" {
			return context.module, declaredField(model, name), false
		}
		return "", nil, false
	}
	if stub := b.extensions[context.projectionSource]; stub != nil {
		decl := inferred.FieldByName(stub.Fields, name)
		if decl == nil && name == inferred.PrimaryKeyName(model) {
			return context.module, nil, false
		}
		if decl != nil &&
			directive(decl.Directives, "hidden") == nil && directive(decl.Directives, "internal") == nil {
			return context.module, decl, false
		}
	}
	return "", nil, false
}

func (b *builder) federatesField(model *ast.ModelDecl, name string, field wire.Field) bool {
	source := field.Source()
	if source == "" || field.Role() != wire.Relation {
		return false
	}
	extension := b.extensions[projectionSource{source, model.Name}]
	if extension == nil {
		return false
	}
	decl := inferred.FieldByName(extension.Fields, name)
	if decl == nil || decl.Type == nil {
		return false
	}
	key := inferred.ForeignKeyName(model.Name, inferred.PrimaryKeyName(model))
	if _, to := directive(decl.Directives, "by").ByFields(); to != nil {
		key = to.Name
	}
	method := b.catalog.APIs["svc:resolve:"+decl.Type.Name+":"+key]
	return method != nil && method.Service == source && method.Access == "internal"
}
