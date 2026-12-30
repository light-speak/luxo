package codegen

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
	"github.com/light-speak/luxo/pkg/semantic"
)

type embeddedLoadBinding struct {
	field, function, owner, model, key, primary string
	relations                                   []string
	call                                        loadCallInfo
}

type embeddedLoaderPlan struct {
	bindings    map[string][]embeddedLoadBinding
	models      map[string]map[string]*ast.ModelDecl
	owners      map[string]string
	projections map[string]embeddedProjection
	enums       map[string]bool
	uuid        bool
}

func planEmbeddedLoaders(result *semantic.Result, modules []moduleInfo) embeddedLoaderPlan {
	var plan embeddedLoaderPlan
	if !mayHaveEmbeddedRelationProjection(result.Files) {
		return plan
	}
	files := mergeModuleExtensions(inferred.ExpandedFiles(result.Files))
	project := *result
	project.Files = files
	g := (&GeneratorContext{events: BuildEventContext(files, "")}).withModelReferences(&project)
	if len(g.events.embeddedModels) == 0 {
		return plan
	}
	plan.enums = collectEnums(&project)
	plan.owners = g.events.ModelModule
	plan.projections = g.events.embeddedModels
	plan.models = make(map[string]map[string]*ast.ModelDecl)
	moduleFiles := make(map[string][]*ast.File)
	for _, file := range files {
		module := moduleNameFromFile(file.Name)
		moduleFiles[module] = append(moduleFiles[module], file)
		views := plan.models[module]
		if views == nil {
			views = make(map[string]*ast.ModelDecl)
			plan.models[module] = views
		}
		for _, model := range file.Models {
			views[model.Name] = model
		}
		for _, extension := range file.Extends {
			if g.remoteModelModule(extension.Name) != module {
				views[extension.Name] = g.extendStubModel(extension)
			}
		}
	}
	for _, module := range modules {
		if !module.hasExtend {
			continue
		}
		view := *result
		view.Files = moduleFiles[module.name]
		plan.collect(g, module.name, g.collectDataLoaderInputs(&view, plan.enums, nil))
	}
	return plan
}

func mayHaveEmbeddedRelationProjection(files []*ast.File) bool {
	for _, file := range files {
		for _, extension := range file.Extends {
			for _, field := range extension.Fields {
				if field.Type != nil && !semantic.IsBuiltinTypeName(field.Type.Name) {
					return true
				}
			}
		}
	}
	return false
}

func (p *embeddedLoaderPlan) collect(g *GeneratorContext, module string, inputs dataLoaderInputs) {
	for _, entry := range deduplicateLoaders(inputs.relations) {
		model := entry.rel.TargetName
		owner := g.remoteModelModule(model)
		if entry.rel.Type == BelongsTo && entry.rel.RemoteKey == g.externalModelIDFieldName(model) {
			p.add(g, module, embeddedLoadBinding{field: entry.fieldName, function: entry.typeName, owner: owner, model: model, key: entry.rel.KeyGoType})
		}
	}
	for _, model := range inputs.remotePKModels {
		p.add(g, module, embeddedLoadBinding{field: "Extend" + model, function: "Extend" + model + "ByIdLoader", owner: g.remoteModelModule(model), model: model, key: g.externalModelIDGoType(model)})
	}
	for _, call := range inputs.loadCalls {
		field := loaderNameFromLoadCall(call)
		key := call.argTypes[0]
		if len(call.argNames) > 1 {
			key = module + "_luxo." + field + "Key"
		}
		p.add(g, module, embeddedLoadBinding{field: field, function: field + "Loader", owner: g.remoteModelModule(call.modelName), model: call.modelName, key: key, call: call})
	}
}

func (p *embeddedLoaderPlan) add(g *GeneratorContext, module string, binding embeddedLoadBinding) {
	if binding.owner == module || !g.events.embeddedModels[binding.model].ownsRelations {
		return
	}
	binding.relations = p.projectedRelations(g.events.ModelFields[binding.model], module, binding.model)
	if len(binding.relations) == 0 {
		return
	}
	binding.primary = g.externalModelIDFieldName(binding.model)
	if p.bindings == nil {
		p.bindings = make(map[string][]embeddedLoadBinding)
	}
	p.bindings[module] = append(p.bindings[module], binding)
	p.uuid = p.uuid || binding.key == "uuid.UUID"
	for _, arg := range binding.call.argTypes {
		p.uuid = p.uuid || arg == "uuid.UUID"
	}
}

func (p embeddedLoaderPlan) projectedRelations(owned map[string]bool, module, model string) []string {
	target := p.models[module][model]
	if target == nil {
		return nil
	}
	var relations []string
	for _, field := range target.Fields {
		if field.Type != nil && p.models[module][field.Type.Name] != nil && owned[field.Name] {
			relations = append(relations, field.Name)
		}
	}
	return relations
}

func (p embeddedLoaderPlan) writeImports(b *bytes.Buffer) {
	if len(p.bindings) != 0 {
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/selection\"\n")
	}
	if p.uuid {
		b.WriteString("\t\"github.com/google/uuid\"\n")
	}
}

func (p embeddedLoaderPlan) writeWiring(b *bytes.Buffer, modules []moduleInfo) {
	if len(p.bindings) != 0 {
		b.WriteString("\t\tentrypoint.ExitOnError(\"fatal: embedded loaders:\", bindEmbeddedLoaders(dlCfg")
		for _, module := range modules {
			if module.hasLoaders {
				fmt.Fprintf(b, ", %sApp", module.name)
			}
		}
		b.WriteString("))\n")
		return
	}
	for _, module := range modules {
		if module.hasLoaders {
			writeDefaultLoaderWiring(b, module.name, "\t\t")
		}
	}
}

func writeDefaultLoaderWiring(b *bytes.Buffer, module, indent string) {
	fmt.Fprintf(b, "%s%sApp.SetLoaders(%s_luxo.NewDefaultLoaders(%sApp, dlCfg))\n", indent, module, module, module)
}

func (p embeddedLoaderPlan) writeBindings(b *bytes.Buffer, modules []moduleInfo) {
	if len(p.bindings) == 0 {
		return
	}
	b.WriteString("\nfunc bindEmbeddedLoaders(dlCfg dataloader.Config")
	for _, module := range modules {
		if module.hasLoaders {
			fmt.Fprintf(b, ", %sApp *%s_luxo.App", module.name, module.name)
		}
	}
	b.WriteString(") error {\n")
	copies := embeddedModelCopies{names: make(map[embeddedModelCopy]string)}
	for _, module := range modules {
		if module.hasLoaders {
			p.writeModuleBindings(b, module.name, &copies)
		}
	}
	b.WriteString("\treturn nil\n}\n")
	for index := 0; index < len(copies.pending); index++ {
		p.writeModelCopy(b, &copies, copies.pending[index])
	}
}

func (p embeddedLoaderPlan) writeModuleBindings(b *bytes.Buffer, module string, copies *embeddedModelCopies) {
	bindings := p.bindings[module]
	if len(bindings) == 0 {
		writeDefaultLoaderWiring(b, module, "\t")
		return
	}
	p.writeOutputBindings(b, module)
	fmt.Fprintf(b, "\t%sApp.SetLoaders(%s_luxo.NewEmbeddedLoaders(%sApp, dlCfg, %s_luxo.EmbeddedLoaderBindings{\n", module, module, module, module)
	for _, binding := range bindings {
		copyName := copies.name(embeddedModelCopy{source: binding.owner, target: module, model: binding.model})
		binding.write(b, module, copyName)
	}
	b.WriteString("\t}))\n")
}

func (p embeddedLoaderPlan) writeOutputBindings(b *bytes.Buffer, module string) {
	var callbacks bytes.Buffer
	for _, name := range slices.Sorted(maps.Keys(p.models[module])) {
		owner := p.owners[name]
		model := p.models[owner][name]
		fields := p.projections[name].outputFields
		if owner == module || model == nil || len(fields) == 0 {
			continue
		}
		receiver := "(*" + owner + "_luxo." + name + ")(nil)"
		for _, field := range p.models[module][name].Fields {
			policy := projectedOutputPolicy(name, field, fields[field.Name], p.enums)
			if policy.visibility {
				fmt.Fprintf(&callbacks, "\t\tVisible%s: %s.%s,\n", policy.name, receiver, embeddedPolicyMethod(model, field.Name, "Visible"))
			}
			if policy.value {
				method := receiver + "." + embeddedPolicyMethod(model, field.Name, "Value")
				fmt.Fprintf(&callbacks, "\t\tValue%s: ", policy.name)
				p.writeOutputValueBinding(&callbacks, method, owner, module, field.Type)
				callbacks.WriteString(",\n")
			}
		}
	}
	if callbacks.Len() != 0 {
		fmt.Fprintf(b, "\tif err := %s_luxo.BindEmbeddedOutputPolicies(%s_luxo.EmbeddedOutputPolicies{\n", module, module)
		b.Write(callbacks.Bytes())
		b.WriteString("\t}); err != nil { return err }\n")
	}
}

func (p embeddedLoaderPlan) writeOutputValueBinding(b *bytes.Buffer, method, owner, module string, field *ast.TypeRef) {
	if !p.enums[field.Name] {
		b.WriteString(method)
		return
	}
	targetType := module + "_luxo." + field.Name
	ownerType := owner + "_luxo." + field.Name
	switch {
	case field.IsList:
		fmt.Fprintf(b, "func(raw []%s) ([]%s, error) {\n", targetType, targetType)
		fmt.Fprintf(b, "\t\t\tvar input []%s; if raw != nil { input = make([]%s, len(raw)); for i, value := range raw { input[i] = %s(value) } }\n", ownerType, ownerType, ownerType)
		fmt.Fprintf(b, "\t\t\tvalue, err := %s(input); if err != nil || value == nil { return nil, err }\n", method)
		fmt.Fprintf(b, "\t\t\tout := make([]%s, len(value)); for i, item := range value { out[i] = %s(item) }; return out, nil\n\t\t}", targetType, targetType)
	case field.Nullable:
		fmt.Fprintf(b, "func(raw *%s) (*%s, error) { value, err := %s((*%s)(raw)); return (*%s)(value), err }", targetType, targetType, method, ownerType, targetType)
	default:
		fmt.Fprintf(b, "func(raw %s) (%s, error) { value, err := %s(%s(raw)); return %s(value), err }", targetType, targetType, method, ownerType, targetType)
	}
}

func (load embeddedLoadBinding) write(b *bytes.Buffer, module, copyName string) {
	value := "*" + module + "_luxo." + load.model
	named := len(load.call.argNames) != 0
	if named {
		value = "[]" + value
	}
	fmt.Fprintf(b, "\t\t%s: func(app *%s_luxo.App, fallback %s_luxo.%s) %s_luxo.%s {\n", load.field, module, module, load.function, module, load.function)
	fmt.Fprintf(b, "\t\t\treturn func(ctx context.Context, keys []%s, selected []*selection.Field) (map[%s]%s, error) {\n", load.key, load.key, value)
	b.WriteString("\t\t\tif selected == nil || !selection.IncludesAny(selected")
	for _, relation := range load.relations {
		fmt.Fprintf(b, ", %q", relation)
	}
	b.WriteString(") { return fallback(ctx, keys, selected) }\n")
	fmt.Fprintf(b, "\t\t\towner, err := %sApp.BindEmbeddedLoadDB(app.DB)\n\t\t\tif err != nil { return nil, err }\n", load.owner)
	if named {
		load.writeNamedCall(b)
	} else {
		fmt.Fprintf(b, "\t\t\tselected = selection.EnsureField(selected, %q)\n", load.primary)
		fmt.Fprintf(b, "\t\t\trows, err := owner.ReadEmbeddedBatch%s(ctx, keys, selected)\n", load.model)
	}
	b.WriteString("\t\t\tif err != nil { return nil, err }\n")
	fmt.Fprintf(b, "\t\t\tout := make(map[%s]%s, len(keys))\n\t\t\tfor _, row := range rows {\n", load.key, value)
	fmt.Fprintf(b, "\t\t\t\tprojected, err := %s(row, selected)\n\t\t\t\tif err != nil { return nil, err }\n", copyName)
	if named {
		fmt.Fprintf(b, "\t\t\t\tkey := %s\n\t\t\t\tout[key] = append(out[key], projected)\n", load.resultKey())
	} else {
		fmt.Fprintf(b, "\t\t\t\tout[row.%s] = projected\n", str.Capitalize(load.primary))
	}
	b.WriteString("\t\t\t}\n\t\t\treturn out, nil\n\t\t\t}\n\t\t},\n")
}

func (load embeddedLoadBinding) writeNamedCall(b *bytes.Buffer) {
	call := load.call
	args := "keys"
	if len(call.argNames) > 1 {
		var list []string
		for i, attribute := range call.argNames {
			name := "arg" + strconv.Itoa(i)
			fmt.Fprintf(b, "\t\t\t%s := make([]%s, len(keys))\n\t\t\tfor i, key := range keys { %s[i] = key.%s }\n", name, call.argTypes[i], name, str.Capitalize(attribute))
			list = append(list, name)
		}
		args = strings.Join(list, ", ")
	}
	fmt.Fprintf(b, "\t\t\trows, err := owner.ReadEmbeddedNamed%s(ctx, selected, %s)\n", load.field, args)
}

func (load embeddedLoadBinding) resultKey() string {
	fields := load.call.argNames
	if len(fields) == 1 {
		return "row." + str.Capitalize(fields[0])
	}
	var values []string
	for _, field := range fields {
		name := str.Capitalize(field)
		values = append(values, name+": row."+name)
	}
	return load.key + "{" + strings.Join(values, ", ") + "}"
}

type embeddedModelCopy struct{ source, target, model string }

type embeddedModelCopies struct {
	names   map[embeddedModelCopy]string
	pending []embeddedModelCopy
}

func (c *embeddedModelCopies) name(model embeddedModelCopy) string {
	if name := c.names[model]; name != "" {
		return name
	}
	name := "copyEmbeddedModel" + strconv.Itoa(len(c.pending))
	c.names[model] = name
	c.pending = append(c.pending, model)
	return name
}

func (p embeddedLoaderPlan) writeModelCopy(b *bytes.Buffer, copies *embeddedModelCopies, model embeddedModelCopy) {
	source, target := p.models[model.source][model.model], p.models[model.target][model.model]
	fields := make(map[string]*ast.FieldDecl, len(source.Fields))
	for _, field := range source.Fields {
		fields[field.Name] = field
	}
	fmt.Fprintf(b, "\nfunc %s(row *%s_luxo.%s, selected []*selection.Field) (*%s_luxo.%s, error) {\n\tif row == nil { return nil, nil }\n\tout := &%s_luxo.%s{}\n", copies.name(model), model.source, model.model, model.target, model.model, model.target, model.model)
	for _, field := range target.Fields {
		original := fields[field.Name]
		if original == nil {
			message := fmt.Sprintf("embedded load: %s.%s is not declared by %s", model.model, field.Name, model.source)
			fmt.Fprintf(b, "\tif selected != nil && selection.IncludesAny(selected, %q) { return nil, fmt.Errorf(%q) }\n", field.Name, message)
			continue
		}
		if field.Type != nil && !hasDirective(original.Directives, "hidden") && !hasDirective(original.Directives, "internal") {
			p.writeCopiedField(b, copies, model, field)
		}
	}
	b.WriteString("\treturn out, nil\n}\n")
}

func (p embeddedLoaderPlan) writeCopiedField(b *bytes.Buffer, copies *embeddedModelCopies, model embeddedModelCopy, field *ast.FieldDecl) {
	name, typ := str.Capitalize(field.Name), field.Type
	source := "row." + name
	if p.models[model.source][typ.Name] != nil && p.models[model.target][typ.Name] != nil {
		nameOfCopy := copies.name(embeddedModelCopy{source: model.source, target: model.target, model: typ.Name})
		fmt.Fprintf(b, "\tif %s != nil {\n\t\tchildren := selection.At(selected, %q)\n", source, field.Name)
		if typ.IsList {
			fmt.Fprintf(b, "\t\tout.%s = make([]*%s_luxo.%s, len(%s))\n", name, model.target, typ.Name, source)
			fmt.Fprintf(b, "\t\tfor i, item := range %s {\n\t\t\tprojected, err := %s(item, children)\n\t\t\tif err != nil { return nil, err }\n\t\t\tout.%s[i] = projected\n\t\t}\n", source, nameOfCopy, name)
		} else {
			fmt.Fprintf(b, "\t\tprojected, err := %s(%s, children)\n\t\tif err != nil { return nil, err }\n\t\tout.%s = projected\n", nameOfCopy, source, name)
		}
		b.WriteString("\t}\n")
		return
	}
	if p.enums[typ.Name] {
		writeCopiedEnum(b, model.target+"_luxo."+typ.Name, name, typ, source)
		return
	}
	fmt.Fprintf(b, "\tout.%s = %s\n", name, source)
}

func writeCopiedEnum(b *bytes.Buffer, goType, name string, typ *ast.TypeRef, source string) {
	switch {
	case typ.IsList:
		fmt.Fprintf(b, "\tif %s != nil {\n\t\tout.%s = make([]%s, len(%s))\n\t\tfor i, item := range %s { out.%s[i] = %s(item) }\n\t}\n", source, name, goType, source, source, name, goType)
	case typ.Nullable:
		fmt.Fprintf(b, "\tif %s != nil { value := %s(*%s); out.%s = &value }\n", source, goType, source, name)
	default:
		fmt.Fprintf(b, "\tout.%s = %s(%s)\n", name, goType, source)
	}
}
