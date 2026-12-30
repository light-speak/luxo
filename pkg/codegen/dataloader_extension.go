package codegen

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
	"github.com/light-speak/luxo/pkg/semantic"
)

// An extension can both project an owner's relation and add a local one.
// Keep the local subtree for the resolver, and ask the owner only for its key.
type extensionLoadPlan map[string]*extensionLoad

// Local resolvers need a projection adapter. Owner-resolved relations need
// selection grouping only on slots that actually invoke the owner.
type loaderProjectionPlan struct {
	local          extensionLoadPlan
	isolated       map[string]bool
	prefix         string
	embeddedSuffix string
}

type extensionLoad struct {
	primary string
	local   []extensionLoadField
	nested  []*ast.FieldDecl
}

type extensionLoadField struct {
	field    *ast.FieldDecl
	endpoint resolveEndpoint
}

func (g *GeneratorContext) planExtensionLoads(result *semantic.Result, inputs dataLoaderInputs) loaderProjectionPlan {
	if g.events == nil {
		return loaderProjectionPlan{}
	}
	var plan extensionLoadPlan
	var risks []string
	for _, file := range result.Files {
		for _, ext := range file.Extends {
			if g.modelDeclarations[ext.Name] != nil {
				continue
			}
			owner := g.events.embeddedModels[ext.Name].owner
			for _, field := range ext.Fields {
				if field.Type == nil {
					continue
				}
				if g.ownerModelHasField(ext.Name, field.Name) {
					if owner != nil && g.events.ModelModule[field.Type.Name] != "" && !g.primaryKeyProjection(owner, field) {
						risks = append(risks, ext.Name)
						owner = nil // One ambiguous field is enough for this declaration.
					}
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
	if plan == nil && len(risks) == 0 {
		return loaderProjectionPlan{}
	}
	isolate := plan.includeParents(result.Files, g, risks)
	return loaderProjectionPlan{local: plan, isolated: g.isolatedLoaderSlots(isolate, inputs)}
}

// Walk the same reverse graph for both kinds of projection. Local adapters
// already isolate selections, including all paths to them through cycles.
func (plan extensionLoadPlan) includeParents(files []*ast.File, g *GeneratorContext, risks []string) map[string]bool {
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
	var isolated map[string]bool
	for i := 0; i < len(risks); i++ {
		model := risks[i]
		if plan[model] != nil || isolated[model] {
			continue
		}
		if isolated == nil {
			isolated = make(map[string]bool)
		}
		isolated[model] = true
		for _, e := range parents[model] {
			risks = append(risks, e.parent)
		}
	}
	return isolated
}

func (g *GeneratorContext) primaryKeyProjection(source *ast.ModelDecl, field *ast.FieldDecl) bool {
	owner := g.events.ModelModule[source.Name]
	// The actual relation key belongs to the originating declaration.
	target := field.Type.Name
	if owner != g.events.ModelModule[target] {
		return false
	}
	original := modelField(source, field.Name)
	if original == nil || original.Type == nil || !original.Type.Nullable || original.Type.IsList ||
		original.Computed != nil || hasDirective(original.Directives, "via") {
		return false
	}
	primary := g.externalModelIDFieldName(target)
	if by := findDirective(original.Directives, "by"); by != nil {
		_, remote := by.ByFields()
		return remote != nil && remote.Name == primary
	}
	_, remote, _ := inferred.ImplicitRelationKeys(source, original, primary)
	return remote == primary
}

func (g *GeneratorContext) isolatedLoaderSlots(models map[string]bool, inputs dataLoaderInputs) map[string]bool {
	if len(models) == 0 {
		return nil
	}
	slots := make(map[string]bool, len(models))
	for _, source := range inputs.relations {
		for _, relation := range source.relations {
			if models[relation.TargetName] && g.isRemoteBelongsToRelation(source.modelName, relation) {
				slots[loaderFieldName(source.modelName, relation)] = true
			}
		}
	}
	for _, model := range inputs.remotePKModels {
		if models[model] {
			slots["Extend"+model] = true
		}
	}
	for _, call := range inputs.loadCalls {
		if models[call.modelName] && g.isRemoteLoadCall(call) {
			slots[loaderNameFromLoadCall(call)] = true
		}
	}
	return slots
}

// Keep the helpers in one namespace so an escaped name can never collide
// with another model's helper. Include the local adapter's import alias.
func (plan *loaderProjectionPlan) avoidPrivateNameConflicts(symbols *bindingSymbolPlan) {
	for symbols != nil && plan.privateNameConflict(symbols) {
		plan.prefix += "_"
	}
}

func (plan loaderProjectionPlan) privateNameConflict(symbols *bindingSymbolPlan) bool {
	if len(plan.local) > 0 && symbols.contains(plan.prefix+"errors") {
		return true
	}
	for _, name := range [...]string{
		"bindEmbeddedBatch", "newExtensionLoaders", "newOwnerLoader",
		"bindExtensionBatch", "appendExtensionRow", "appendExtensionRows",
	} {
		if symbols.contains(plan.prefix + name) {
			return true
		}
	}
	for model := range plan.local {
		if symbols.contains(plan.prefix+"ownerFields"+model) || symbols.contains(plan.prefix+"resolveExtended"+model) {
			return true
		}
	}
	return false
}

func (plan loaderProjectionPlan) plain() bool {
	return len(plan.local) == 0 && len(plan.isolated) == 0
}

func (plan loaderProjectionPlan) startConstructor(b *strings.Builder, remote bool) {
	if plan.plain() {
		b.WriteString("\tloaders := NewLoaders(cfg,\n")
		return
	}
	fmt.Fprintf(b, "\tloaders := %snewExtensionLoaders(app, cfg,\n", plan.prefix)
	if len(plan.isolated) > 0 {
		if remote {
			fmt.Fprintf(b, "\t\tEmbeddedLoaderBindings%s{}, true,\n", plan.embeddedSuffix)
		} else {
			b.WriteString("\t\tbindings, false,\n")
		}
	}
}

// Keep the public constructor for custom loaders unchanged. The generated
// constructor sets the batch policy once, before any queries are executed.
func (plan loaderProjectionPlan) write(b *strings.Builder, params []string, entries []loaderEntry, inputs dataLoaderInputs) {
	if plan.plain() {
		return
	}
	if len(plan.local) > 0 {
		plan.local.writeAdapters(b, plan.prefix)
	}
	if len(plan.isolated) > 0 {
		fmt.Fprintf(b, ownerSelectionLoader, plan.prefix)
	}
	fmt.Fprintf(b, "\nfunc %snewExtensionLoaders(app *App, cfg dataloader.Config,", plan.prefix)
	if len(plan.isolated) > 0 {
		fmt.Fprintf(b, " bindings EmbeddedLoaderBindings%s, remote bool,", plan.embeddedSuffix)
	}
	fmt.Fprintf(b, "\n%s,\n) Loaders {\n", strings.Join(params, ",\n"))
	plan.writeLoaders(b, entries, inputs)
}

const ownerSelectionLoader = `
func %snewOwnerLoader[K comparable, V any](load dataloader.BatchFn[K,V], cfg dataloader.Config, resolve bool) *dataloader.Loader[K,V] {
	if resolve {
		return dataloader.NewBySelection(load, cfg)
	}
	return dataloader.New(load, cfg)
}
`

func (plan extensionLoadPlan) writeAdapters(b *strings.Builder, prefix string) {
	fmt.Fprintf(b, extensionBatchAdapter, prefix)
	var links strings.Builder
	for _, model := range slices.Sorted(maps.Keys(plan)) {
		plan[model].writeProjection(b, &links, model, prefix)
		plan[model].writeResolver(b, model, prefix)
	}
	if links.Len() != 0 {
		fmt.Fprintf(b, "\nfunc init() {\n%s}\n", links.String())
	}
}

func (plan loaderProjectionPlan) writeLoaders(b *strings.Builder, entries []loaderEntry, inputs dataLoaderInputs) {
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

func (plan loaderProjectionPlan) writeLoader(b *strings.Builder, model, slot string, list bool) {
	parameter := str.LowerFirst(slot)
	if plan.local[model] == nil {
		if plan.isolated[slot] {
			// RPC always resolves at the owner. A missing embedded binding
			// instead reads raw rows locally and can merge different selections.
			fmt.Fprintf(b, "\t\t%s: %snewOwnerLoader(%sFn, cfg, remote || bindings.%s != nil),\n", slot, plan.prefix, parameter, embeddedBindingFieldName(slot))
		} else {
			fmt.Fprintf(b, "\t\t%s: dataloader.New(%sFn, cfg),\n", slot, parameter)
		}
		return
	}
	collect := "appendExtensionRow"
	if list {
		collect = "appendExtensionRows"
	}
	fmt.Fprintf(b, "\t\t%s: dataloader.NewBySelection(%sbindExtensionBatch(app, %sFn, "+
		"%sownerFields%s, %s%s[%s], %sresolveExtended%s), cfg),\n",
		slot, plan.prefix, parameter, plan.prefix, model, plan.prefix, collect, model, plan.prefix, model)
}

func (p *extensionLoad) writeProjection(b, links *strings.Builder, model, prefix string) {
	fmt.Fprintf(b, "\nvar %sownerFields%s = selection.ReadProjection{\n", prefix, model)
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
			fmt.Fprintf(links, "\t%sownerFields%s.Children[%q] = %sownerFields%s\n", prefix, model, field.Name, prefix, field.Type.Name)
		}
	}
	b.WriteString("}\n")
}

func (p *extensionLoad) writeResolver(b *strings.Builder, model, prefix string) {
	fmt.Fprintf(b, "\nfunc %sresolveExtended%s(ctx context.Context, app *App, rows []*%s, fields []*selection.Field, depth int) error {\n", prefix, model, model)
	b.WriteString("\tif len(rows)==0 {return nil}\n\tfor _,field:=range fields {\n\t\tswitch field.Name {\n")
	for _, local := range p.local {
		local.write(b, str.Capitalize(p.primary), prefix)
	}
	for _, child := range p.nested {
		writeNestedExtension(b, child, prefix)
	}
	b.WriteString("\t\t}\n\t}\n\treturn nil\n}\n")
}

func (local extensionLoadField) write(b *strings.Builder, primary, prefix string) {
	f, ep := local.field, local.endpoint
	name := ep.modelName + "By" + str.Capitalize(ep.fkField)
	fmt.Fprintf(b, "\t\tcase %q:\n", f.Name)
	fmt.Fprintf(b, "\t\t\tif depth <= 0 {return %serrors.RelationDepthExceeded}\n", prefix)
	fmt.Fprintf(b, "\t\t\tkeys:=make([]%s,len(rows))\n\t\t\tfor i,row:=range rows {keys[i]=row.%s}\n", ep.keyGoType, primary)
	fmt.Fprintf(b, "\t\t\titems,err:=%sreadResolve%s(ctx,app,keys,field.Children,depth-1)\n", ep.prefix, name)
	b.WriteString("\t\t\tif err!=nil{return err}\n")
	fmt.Fprintf(b, "\t\t\tgroups:=%sgroupResolved%s(items,len(keys))\n", ep.prefix, name)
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

func writeNestedExtension(b *strings.Builder, field *ast.FieldDecl, prefix string) {
	name, target := str.Capitalize(field.Name), field.Type.Name
	fmt.Fprintf(b, "\t\tcase %q:\n", field.Name)
	fmt.Fprintf(b, "\t\t\tif len(field.Children)==0 {continue}\n\t\t\tif _,changed:=%sownerFields%s.SelectWithChanges(field.Children); !changed {continue}\n", prefix, target)
	fmt.Fprintf(b, "\t\t\tif depth<=0{return %serrors.RelationDepthExceeded}\n", prefix)
	collect := "appendExtensionRow"
	if field.Type.IsList {
		collect = "appendExtensionRows"
	}
	fmt.Fprintf(b, "\t\t\tvar children []*%s\n\t\t\tfor _,row:=range rows {children=%s%s(children,row.%s)}\n", target, prefix, collect, name)
	fmt.Fprintf(b, "\t\t\tif err:=%sresolveExtended%s(ctx,app,children,field.Children,depth-1);err!=nil{return err}\n", prefix, target)
}

const extensionBatchAdapter = `
func %[1]sappendExtensionRow[T any](rows []*T, row *T) []*T {
	if row == nil {return rows}
	return append(rows,row)
}

func %[1]sappendExtensionRows[T any](rows []*T, items []*T) []*T {
	for _,row:=range items {rows=%[1]sappendExtensionRow(rows,row)}
	return rows
}

// Resolve only once for all parents in the batch, with the transaction-bound App.
func %[1]sbindExtensionBatch[K comparable,V,T any](app *App, load dataloader.BatchFn[K,V], owner selection.ReadProjection,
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
