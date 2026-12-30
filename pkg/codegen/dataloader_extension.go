package codegen

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
	"github.com/light-speak/luxo/pkg/semantic"
)

// An extension can both project an owner's relation and add a local one.
// Keep the local subtree for the resolver, and ask the owner only for its key.
type extensionLoadPlan map[string]*extensionLoad

type extensionLoad struct {
	primary string
	local   []extensionLoadField
	nested  []*ast.FieldDecl
}

type extensionLoadField struct {
	field    *ast.FieldDecl
	endpoint resolveEndpoint
}

func (g *GeneratorContext) planExtensionLoads(result *semantic.Result) extensionLoadPlan {
	if g.events == nil {
		return nil
	}
	var plan extensionLoadPlan
	for _, file := range result.Files {
		for _, ext := range file.Extends {
			if g.modelDeclarations[ext.Name] != nil {
				continue
			}
			for _, field := range ext.Fields {
				if field.Type == nil || g.ownerModelHasField(ext.Name, field.Name) {
					continue
				}
				target := g.modelDeclarations[field.Type.Name]
				if target == nil {
					continue
				}
				if plan == nil {
					plan = make(extensionLoadPlan)
				}
				if plan[ext.Name] == nil {
					plan[ext.Name] = &extensionLoad{primary: g.externalModelIDFieldName(ext.Name)}
				}
				ep := g.resolveEndpoint(ext.Name, field, target)
				plan[ext.Name].local = append(plan[ext.Name].local, extensionLoadField{field: field, endpoint: ep})
			}
		}
	}
	if plan != nil {
		plan.includeParents(result.Files, g)
	}
	return plan
}

// Traverse the reverse graph once, including cycles and aliases reached
// through more than one relation. A nested selection still bounds each walk.
func (plan extensionLoadPlan) includeParents(files []*ast.File, g *GeneratorContext) {
	type edge struct {
		parent string
		field  *ast.FieldDecl
	}
	parents := make(map[string][]edge)
	for _, file := range files {
		for _, ext := range file.Extends {
			if g.modelDeclarations[ext.Name] != nil {
				continue
			}
			for _, field := range ext.Fields {
				if field.Type != nil && g.ownerModelHasField(ext.Name, field.Name) {
					target := field.Type.Name
					parents[target] = append(parents[target], edge{ext.Name, field})
				}
			}
		}
	}
	queue := slices.Sorted(maps.Keys(plan))
	for i := 0; i < len(queue); i++ {
		for _, e := range parents[queue[i]] {
			if plan[e.parent] == nil {
				plan[e.parent] = new(extensionLoad)
				queue = append(queue, e.parent)
			}
			plan[e.parent].nested = append(plan[e.parent].nested, e.field)
		}
	}
}

func (plan extensionLoadPlan) startConstructor(b *strings.Builder) {
	if len(plan) == 0 {
		b.WriteString("\tloaders := NewLoaders(cfg,\n")
		return
	}
	b.WriteString("\tloaders := newExtensionLoaders(app, cfg,\n")
}

// Keep the public constructor for custom loaders unchanged. Only generated
// database and RPC loaders need the projection adapter.
func (plan extensionLoadPlan) write(b *strings.Builder, params []string, entries []loaderEntry, inputs dataLoaderInputs) {
	if len(plan) == 0 {
		return
	}
	b.WriteString(extensionBatchAdapter)
	var links strings.Builder
	for _, model := range slices.Sorted(maps.Keys(plan)) {
		plan[model].writeProjection(b, &links, model)
		plan[model].writeResolver(b, model)
	}
	if links.Len() != 0 {
		fmt.Fprintf(b, "\nfunc init() {\n%s}\n", links.String())
	}
	fmt.Fprintf(b, "\nfunc newExtensionLoaders(app *App, cfg dataloader.Config,\n%s,\n) Loaders {\n", strings.Join(params, ",\n"))
	plan.writeLoaders(b, entries, inputs)
}

func (plan extensionLoadPlan) writeLoaders(b *strings.Builder, entries []loaderEntry, inputs dataLoaderInputs) {
	b.WriteString("\treturn Loaders{\n")
	for _, entry := range entries {
		plan.writeLoader(b, entry.rel.TargetName, entry.fieldName, entry.rel.IsList)
	}
	for _, model := range inputs.pkModels {
		plan.writeLoader(b, model, "Extend"+model, false)
	}
	for _, call := range inputs.loadCalls {
		plan.writeLoader(b, call.modelName, loaderNameFromLoadCall(call), true)
	}
	b.WriteString("\t}\n}\n\n")
}

func (plan extensionLoadPlan) writeLoader(b *strings.Builder, model, slot string, list bool) {
	parameter := str.LowerFirst(slot)
	if plan[model] == nil {
		fmt.Fprintf(b, "\t\t%s: dataloader.New(%sFn, cfg),\n", slot, parameter)
		return
	}
	collect := "appendExtensionRow"
	if list {
		collect = "appendExtensionRows"
	}
	fmt.Fprintf(b, "\t\t%s: dataloader.NewBySelection(bindExtensionBatch(app, %sFn, ownerFields%s, %s[%s], resolveExtended%s), cfg),\n", slot, parameter, model, collect, model, model)
}

func (p *extensionLoad) writeProjection(b, links *strings.Builder, model string) {
	fmt.Fprintf(b, "\nvar ownerFields%s = selection.ReadProjection{\n", model)
	if len(p.local) > 0 {
		b.WriteString("\tKeys: map[string]*selection.Field{\n")
		for _, field := range p.local {
			fmt.Fprintf(b, "\t\t%q: {Name:%q},\n", field.field.Name, p.primary)
		}
		b.WriteString("\t},\n")
	}
	if len(p.nested) > 0 {
		fmt.Fprintf(b, "\tChildren: make(map[string]selection.ReadProjection, %d),\n", len(p.nested))
		for _, field := range p.nested {
			fmt.Fprintf(links, "\townerFields%s.Children[%q] = ownerFields%s\n", model, field.Name, field.Type.Name)
		}
	}
	b.WriteString("}\n")
}

func (p *extensionLoad) writeResolver(b *strings.Builder, model string) {
	fmt.Fprintf(b, "\nfunc resolveExtended%s(ctx context.Context, app *App, rows []*%s, fields []*selection.Field, depth int) error {\n", model, model)
	b.WriteString("\tif len(rows)==0 {return nil}\n\tfor _,field:=range fields {\n\t\tswitch field.Name {\n")
	for _, local := range p.local {
		local.write(b, str.Capitalize(p.primary))
	}
	for _, child := range p.nested {
		writeNestedExtension(b, child)
	}
	b.WriteString("\t\t}\n\t}\n\treturn nil\n}\n")
}

func (local extensionLoadField) write(b *strings.Builder, primary string) {
	f, ep := local.field, local.endpoint
	name := ep.modelName + "By" + str.Capitalize(ep.fkField)
	fmt.Fprintf(b, "\t\tcase %q:\n", f.Name)
	b.WriteString("\t\t\tif depth <= 0 {return errors.RelationDepthExceeded}\n")
	fmt.Fprintf(b, "\t\t\tkeys:=make([]%s,len(rows))\n\t\t\tfor i,row:=range rows {keys[i]=row.%s}\n", ep.keyGoType, primary)
	fmt.Fprintf(b, "\t\t\titems,err:=readResolve%s(ctx,app,keys,field.Children,depth-1)\n", name)
	b.WriteString("\t\t\tif err!=nil{return err}\n")
	fmt.Fprintf(b, "\t\t\tgroups:=groupResolved%s(items,len(keys))\n", name)
	fmt.Fprintf(b, "\t\t\tfor _,row:=range rows {\n\t\t\t\tvalues:=groups[row.%s]\n", primary)
	field := str.Capitalize(f.Name)
	if f.Type.IsList {
		fmt.Fprintf(b, "\t\t\t\trow.%s=values\n", field)
	} else {
		b.WriteString("\t\t\t\tif len(values)>1 {return fmt.Errorf(\"resolver: multiple rows for single relation\")}\n")
		if !f.Type.Nullable {
			b.WriteString("\t\t\t\tif len(values)==0 {return fmt.Errorf(\"resolver: required relation missing\")}\n")
		}
		fmt.Fprintf(b, "\t\t\t\tif len(values)==1 {row.%s=values[0]}\n", field)
	}
	b.WriteString("\t\t\t}\n")
}

func writeNestedExtension(b *strings.Builder, field *ast.FieldDecl) {
	name, target := str.Capitalize(field.Name), field.Type.Name
	fmt.Fprintf(b, "\t\tcase %q:\n", field.Name)
	fmt.Fprintf(b, "\t\t\tif len(field.Children)==0 {continue}\n\t\t\tif _,changed:=ownerFields%s.SelectWithChanges(field.Children); !changed {continue}\n", target)
	b.WriteString("\t\t\tif depth<=0{return errors.RelationDepthExceeded}\n")
	collect := "appendExtensionRow"
	if field.Type.IsList {
		collect = "appendExtensionRows"
	}
	fmt.Fprintf(b, "\t\t\tvar children []*%s\n\t\t\tfor _,row:=range rows {children=%s(children,row.%s)}\n", target, collect, name)
	fmt.Fprintf(b, "\t\t\tif err:=resolveExtended%s(ctx,app,children,field.Children,depth-1);err!=nil{return err}\n", target)
}

const extensionBatchAdapter = `
func appendExtensionRow[T any](rows []*T, row *T) []*T {
	if row == nil {return rows}
	return append(rows,row)
}

func appendExtensionRows[T any](rows []*T, items []*T) []*T {
	for _,row:=range items {rows=appendExtensionRow(rows,row)}
	return rows
}

// Resolve only once for all parents in the batch, with the transaction-bound App.
func bindExtensionBatch[K comparable,V,T any](app *App, load dataloader.BatchFn[K,V], owner selection.ReadProjection,
	collect func([]*T,V) []*T, resolve func(context.Context,*App,[]*T,[]*selection.Field,int) error) dataloader.BatchFn[K,V] {
	return func(ctx context.Context,keys []K,selected []*selection.Field)(map[K]V,error) {
		if len(selected)==0 {return load(ctx,keys,selected)}
		fields,changed:=owner.SelectWithChanges(selected)
		result,err:=load(ctx,keys,fields)
		if err!=nil || !changed || len(result)==0 {return result,err}
		rows:=make([]*T,0,len(result))
		for _,key:=range keys {rows=collect(rows,result[key])}
		if err:=resolve(ctx,app,rows,selected,MaxRelationDepth);err!=nil{return nil,err}
		return result,nil
	}
}
`
