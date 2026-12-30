package codegen

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
	"github.com/light-speak/luxo/pkg/semantic"
)

const (
	embeddedPolicyType  = "EmbeddedOutputPolicies"
	embeddedPolicyBind  = "BindEmbeddedOutputPolicies"
	embeddedPolicyStore = "embeddedOutputPolicies"
)

// Keep the entry's cross-package names exported when business declarations
// occupy the usual names. Packages without projections use no binding names.
func (g *GeneratorContext) embeddedBindingSuffix(result *semantic.Result, enums map[string]bool) string {
	if !g.needsEmbeddedLoaders(result.Files) {
		return ""
	}
	symbols := g.embeddedBindingSymbols(result)
	hasOutput, checkedOutput := false, false
	for suffix := ""; ; suffix += "_" {
		if symbols.contains("EmbeddedLoaderBindings"+suffix) || symbols.contains("NewEmbeddedLoaders"+suffix) {
			continue
		}
		if (!checkedOutput || hasOutput) && (symbols.contains(embeddedPolicyType+suffix) ||
			symbols.contains(embeddedPolicyBind+suffix) || symbols.contains(embeddedPolicyStore+suffix)) {
			if !checkedOutput {
				hasOutput = g.hasEmbeddedOutputPolicies(result.Files, enums)
				checkedOutput = true
			}
			if hasOutput {
				continue
			}
		}
		return suffix
	}
}

func (g *GeneratorContext) embeddedBindingSymbols(result *semantic.Result) *bindingSymbolPlan {
	if g.bindingPlan != nil {
		return g.bindingPlan
	}
	local := g.withModelReferences(result)
	symbols := &bindingSymbolPlan{models: local.modelDeclarations, types: local.typeDeclarations}
	symbols.addDeclarations(result)
	return symbols
}

func (g *GeneratorContext) hasEmbeddedOutputPolicies(files []*ast.File, enums map[string]bool) bool {
	for _, file := range files {
		for _, extension := range file.Extends {
			owner := g.events.ModelModule[extension.Name]
			fields := g.events.embeddedModels[extension.Name].outputFields
			if len(fields) == 0 || owner == moduleNameFromFile(file.Name) {
				continue
			}
			for _, field := range g.extendStubModel(extension).Fields {
				if projectedOutputPolicy(extension.Name, field, fields[field.Name], enums).exists() {
					return true
				}
			}
		}
	}
	return false
}

func (w *writeJSONContext) embeddedAtomicName() string {
	symbols := w.bindingTypes(nil, w.enums)
	name := "atomic"
	for symbols.contains(name) {
		name += "_"
	}
	return name
}

type embeddedOutputPolicy struct {
	name       string
	visibility bool
	value      bool
	omission   int
}

// A local row contains raw values. An RPC response has already applied the
// owner's transforms, and an omitted visible field is different from null.
// Reserve bit zero for the wire origin and one bit per protected column.
func ownerOutputState(model *ast.ModelDecl, fields map[string]*ast.FieldDecl) *columnOmissions {
	if len(fields) == 0 {
		return nil
	}
	var state *columnOmissions
	for _, f := range model.Fields {
		owner := fields[f.Name]
		if owner == nil || f.Type == nil || hasDirective(f.Directives, "hidden") || hasDirective(f.Directives, "internal") {
			continue
		}
		if state == nil {
			state = &columnOmissions{marker: "luxoOwnerOutput", index: map[string]int{"": 0}}
		}
		if hasDirective(owner.Directives, "visible") {
			state.index[f.Name] = len(state.index)
		}
	}
	return state
}

func (g *GeneratorContext) decodedOwnerState(model string) *columnOmissions {
	if g.bindingPlan == nil || g.bindingPlan.storedBatch == nil {
		return nil
	}
	return g.bindingPlan.storedBatch.output[model]
}

func embeddedPolicyFor(field *ast.FieldDecl) embeddedOutputPolicy {
	if field == nil || field.Type == nil {
		return embeddedOutputPolicy{}
	}
	return embeddedOutputPolicy{
		visibility: hasDirective(field.Directives, "visible"),
		value:      hasDirective(field.Directives, "mask") || hasDirective(field.Directives, "transform"),
	}
}

func projectedOutputPolicy(model string, field, owner *ast.FieldDecl, enums map[string]bool) embeddedOutputPolicy {
	if field.Type == nil || hasDirective(field.Directives, "hidden") || hasDirective(field.Directives, "internal") {
		return embeddedOutputPolicy{}
	}
	policy := embeddedPolicyFor(owner)
	policy.value = policy.value && !isRelationField(field, enums)
	if policy.exists() {
		policy.name = "Field" + strconv.Itoa(len(model)) + "_" + model + "_" + str.Capitalize(field.Name)
	}
	return policy
}

func (p embeddedOutputPolicy) exists() bool { return p.visibility || p.value }

func embeddedPolicyMethod(model *ast.ModelDecl, field, kind string) string {
	name := "Embedded" + kind + strconv.Itoa(len(field)) + "_" + str.Capitalize(field)
	for {
		collision := false
		for _, candidate := range model.Fields {
			if str.Capitalize(candidate.Name) == name {
				collision = true
				break
			}
		}
		if !collision {
			return name
		}
		name += "_"
	}
}

func (w *writeJSONContext) collectEmbeddedOutput(stubs []*ast.ModelDecl, projections map[string]embeddedProjection, store string) {
	for _, model := range stubs {
		fields := projections[model.Name].outputFields
		if len(fields) == 0 {
			continue
		}
		for _, field := range model.Fields {
			owner := fields[field.Name]
			policy := projectedOutputPolicy(model.Name, field, owner, w.enums)
			if !policy.exists() {
				continue
			}
			if w.embeddedOutput == nil {
				w.embeddedOutput = make(map[*ast.FieldDecl]embeddedOutputPolicy)
				w.embeddedModels = make(map[string]string)
			}
			if policy.visibility {
				policy.omission = w.decodedOwnerState(model.Name).index[field.Name]
			}
			w.embeddedOutput[field] = policy
			if w.modelFieldID(model.Name, field.Name) != 0 {
				w.embeddedModels[model.Name] = store
			}
		}
	}
}

// Keep the Go fields for application reads but omit the owner's private fields
// from every public row and column projection.
func (w *writeJSONContext) embeddedOutputModel(model *ast.ModelDecl) *ast.ModelDecl {
	policies := w.projectionFields(model.Name)
	if len(policies) == 0 {
		return model
	}
	var fields []*ast.FieldDecl
	for i, field := range model.Fields {
		if policies[field.Name].hideFromSchema {
			if fields == nil {
				fields = append(make([]*ast.FieldDecl, 0, len(model.Fields)), model.Fields[:i]...)
			}
			continue
		}
		if fields != nil {
			fields = append(fields, field)
		}
	}
	if fields == nil {
		return model
	}
	output := *model
	output.Fields = fields
	return &output
}

func (w *writeJSONContext) writeEmbeddedOutputBindings(b *strings.Builder, stubs []*ast.ModelDecl, enums map[string]bool, suffix string) generatedImports {
	if len(w.embeddedOutput) == 0 {
		return 0
	}
	policyType := embeddedPolicyType + suffix
	store := embeddedPolicyStore + suffix
	writeStringParts(b, "type ", policyType, " struct {\n")
	var checks strings.Builder
	var imports generatedImports
	for _, model := range stubs {
		for _, field := range model.Fields {
			policy := w.embeddedOutput[field]
			if policy.visibility {
				fmt.Fprintf(b, "\tVisible%s func(*api.ResponseBuf) (bool, error)\n", policy.name)
				writeEmbeddedPolicyCheck(&checks, "Visible"+policy.name, model.Name, field.Name)
			}
			if policy.value {
				goType := w.embeddedOutputGoType(field, enums)
				imports |= generatedPackages(goType)
				fmt.Fprintf(b, "\tValue%s func(%s) (%s, error)\n", policy.name, goType, goType)
				writeEmbeddedPolicyCheck(&checks, "Value"+policy.name, model.Name, field.Name)
			}
		}
	}
	writeStringParts(b, "}\n\nvar ", store, " ", w.embeddedAtomicName(), ".Pointer[", policyType, "]\n\n")
	writeStringParts(b, "func ", embeddedPolicyBind, suffix, "(policies ", policyType, ") error {\n")
	b.WriteString(checks.String())
	writeStringParts(b, "\t", store, ".Store(&policies)\n\treturn nil\n}\n\n")
	return imports
}

func writeEmbeddedPolicyCheck(b *strings.Builder, name, model, field string) {
	message := fmt.Sprintf("missing embedded output policy for %s.%s", model, field)
	fmt.Fprintf(b, "\tif policies.%s == nil { return fmt.Errorf(%q) }\n", name, message)
}

func (w *writeJSONContext) embeddedOutputGoType(field *ast.FieldDecl, enums map[string]bool) string {
	infos, _, _ := w.collectFieldInfos([]*ast.FieldDecl{field}, enums)
	return infos[0].goType
}

// Owner output callbacks run during the final writer, using the current raw
// field value and response identity. A DataLoader never runs these callbacks.
func (w *writeJSONContext) writeOwnerOutputPolicies(b *strings.Builder, model *ast.ModelDecl, enums map[string]bool) generatedImports {
	if w.events == nil {
		return 0
	}
	fields := w.events.embeddedModels[model.Name].outputFields
	if len(fields) == 0 {
		return 0
	}
	var imports generatedImports
	for _, field := range model.Fields {
		if fields[field.Name] == nil {
			continue
		}
		policy := projectedOutputPolicy(model.Name, field, field, enums)
		if policy.visibility {
			fmt.Fprintf(b, "func (*%s) %s(buf *api.ResponseBuf) (bool, error) {\n", model.Name, embeddedPolicyMethod(model, field.Name, "Visible"))
			b.WriteString("\tvisible := false\n\terr := func() error {\n")
			condition := w.writeVisibleConditionAt(b, field, enums, "\t\t")
			fmt.Fprintf(b, "\t\tvisible = %s\n\t\treturn nil\n\t}()\n\treturn visible, err\n}\n\n", condition)
		}
		if policy.value {
			goType := w.embeddedOutputGoType(field, enums)
			imports |= generatedPackages(goType)
			fmt.Fprintf(b, "func (*%s) %s(raw %s) (%s, error) {\n", model.Name, embeddedPolicyMethod(model, field.Name, "Value"), goType, goType)
			fmt.Fprintf(b, "\tvar value %s\n\terr := func() error {\n", goType)
			source := w.writeFieldTransform(b, field, "raw", "\t\t")
			source = writeMaskDirectiveAt(b, field, source, field.Type.Name, "\t\t")
			fmt.Fprintf(b, "\t\tvalue = %s\n\t\treturn nil\n\t}()\n\treturn value, err\n}\n\n", source)
		}
	}
	return imports
}

func (w *writeJSONContext) writeProjectedVisibility(b *strings.Builder, field *ast.FieldDecl, current, indent, receiver string) string {
	policy := w.embeddedOutput[field]
	if !policy.visibility {
		return current
	}
	byteIndex, mask := policy.omission/8, 1<<(policy.omission%8)
	if receiver == "" {
		// Columns have one presence bit for the entire list. Never invent
		// a value for an omitted cell, even in a list from multiple reads.
		fmt.Fprintf(b, "%s_embeddedVisible := true\n%sfor i := range items { if items[i].luxoOwnerOutput[%d] & %#x != 0 { _embeddedVisible = false; break } }\n", indent, indent, byteIndex, mask)
	} else {
		fmt.Fprintf(b, "%s_embeddedVisible := %s.luxoOwnerOutput[%d] & %#x == 0\n", indent, receiver, byteIndex, mask)
	}
	fmt.Fprintf(b, "%sif _embeddedVisible && _embeddedPolicies != nil {\n", indent)
	fmt.Fprintf(b, "%s\t_visible, err := _embeddedPolicies.Visible%s(buf)\n%s\tif err != nil { return err }\n", indent, policy.name, indent)
	fmt.Fprintf(b, "%s\t_embeddedVisible = _visible\n%s}\n", indent, indent)
	if current == "" {
		return "_embeddedVisible"
	}
	return "_embeddedVisible && (" + current + ")"
}

func (w *writeJSONContext) writeProjectedValue(b *strings.Builder, field *ast.FieldDecl, source, indent, receiver string) string {
	policy := w.embeddedOutput[field]
	if !policy.value {
		return source
	}
	fmt.Fprintf(b, "%s_embeddedValue := %s\n%sif _embeddedPolicies != nil && %s.luxoOwnerOutput[0] & 1 == 0 {\n", indent, source, indent, receiver)
	fmt.Fprintf(b, "%s\t_value, err := _embeddedPolicies.Value%s(_embeddedValue)\n%s\tif err != nil { return err }\n", indent, policy.name, indent)
	fmt.Fprintf(b, "%s\t_embeddedValue = _value\n%s}\n", indent, indent)
	return "_embeddedValue"
}
