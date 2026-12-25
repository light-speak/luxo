package codegen

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
)

// The checked builtin returns a model list. A declared function also carries
// the type of its call target, which distinguishes it from the historical alias.
func (c *compiler) createManyCall(call *ast.CallExpr) (string, ast.Expr) {
	if !call.IsModelType() || !call.IsListType() {
		return "", nil
	}
	var receiver ast.Expr
	var records *ast.NamedArg
	switch target := call.Func.(type) {
	case *ast.MemberExpr:
		if target.Field != "createMany" || target.SafeCall || target.DeclaredField || len(call.Args) != 1 {
			return "", nil
		}
		receiver, records = target.Object, call.Args[0]
	case *ast.Ident:
		if target.Name != "createMany" || target.GetTypeTag() != "" || len(call.Args) != 2 {
			return "", nil
		}
		model := call.Args[0]
		if model == nil || model.Name != "" {
			return "", nil
		}
		receiver, records = model.Value, call.Args[1]
	default:
		return "", nil
	}
	model, ok := receiver.(*ast.Ident)
	if !ok || model.Name != call.GetTypeTag() || c.models[model.Name] == nil {
		return "", nil
	}
	if records == nil || records.Name != "" || records.Value == nil {
		return "", nil
	}
	return model.Name, records.Value
}

func (c *compiler) compileCreateMany(model string, records ast.Expr) string {
	value := c.compileMaterializedValue(records, &ast.TypeRef{Name: model, IsList: true})
	return fmt.Sprintf("app.%s.createManyFromModels(ctx, %s)", model, value)
}

type batchCreatePlan struct {
	columnOmissions
	fields      []*ast.FieldDecl
	directInput bool
}

// A zero mask represents a complete native value. Batch inputs and projected
// results track omissions separately because their columns can differ.
type columnOmissions struct {
	index  map[string]int
	marker string
}

// API arguments have passed the complete input reader. Only skip a second
// presence check when the entire handler forwards an unmodified argument.
func directBatchInput(api *ast.ApiDecl, call *ast.CallExpr, records ast.Expr) bool {
	if api == nil || len(api.Body.Stmts) != 1 {
		return false
	}
	var root ast.Expr
	switch stmt := api.Body.Stmts[0].(type) {
	case *ast.ReturnStmt:
		root = stmt.Value
	case *ast.ExprStmt:
		root = stmt.Expr
	}
	input, ok := records.(*ast.Ident)
	if !ok || root != call {
		return false
	}
	for _, param := range api.Params {
		if param.Name == input.Name && param.Default == nil && param.Type.IsList && !param.Type.Nullable && param.Type.Name == call.GetTypeTag() {
			return true
		}
	}
	return false
}

func (g *GeneratorContext) planCreateMany(call *ast.CallExpr, enums map[string]bool, api *ast.ApiDecl) {
	c := compiler{models: g.modelDeclarations}
	name, records := c.createManyCall(call)
	if name == "" {
		return
	}
	direct := directBatchInput(api, call, records)
	// A single non-forwarding call requires the general plan for the model.
	if previous := g.batchCreateModels[name]; previous != nil && (!previous.directInput || direct) {
		return
	}
	if g.batchCreateModels == nil {
		g.batchCreateModels = make(map[string]*batchCreatePlan)
	}
	model := g.modelDeclarations[name]
	plan := &batchCreatePlan{directInput: direct}
	plan.marker = instanceSavePrefix(model) + "Omitted"
	for _, field := range model.Fields {
		if !isCRUDInputField(field, model, enums, false) {
			continue
		}
		plan.fields = append(plan.fields, field)
		if direct && g.readableObjectFieldID(name, field) != 0 && g.inputFieldPresence(model, field, enums) == inputFieldRequired {
			continue
		}
		if !field.Type.Nullable || hasObjectDefault(field) {
			if plan.index == nil {
				plan.index = make(map[string]int)
			}
			plan.index[field.Name] = len(plan.index)
		}
	}
	g.batchCreateModels[name] = plan
}

// Models that support save already carry loaded and assigned column masks.
// Other batch models need only one bit per required or defaulted input.
func (g *GeneratorContext) batchPresence(name string) *columnOmissions {
	plan := g.batchCreateModels[name]
	if plan == nil || len(plan.index) == 0 || g.instanceSaves[name] != nil {
		return nil
	}
	return &plan.columnOmissions
}

func (plan *columnOmissions) width() int { return (len(plan.index) + 7) / 8 }

// A zero mask means a complete native Go value. Partial Luxo values record
// omissions until INSERT, without exposing defaults to reads or patch saves.
func (plan *columnOmissions) omissions(explicit []*ast.NamedArg) string {
	missing := make([]byte, plan.width())
	for i := range len(plan.index) {
		missing[i/8] |= 1 << (i % 8)
	}
	for _, field := range explicit {
		if i, ok := plan.index[field.Name]; ok {
			missing[i/8] &^= 1 << (i % 8)
		}
	}
	var mask strings.Builder
	fmt.Fprintf(&mask, "[%d]byte{", len(missing))
	for _, value := range missing {
		fmt.Fprintf(&mask, "%#x,", value)
	}
	mask.WriteByte('}')
	return mask.String()
}

func (plan *columnOmissions) mark(value string, index int) string {
	return fmt.Sprintf("%s.%s[%d] &^= %#x", value, plan.marker, index/8, 1<<(index%8))
}

func (plan *columnOmissions) writeStart(b *strings.Builder, receiver string) {
	if plan != nil {
		fmt.Fprintf(b, "%s.%s = %s\n", receiver, plan.marker, plan.omissions(nil))
	}
}

func (plan *columnOmissions) writePresent(b *strings.Builder, receiver, field string) {
	if plan != nil {
		if slot, ok := plan.index[field]; ok {
			writeStringParts(b, plan.mark(receiver, slot), "\n")
		}
	}
}

func (g *GeneratorContext) generateCreateManyFile(packageName string, enums map[string]bool) []byte {
	if len(g.batchCreateModels) == 0 {
		return nil
	}
	var b, body strings.Builder
	for _, name := range slices.Sorted(maps.Keys(g.batchCreateModels)) {
		g.batchCreateModels[name].generate(&body, name, enums, g.instanceSaves[name])
	}
	writeHeader(&b, packageName, "create_many.gen.go")
	b.WriteString("import (\n\t\"context\"\n\t\"fmt\"\n")
	writeScalarTypeImports(&b, body.String())
	b.WriteString("\n\t\"github.com/light-speak/luxo/pkg/lux/errors\"\n)\n\n")
	b.WriteString(body.String())
	return []byte(b.String())
}

// Project model values into the same preparation and INSERT path as the Go builder.
func (plan *batchCreatePlan) generate(b *strings.Builder, name string, enums map[string]bool, save *instanceSavePlan) {
	fmt.Fprintf(b, `func (c *%[1]sClient) createManyFromModels(ctx context.Context, records []*%[1]s) ([]*%[1]s, error) {
	if len(records) == 0 { return nil, nil }
	batch := c.CreateMany()
	batch.rows = make([]%[1]sCreateInput, 0, len(records))
	for i, record := range records {
		if record == nil {
			return nil, errors.BadRequest.WithData(errors.ParamError{Param: fmt.Sprintf("records[%%d]", i), Error: "row cannot be null"})
		}
		input := %[1]sCreateInput{
`, name)
	for _, field := range plan.fields {
		goName := str.Capitalize(field.Name)
		fmt.Fprintf(b, "\t\t\t%s: record.%s,\n", goName, goName)
	}
	b.WriteString("\t\t}\n")
	plan.writeMissingInputs(b, save, enums)
	b.WriteString("\t\tbatch.Add(input)\n")
	if hasFallibleSave(plan.fields) {
		b.WriteString("\t\tif batch._prepareErr != nil { return nil, batch._prepareErr }\n")
	}
	b.WriteString("\t}\n\treturn batch.Exec(ctx)\n}\n\n")
}

func (plan *batchCreatePlan) writeMissingInputs(b *strings.Builder, save *instanceSavePlan, enums map[string]bool) {
	for _, field := range plan.fields {
		slot, ok := plan.index[field.Name]
		if !ok {
			continue
		}
		if save == nil {
			fmt.Fprintf(b, "if record.%s[%d] & %#x != 0 {\n", plan.marker, slot/8, 1<<(slot%8))
		} else {
			i := save.index[field.Name]
			save.write(b, "if (record._luxoSaveConstructed || record._luxoSaveHasSnapshot) && !(%s || %s) {\n",
				save.bitTest("record", "Loaded", i), save.bitTest("record", "Explicit", i))
		}
		if hasObjectDefault(field) {
			writeObjectDefaultAssignment(b, field, "input."+str.Capitalize(field.Name), "\t\t\t", enums)
		} else {
			fmt.Fprintf(b, "return nil, errors.BadRequest.WithData(errors.ParamError{Param: fmt.Sprintf(%q, i), Error: \"missing required field\"})\n", "records[%d]."+field.Name)
		}
		b.WriteString("}\n")
	}
}
