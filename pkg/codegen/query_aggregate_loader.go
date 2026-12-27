package codegen

import (
	"fmt"
	"slices"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
)

// Only default local batches resolve computed columns from their SQL rows.
// Remember those exact loader identities so replacing one slot cannot turn a
// custom row's zero value into a computed result or disable transaction checks.
type computedLoader struct {
	loaderBindingSlot
	model     *ast.ModelDecl
	adapter   string
	relations []Relation
}

func (g *GeneratorContext) computedLoaders(inputs dataLoaderInputs, slots []loaderBindingSlot) []computedLoader {
	var loaders []computedLoader
	for i, name := range inputs.pkModels {
		model := g.modelDeclarations[name]
		if modelHasComputedAggregates(model) && !slices.Contains(inputs.remotePKModels, name) {
			loaders = append(loaders, inputs.computedLoader(slots[i], model, "ResolveRows"))
		}
	}
	for i, call := range inputs.loadCalls {
		model := g.modelDeclarations[call.modelName]
		if modelHasComputedAggregates(model) && !g.isRemoteLoadCall(call) {
			loaders = append(loaders, inputs.computedLoader(slots[len(inputs.pkModels)+i], model, "ResolveGroups"))
		}
	}
	return loaders
}

func (inputs dataLoaderInputs) computedLoader(slot loaderBindingSlot, model *ast.ModelDecl, adapter string) computedLoader {
	loader := computedLoader{loaderBindingSlot: slot, model: model, adapter: adapter}
	if index := slices.IndexFunc(inputs.relations, func(group modelRelations) bool {
		return group.modelName == model.Name
	}); index >= 0 {
		loader.relations = inputs.relations[index].relations
	}
	return loader
}

func (loader computedLoader) writeAdapter(b *strings.Builder) {
	name := loader.name
	fmt.Fprintf(b, "\tif l.%[1]s != nil && l.%[1]s != l.resolved%[1]s {\n", name)
	fmt.Fprintf(b, "\t\tprevious := l.%s\n", name)
	fmt.Fprintf(b, "\t\tl.%s = dataloader.%s(previous, func(ctx context.Context, rows []*%s, fields []*selection.Field) error {\n", name, loader.adapter, loader.model.Name)
	fmt.Fprintf(b, "\t\t\treturn resolve%sComputedFields(ctx, a, rows, fields)\n\t\t}", loader.model.Name)
	for _, field := range loader.model.Fields {
		if field.Computed != nil {
			relation, _ := computedFieldRelation(field, loader.relations)
			fmt.Fprintf(b, ", dataloader.ComputedColumn{Name: %q, Dependency: %q}", field.Name, relation.LocalKey)
		}
	}
	b.WriteString(")\n")
	fmt.Fprintf(b, "\t\tif l.bound.%[1]s == previous { l.bound.%[1]s = l.%[1]s }\n", name)
	fmt.Fprintf(b, "\t\tl.resolved%[1]s = l.%[1]s\n\t}\n", name)
}
