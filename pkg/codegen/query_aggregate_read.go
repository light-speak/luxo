package codegen

import (
	"fmt"
	"slices"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
)

// Only load batches and selection-aware helpers can emit bindings outside
// the request closure. SQL terminals project stored keys directly.
func (c *compiler) needsAggregateReadBindings() bool {
	for expr, demand := range c.querySelections {
		call, ok := expr.(*ast.CallExpr)
		if !ok || !demand.client {
			continue
		}
		if _, load := directLoadModel(call); load {
			return true
		}
		if id, ok := call.Func.(*ast.Ident); ok && c.selectionFunctions[id.Name] {
			return true
		}
	}
	return false
}

// Local helpers and load batches consume one selection for both storage and
// computed fields. Defer the caller's aggregates, but keep the relationship
// keys for the final resolver and merge the business selection unchanged.
func (c *compiler) readSelection(expr *ast.CallExpr, demand *loadDemand, projection loadProjection) string {
	return c.readBatchSelection(expr, demand, projection, "")
}

func (c *compiler) readBatchSelection(expr *ast.CallExpr, demand *loadDemand, projection loadProjection, storage string) string {
	client := c.queryClient(expr)
	plan := c.responseAggregates
	if plan == nil || !projection.client || client != "req.Select" {
		return batchProjectionSelection(projection, client, storage)
	}
	var nested []responseAggregate
	key := demand.model
	if modelHasComputedAggregates(c.models[key]) {
		if !c.deferQueryResponseAggregates(expr, key, demand.clientProjection()) {
			return batchProjectionSelection(projection, client, storage)
		}
	} else {
		id, ok := expr.Func.(*ast.Ident)
		if !ok || len(plan.helpers[c.functions[id.Name]]) == 0 {
			return batchProjectionSelection(projection, client, storage)
		}
		nested = plan.helpers[c.functions[id.Name]]
		key = "fn." + id.Name
	}
	name := plan.reads[key]
	if name == "" {
		if plan.reads == nil {
			plan.reads = make(map[string]string)
		}
		name = fmt.Sprintf("_aggregateRead%d", len(plan.reads))
		plan.reads[key] = name
		fmt.Fprintf(plan.bindings, "\t%s := selection.ReadProjection", name)
		c.writeAggregateReadPlan(plan.bindings, demand.model, nested)
		plan.bindings.WriteByte('\n')
	}
	selected := name + ".Select(" + compiledClientSelection(projection, client) + ")"
	selected = selectStoredBatchProjection(storage, selected)
	return mergeReadSelection(projection, selected)
}

func (c *compiler) writeAggregateReadPlan(b *strings.Builder, name string, nested []responseAggregate) {
	if model := c.models[name]; model != nil {
		c.writeModelReadProjection(b, model, false)
		return
	}
	b.WriteString("{Stored: []*selection.Field{")
	c.writeAggregateContainerFields(b, name)
	b.WriteString("}, Children: map[string]selection.ReadProjection{")
	slices.SortFunc(nested, func(a, b responseAggregate) int { return slices.Compare(a.path, b.path) })
	for len(nested) > 0 {
		part := nested[0].path[0]
		child := nested[0].fields[0].typ.Name
		fmt.Fprintf(b, "%q:", part)
		var next []responseAggregate
		for len(nested) > 0 && nested[0].path[0] == part {
			item := nested[0]
			if len(item.path) > 1 {
				next = append(next, responseAggregate{path: item.path[1:], fields: item.fields[1:]})
			}
			nested = nested[1:]
		}
		c.writeAggregateReadPlan(b, child, next)
		b.WriteByte(',')
	}
	b.WriteString("}}")
}

// Project stored columns without making the loader compute a response or
// follow requested relations on intermediate rows.
func (c *compiler) writeModelReadProjection(b *strings.Builder, model *ast.ModelDecl, relationKeys bool) {
	b.WriteString("{Stored: []*selection.Field{")
	keys := make(map[string]string)
	c.generator.collectProjectionKeys(keys, model, c.enums)
	required := make(map[string]bool)
	for _, f := range model.Fields {
		if f.Computed != nil {
			required[keys[f.Name]] = true
		}
	}
	for _, f := range model.Fields {
		private := hasDirective(f.Directives, "hidden") || hasDirective(f.Directives, "internal")
		if f.Computed == nil && !isRelationField(f, c.enums) && (!private || required[f.Name]) {
			fmt.Fprintf(b, "{Name:%q},", f.Name)
		}
	}
	b.WriteString("}, Keys: map[string]*selection.Field{")
	for _, f := range model.Fields {
		if f.Computed != nil || relationKeys && keys[f.Name] != "" {
			fmt.Fprintf(b, "%q:{Name:%q},", f.Name, keys[f.Name])
		}
	}
	b.WriteString("}}")
}

func (c *compiler) writeAggregateContainerFields(b *strings.Builder, name string) {
	var fields []*ast.FieldDecl
	if decl := c.generator.typeDeclarations[name]; decl != nil {
		fields = decl.Fields
	} else {
		owner, variant, payload := strings.Cut(name, ".")
		for _, v := range c.generator.sealedDeclaration(owner).Variants {
			if !payload {
				fmt.Fprintf(b, "{Name:%q},", v.Name)
			} else if v.Name == variant {
				for _, field := range v.Fields {
					fmt.Fprintf(b, "{Name:%q},", field.Name)
				}
			}
		}
	}
	for _, f := range fields {
		if !hasDirective(f.Directives, "hidden") && !hasDirective(f.Directives, "internal") {
			fmt.Fprintf(b, "{Name:%q},", f.Name)
		}
	}
}
