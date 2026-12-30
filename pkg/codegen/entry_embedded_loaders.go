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
	"github.com/light-speak/luxo/pkg/semantic"
)

type embeddedLoadBinding struct {
	field, function, owner, model, key, primary string
	relations                                   []string
	call                                        loadCallInfo
}

type embeddedLoaderPlan struct {
	bindings        map[string][]embeddedLoadBinding
	bindingSuffixes map[string]string
	models          map[string]map[string]*ast.ModelDecl
	owners          map[string]string
	projections     map[string]embeddedProjection
	enums           map[string]bool
	uuid            bool
}

func planEmbeddedLoaders(result *semantic.Result, modules []moduleInfo, modulePath string) (embeddedLoaderPlan, error) {
	var plan embeddedLoaderPlan
	if !mayHaveEmbeddedRelationProjection(result.Files) {
		return plan, nil
	}
	files := mergeModuleExtensions(inferred.ExpandedFiles(result.Files))
	project := *result
	project.Files = files
	events := BuildEventContext(files, "")
	if modulePath != "" {
		events.SharedEnumPackage = modulePath + "/internal/luxotypes"
	}
	g := (&GeneratorContext{events: events}).withModelReferences(&project)
	if len(g.events.embeddedModels) == 0 {
		return plan, nil
	}
	plan.enums = collectEnums(&project)
	plan.owners = g.events.ModelModule
	plan.projections = g.events.embeddedModels
	moduleFiles := make(map[string][]*ast.File)
	plan.models = g.embeddedModelViews(files, moduleFiles)
	for _, module := range modules {
		if !module.hasExtend {
			continue
		}
		view := *result
		view.Files = moduleFiles[module.name]
		plan.collect(g, module.name, g.collectDataLoaderInputs(&view, plan.enums, nil))
		if len(plan.bindings[module.name]) == 0 {
			continue
		}
		if err := plan.planModuleBindingSuffix(g, &view, module.name); err != nil {
			return embeddedLoaderPlan{}, err
		}
	}
	return plan, nil
}

func (g *GeneratorContext) embeddedModelViews(files []*ast.File, moduleFiles map[string][]*ast.File) map[string]map[string]*ast.ModelDecl {
	viewsByModule := make(map[string]map[string]*ast.ModelDecl)
	for _, file := range files {
		module := moduleNameFromFile(file.Name)
		if moduleFiles != nil {
			moduleFiles[module] = append(moduleFiles[module], file)
		}
		views := viewsByModule[module]
		if views == nil {
			views = make(map[string]*ast.ModelDecl)
			viewsByModule[module] = views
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
	return viewsByModule
}

func (p embeddedLoaderPlan) canCopyEmbeddedField(copy embeddedModelCopy, field *ast.FieldDecl) bool {
	if !embeddedCopyField(field) {
		return false
	}
	owner := p.owners[copy.model]
	if owner == "" || owner == copy.source {
		return true
	}
	original := modelField(p.models[owner][copy.model], field.Name)
	return original == nil || embeddedCopyField(original)
}

func (p embeddedLoaderPlan) copiesEmbeddedRelation(copy embeddedModelCopy, model string) bool {
	return p.models[copy.source][model] != nil && p.models[copy.target][model] != nil
}

func (p *embeddedLoaderPlan) planModuleBindingSuffix(g *GeneratorContext, view *semantic.Result, module string) error {
	// A module can emit aliases for shared value types and enums declared in
	// other modules. Use the same declaration view as package generation.
	compilation, err := semantic.CompilationView(view)
	if err != nil {
		return err
	}
	if suffix := g.embeddedBindingSuffix(g.withEnumDependencies(compilation), p.enums); suffix != "" {
		if p.bindingSuffixes == nil {
			p.bindingSuffixes = make(map[string]string)
		}
		p.bindingSuffixes[module] = suffix
	}
	return nil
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
			key = module + "_luxo." + namedLoadKeyType(field)
		}
		p.add(g, module, embeddedLoadBinding{field: field, function: field + "Loader", owner: g.remoteModelModule(call.modelName), model: call.modelName, key: key, call: call})
	}
}

func (p *embeddedLoaderPlan) add(g *GeneratorContext, module string, binding embeddedLoadBinding) {
	if binding.owner == module || g.events.embeddedModels[binding.model].owner == nil {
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
	suffix := p.bindingSuffixes[module]
	fmt.Fprintf(b, "\t%sApp.SetLoaders(%s_luxo.NewEmbeddedLoaders%s(%sApp, dlCfg, %s_luxo.EmbeddedLoaderBindings%s{\n", module, module, suffix, module, module, suffix)
	for _, binding := range bindings {
		copyName := copies.name(embeddedModelCopy{source: binding.owner, target: module, model: binding.model})
		binding.write(b, module, copyName, p)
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
		receiver := "(*" + p.qualifiedType(owner, name) + ")(nil)"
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
		suffix := p.bindingSuffixes[module]
		fmt.Fprintf(b, "\tif err := %s_luxo.%s%s(%s_luxo.%s%s{\n", module, embeddedPolicyBind, suffix, module, embeddedPolicyType, suffix)
		b.Write(callbacks.Bytes())
		b.WriteString("\t}); err != nil { return err }\n")
	}
}

func (p embeddedLoaderPlan) writeOutputValueBinding(b *bytes.Buffer, method, owner, module string, field *ast.TypeRef) {
	if !p.enums[field.Name] {
		b.WriteString(method)
		return
	}
	targetType := p.qualifiedType(module, field.Name)
	ownerType := p.qualifiedType(owner, field.Name)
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

func (p embeddedLoaderPlan) qualifiedType(module, name string) string {
	if public := p.projections[name].publicType; public != "" {
		name = public
	}
	return module + "_luxo." + name
}

func (load embeddedLoadBinding) write(b *bytes.Buffer, module, copyName string, p embeddedLoaderPlan) {
	model := p.models[load.owner][load.model]
	value := "*" + p.qualifiedType(module, load.model)
	named := len(load.call.argNames) != 0
	if named {
		value = "[]" + value
	}
	batch := module + "_luxo." + load.function
	if !normalizedGoNameIsExported(load.function) {
		batch = "dataloader.BatchFn[" + load.key + ", " + value + "]"
	}
	fmt.Fprintf(b, "\t\t%s: func(app *%s_luxo.App, fallback %s) %s {\n", embeddedBindingFieldName(load.field), module, batch, batch)
	fmt.Fprintf(b, "\t\t\treturn func(ctx context.Context, keys []%s, selected []*selection.Field) (map[%s]%s, error) {\n", load.key, load.key, value)
	b.WriteString("\t\t\tif selected == nil || !selection.IncludesAny(selected")
	for _, relation := range load.relations {
		fmt.Fprintf(b, ", %q", relation)
	}
	b.WriteString(") { return fallback(ctx, keys, selected) }\n")
	fmt.Fprintf(b, "\t\t\towner, err := %sApp.BindEmbeddedLoadDB(app.DB)\n\t\t\tif err != nil { return nil, err }\n", load.owner)
	if embeddedPrivateLookup(model, load.call) {
		load.writePrivateNamedGrouping(b, value, copyName, p.qualifiedType(load.owner, load.model))
	} else {
		load.writeRowGrouping(b, model, value, copyName, named)
	}
	b.WriteString("\t\t\treturn out, nil\n\t\t\t}\n\t\t},\n")
}

func (load embeddedLoadBinding) writeRowGrouping(b *bytes.Buffer, model *ast.ModelDecl, value, copyName string, named bool) {
	if named {
		args := load.writeNamedArguments(b)
		fmt.Fprintf(b, "\t\t\trows, err := owner.ReadEmbeddedNamed%s(ctx, selected, %s)\n", load.field, args)
	} else {
		fmt.Fprintf(b, "\t\t\tselected = selection.EnsureField(selected, %q)\n", load.primary)
		fmt.Fprintf(b, "\t\t\trows, err := owner.ReadEmbeddedBatch%s(ctx, keys, selected)\n", load.model)
	}
	b.WriteString("\t\t\tif err != nil { return nil, err }\n")
	fmt.Fprintf(b, "\t\t\tout := make(map[%s]%s, len(keys))\n\t\t\tfor _, row := range rows {\n", load.key, value)
	fmt.Fprintf(b, "\t\t\t\tprojected, err := %s(row, selected)\n\t\t\t\tif err != nil { return nil, err }\n", copyName)
	if named {
		key := load.resultKey(func(field string) string { return readEmbeddedModelField("row", model, field) })
		fmt.Fprintf(b, "\t\t\t\tkey := %s\n\t\t\t\tout[key] = append(out[key], projected)\n", key)
	} else {
		fmt.Fprintf(b, "\t\t\t\tout[%s] = projected\n", readEmbeddedModelField("row", model, load.primary))
	}
	b.WriteString("\t\t\t}\n")
}

func (load embeddedLoadBinding) writePrivateNamedGrouping(b *bytes.Buffer, value, copyName, ownerType string) {
	args := load.writeNamedArguments(b)
	fmt.Fprintf(b, "\t\t\tout := make(map[%s]%s, len(keys))\n", load.key, value)
	fmt.Fprintf(b, "\t\t\t_, err = owner.ReadEmbeddedNamed%s(ctx, selected, %s, func(row *%s, index int) error {\n", load.field, args, ownerType)
	fmt.Fprintf(b, "\t\t\t\tprojected, err := %s(row, selected)\n\t\t\t\tif err != nil { return err }\n", copyName)
	b.WriteString("\t\t\t\tkey := keys[index]\n\t\t\t\tout[key] = append(out[key], projected)\n")
	b.WriteString("\t\t\t\treturn nil\n\t\t\t})\n\t\t\tif err != nil { return nil, err }\n")
}

func (load embeddedLoadBinding) writeNamedArguments(b *bytes.Buffer) string {
	call := load.call
	if len(call.argNames) == 1 {
		return "keys"
	}
	var list []string
	for i, attribute := range call.argNames {
		name := "arg" + strconv.Itoa(i)
		fmt.Fprintf(b, "\t\t\t%s := make([]%s, len(keys))\n\t\t\tfor i, key := range keys { %s[i] = key.%s }\n", name, call.argTypes[i], name, namedLoadKeyField(call.argNames, attribute))
		list = append(list, name)
	}
	return strings.Join(list, ", ")
}

func (load embeddedLoadBinding) resultKey(value func(string) string) string {
	fields := load.call.argNames
	if len(fields) == 1 {
		return value(fields[0])
	}
	var values []string
	for _, field := range fields {
		values = append(values, namedLoadKeyField(fields, field)+": "+value(field))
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
	sourceType := p.qualifiedType(model.source, model.model)
	targetType := p.qualifiedType(model.target, model.model)
	fmt.Fprintf(b, "\nfunc %s(row *%s, selected []*selection.Field) (*%s, error) {\n\tif row == nil { return nil, nil }\n\tout := &%s{}\n", copies.name(model), sourceType, targetType, targetType)
	for _, field := range target.Fields {
		original := fields[field.Name]
		if original == nil {
			message := fmt.Sprintf("embedded load: %s.%s is not declared by %s", model.model, field.Name, model.source)
			fmt.Fprintf(b, "\tif selected != nil && selection.IncludesAny(selected, %q) { return nil, fmt.Errorf(%q) }\n", field.Name, message)
			continue
		}
		if field.Type != nil && p.canCopyEmbeddedField(model, original) {
			p.writeCopiedField(b, copies, model, field)
		}
	}
	b.WriteString("\treturn out, nil\n}\n")
}

func (p embeddedLoaderPlan) writeCopiedField(b *bytes.Buffer, copies *embeddedModelCopies, model embeddedModelCopy, field *ast.FieldDecl) {
	name, typ := field.Name, field.Type
	source := readEmbeddedModelField("row", p.models[model.source][model.model], name)
	target := p.models[model.target][model.model]
	store := func(value string) string { return writeEmbeddedModelField("out", target, name, value) }
	if p.copiesEmbeddedRelation(model, typ.Name) {
		nameOfCopy := copies.name(embeddedModelCopy{source: model.source, target: model.target, model: typ.Name})
		fmt.Fprintf(b, "\tif %s != nil {\n\t\tchildren := selection.At(selected, %q)\n", source, name)
		if typ.IsList {
			fmt.Fprintf(b, "\t\titems := make([]*%s, len(%s))\n", p.qualifiedType(model.target, typ.Name), source)
			fmt.Fprintf(b, "\t\tfor i, item := range %s {\n\t\t\tprojected, err := %s(item, children)\n\t\t\tif err != nil { return nil, err }\n\t\t\titems[i] = projected\n\t\t}\n", source, nameOfCopy)
			fmt.Fprintf(b, "\t\t%s\n", store("items"))
		} else {
			fmt.Fprintf(b, "\t\tprojected, err := %s(%s, children)\n\t\tif err != nil { return nil, err }\n\t\t%s\n", nameOfCopy, source, store("projected"))
		}
		b.WriteString("\t}\n")
		return
	}
	if p.enums[typ.Name] {
		writeCopiedEnum(b, p.qualifiedType(model.target, typ.Name), typ, source, store)
		return
	}
	fmt.Fprintf(b, "\t%s\n", store(source))
}

func writeCopiedEnum(b *bytes.Buffer, goType string, typ *ast.TypeRef, source string, store func(string) string) {
	switch {
	case typ.IsList:
		fmt.Fprintf(b, "\tif %s != nil {\n\t\titems := make([]%s, len(%s))\n\t\tfor i, item := range %s { items[i] = %s(item) }\n\t\t%s\n\t}\n", source, goType, source, source, goType, store("items"))
	case typ.Nullable:
		fmt.Fprintf(b, "\tif %s != nil { value := %s(*%s); %s }\n", source, goType, source, store("&value"))
	default:
		fmt.Fprintf(b, "\t%s\n", store(goType+"("+source+")"))
	}
}
