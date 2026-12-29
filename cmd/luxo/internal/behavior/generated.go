package behavior

import (
	"slices"
	"strconv"

	"github.com/light-speak/luxo/internal/builtin"
	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

func declaredField(model *ast.ModelDecl, name string) *ast.FieldDecl {
	for _, field := range model.Fields {
		if field.Name == name {
			return field
		}
	}
	return nil
}

func (b *builder) managedFields(model *ast.ModelDecl) {
	for _, name := range [...]string{"createdAt", "updatedAt", "deletedAt"} {
		if declaredField(model, name) == nil && inferred.ManagedTimestampName(model, name) != "" {
			n := b.add(b.fieldID(model.Name, name), model.Pos)
			n.Origin = "generated storage"
		}
	}
}

func (b *builder) hasField(model, field string) bool {
	if object := b.catalog.Models[model]; object != nil {
		if _, ok := object.Fields[field]; ok {
			return true
		}
	}
	return declaredField(b.models[model], field) != nil || inferred.ManagedTimestampName(b.models[model], field) != ""
}

func (w *walker) runtimeCall(call *ast.CallExpr) {
	switch fn := call.Func.(type) {
	case *ast.Ident:
		if (fn.Name == "now" || fn.Name == "today") && w.local(fn.Name) < 0 && w.lookup(w.functions, fn.Name) == "" {
			w.step("clock", "", fn.Name, fn.Pos)
		}
	case *ast.MemberExpr:
		name, ok := fn.Object.(*ast.Ident)
		if !ok || name.GetTypeTag() != "" || w.local(name.Name) >= 0 {
			return
		}
		if name.Name != "time" {
			if randomBuiltin(name.Name, fn.Field) {
				w.step("random", "", name.Name+"."+fn.Field, fn.Pos)
			}
			return
		}
		if _, known := builtin.TimeFunction(fn.Field); !known {
			return
		}
		if fn.Field != "parse" {
			w.step("clock", "", "time."+fn.Field, fn.Pos)
		}
		if fn.Field != "now" {
			w.step("check", "", "time."+fn.Field, fn.Pos)
		}
	}
}

func randomBuiltin(namespace, method string) bool {
	switch namespace {
	case "math":
		return method == "random" || method == "Random" || method == "randInt" || method == "RandInt"
	case "crypto":
		return method == "randomHex" || method == "randomBytes"
	default:
		return false
	}
}

func (w *walker) generatedQueryEffects(model *ast.ModelDecl, op string, args []*ast.NamedArg, pos token.Position) {
	switch op {
	case "create", "createMany":
		// The batch builder has a fixed column list even with runtime row inputs.
		w.generatedCreate(model, args, pos, op == "createMany")
		return
	case "update", "updateMany":
		if field := declaredField(model, "updatedAt"); managedDateTime(model, field) {
			w.generatedUpdateTime(model.Name, field, pos)
		}
	}
	if directive(model.Directives, "soft") == nil {
		return
	}
	switch op {
	case "get", "list", "find", "findFirst", "findMany", "load", "first", "all", "exists", "count", "sum", "avg", "min", "max", "groupBy", "update", "updateMany", "delete", "deleteMany":
		w.step("filter", w.fieldID(model.Name, "deletedAt"), "is null", pos)
	}
	if op == "delete" || op == "deleteMany" {
		w.step("write", w.fieldID(model.Name, "deletedAt"), "soft delete clock", pos)
	}
}

func (w *walker) generatedUpdateTime(model string, field *ast.FieldDecl, pos token.Position) {
	step := w.step("write", w.fieldID(model, field.Name), "application clock", pos)
	w.fieldPreparation(model, field, nil, step)
}

func (w *walker) hasInstanceSaveSetter(model *ast.ModelDecl) bool {
	if declaredField(model, "deletedAt") == nil && inferred.ManagedTimestampName(model, "deletedAt") != "" {
		return true // The generated soft-delete column also has an instance setter.
	}
	return slices.ContainsFunc(model.Fields, func(field *ast.FieldDecl) bool {
		return w.instanceSaveSetter(model, field)
	})
}

func (w *walker) instanceSaveSetter(model *ast.ModelDecl, field *ast.FieldDecl) bool {
	if field == nil || field.Type == nil || directive(field.Directives, "immutable") != nil {
		return false
	}
	primary, _, _ := inferred.ColumnKeyDirectives(field.Directives)
	_, enum := w.catalog.Enums[field.Type.Name]
	return !primary && !inferred.SkipCRUDField(field, model.Directives, enum)
}

func managedDateTime(model *ast.ModelDecl, field *ast.FieldDecl) bool {
	return field != nil && field.Type != nil && field.Type.Name == "DateTime" && field.Computed == nil && directive(model.Directives, "noTime") == nil
}

func (w *walker) generatedCreate(model *ast.ModelDecl, args []*ast.NamedArg, pos token.Position, batch bool) {
	if batch {
		w.reserveBatchCreateSteps(model)
	}
	for _, field := range model.Fields {
		if field.Computed != nil || field.Type == nil {
			continue
		}
		switch {
		case databaseGeneratedInteger(field):
			w.step("default", w.fieldID(model.Name, field.Name), "database default", field.Pos)
		case field.Type.Name == "UUID" && directive(field.Directives, "auto") != nil:
			step := w.step("create", w.fieldID(model.Name, field.Name), "automatic UUID", pos)
			w.fieldPreparation(model.Name, field, nil, step)
		case (field.Name == "createdAt" || field.Name == "updatedAt") && managedDateTime(model, field):
			step := w.step("create", w.fieldID(model.Name, field.Name), "application clock", pos)
			w.fieldPreparation(model.Name, field, nil, step)
		case batch:
			w.generatedBatchColumn(model, field, args[0].Value, pos)
		case field.Default != nil && !slices.ContainsFunc(args, func(a *ast.NamedArg) bool { return a.Name == field.Name }):
			step := w.generatedDefaultValue(w.fieldID(model.Name, field.Name), field)
			w.fieldPreparation(model.Name, field, field.Default, step)
		}
	}
	for _, name := range [...]string{"createdAt", "updatedAt"} {
		if declaredField(model, name) == nil && inferred.ManagedTimestampName(model, name) != "" {
			w.step("default", w.fieldID(model.Name, name), "database clock", model.Pos)
		}
	}
	if batch && declaredField(model, "deletedAt") == nil && inferred.ManagedTimestampName(model, "deletedAt") != "" {
		w.step("create", w.fieldID(model.Name, "deletedAt"), "batch column", pos)
	}
}

func preparationStepCount(field *ast.FieldDecl) int {
	steps := 0
	if slices.ContainsFunc(field.Directives, func(d *ast.Directive) bool {
		return d.Name == "beforeSave" || builtin.WriteValidation(d.Name)
	}) {
		steps++
	}
	if randomWriteDirective(field) != nil {
		steps++
	}
	return steps
}

// Reserve the column steps and their possible preparation links together.
// Rules themselves live on separate nodes.
func (w *walker) reserveBatchCreateSteps(model *ast.ModelDecl) {
	steps := 1 // Leave room for the enclosing statement to continue.
	for _, field := range model.Fields {
		if field.Type == nil || field.Computed != nil {
			continue
		}
		_, enum := w.catalog.Enums[field.Type.Name]
		if !enum && !inferred.ScalarColumnType(field.Type.Name) {
			continue
		}
		if directive(field.Directives, "internal") != nil && field.Default == nil && !inferred.AutoManagedColumn(field, model.Directives) {
			continue
		}
		steps += 1 + preparationStepCount(field)
	}
	for _, name := range [...]string{"createdAt", "updatedAt", "deletedAt"} {
		if declaredField(model, name) == nil && inferred.ManagedTimestampName(model, name) != "" {
			steps++
		}
	}
	w.node.Steps = slices.Grow(w.node.Steps, steps)
}

func (w *walker) generatedBatchColumn(model *ast.ModelDecl, field *ast.FieldDecl, rows ast.Expr, pos token.Position) {
	_, enum := w.catalog.Enums[field.Type.Name]
	var step int
	switch {
	case inferred.CRUDInputField(field, model, enum, false):
		step = w.step("create", w.batchFieldID(model.Name, field.Name), "batch column", pos)
	case directive(field.Directives, "internal") != nil && field.Default != nil:
		step = w.generatedDefaultValue(w.batchFieldID(model.Name, field.Name), field)
	default:
		return
	}
	if len(field.Directives) != 0 && (!field.Type.Nullable || batchMayWriteNonNull(field, rows)) {
		w.fieldPreparation(model.Name, field, nil, step)
	}
}

func (w *walker) batchFieldID(model, field string) string {
	// Reuse the declaration's identifier if it has already been visited.
	if node := w.nodes[w.fieldID(model, field)]; node != nil {
		return node.ID
	}
	return w.fieldID(model, field)
}

func (w *walker) generatedDefaultValue(target string, field *ast.FieldDecl) int {
	if literal, ok := field.Default.(*ast.Literal); ok && literal.Kind == token.String {
		step := w.step("default", target, "<string>", literal.Pos)
		w.node.Steps[step].private = strconv.Quote(literal.Value)
		return step
	}
	step := w.step("default", target, "", field.Default.GetPos())
	value := render{}
	value.expr(field.Default)
	w.finish(step, &value)
	return step
}

func databaseGeneratedInteger(field *ast.FieldDecl) bool {
	if field.Type.Name != "Int" || field.Type.IsList {
		return false
	}
	_, _, automatic := inferred.ColumnKeyDirectives(field.Directives)
	return automatic
}

func (w *walker) fieldPreparation(model string, field *ast.FieldDecl, value ast.Expr, parent int) {
	if field == nil || len(field.Directives) == 0 {
		return
	}
	// A known SQL null bypasses hooks, scalar validation and protection.
	// A nil expression can still denote a runtime value, such as a CRUD input.
	if field.Type != nil && field.Type.Nullable && isNullWrite(value) {
		return
	}
	module := w.owners[model]
	id := "write:" + module + "/" + model + "/" + field.Name
	target := w.node.Steps[parent].Target
	node := w.nodes[id]
	if node == nil {
		// Use one node per written field. Read-only callers must not inherit
		// save rules, and a helper must resolve in the declaring module.
		node = &Node{ID: id, At: site(field.Pos)}
		w.walk(node, module).writeRules(target, field)
		if len(node.Steps) != 0 {
			w.nodes[id] = node
		}
	}
	d := randomWriteDirective(field)
	if len(node.Steps) == 0 && d == nil {
		return
	}
	within := w.within
	w.within = parent + 1
	if len(node.Steps) != 0 {
		w.step("apply", id, "", field.Pos)
	}
	if d != nil {
		w.step("random", target, "@"+d.Name, d.Pos)
	}
	w.within = within
}

func randomWriteDirective(field *ast.FieldDecl) *ast.Directive {
	if field.Type == nil || field.Type.Name != "String" || field.Type.IsList || field.Computed != nil {
		return nil
	}
	for _, d := range field.Directives {
		if d.Name == "hash" || d.Name == "encrypt" {
			return d
		}
	}
	return nil
}

func isNullWrite(value ast.Expr) bool {
	literal, ok := value.(*ast.Literal)
	return ok && literal.Kind == token.Null
}

// Internal batch inputs can only use their defaults. For arbitrary row
// expressions we cannot resolve their fields, so allow a possible non-null write.
func batchMayWriteNonNull(field *ast.FieldDecl, records ast.Expr) bool {
	if directive(field.Directives, "internal") != nil {
		return field.Default != nil && !isNullWrite(field.Default)
	}
	rows, literal := records.(*ast.ListExpr)
	if !literal {
		return true
	}
	for _, row := range rows.Items {
		object, ok := row.(*ast.ObjectExpr)
		if !ok {
			return true
		}
		value := field.Default
		for _, arg := range object.Fields {
			if arg.Name == field.Name {
				value = arg.Value
				break
			}
		}
		if value != nil && !isNullWrite(value) {
			return true
		}
	}
	return false
}

func (w *walker) writeRules(target string, field *ast.FieldDecl) {
	if beforeSave := directive(field.Directives, "beforeSave"); beforeSave != nil {
		if beforeSave.Body != nil {
			steps := 1 + len(beforeSave.Body.Stmts)
			if field.Type != nil && !field.Type.IsList && field.Computed == nil {
				for _, d := range field.Directives {
					if builtin.WriteValidation(d.Name) {
						steps++
					}
				}
			}
			w.node.Steps = slices.Grow(w.node.Steps, steps)
		}
		step := w.step("prepare", target, "beforeSave", beforeSave.Pos)
		w.bind("it")
		w.children(step, beforeSave.Body)
	}
	if field.Type == nil || field.Type.IsList || field.Computed != nil {
		return
	}
	for _, d := range field.Directives {
		if builtin.WriteValidation(d.Name) {
			if len(d.Args) == 0 {
				w.step("validate", target, "@"+d.Name+"()", d.Pos)
				continue
			}
			i := w.step("validate", target, "", d.Pos)
			var text render
			text.WriteString("@" + d.Name)
			text.arguments(d.Args)
			w.finish(i, &text)
		}
	}
}

func (w *walker) generatedOwnership(model *ast.ModelDecl, op string, params map[string]wire.Field) {
	auth := directive(model.Directives, "auth")
	if auth == nil {
		return
	}
	for _, arg := range auth.Args {
		if arg.Name != "own" {
			continue
		}
		var name string
		switch value := arg.Value.(type) {
		case *ast.Literal:
			name = value.Value
		case *ast.Ident:
			name = value.Name
		}
		if declaredField(model, name) == nil {
			w.step("unknown", w.modelID(model.Name), "model ownership field", arg.Value.GetPos())
			return
		}
		target := w.fieldID(model.Name, name)
		if op != "create" {
			w.step("filter", target, "owner matches identity when ownership is required", arg.Value.GetPos())
		}
		if _, present := params[name]; present && (op == "create" || op == "update") {
			w.step("check", target, "owner input matches identity when ownership is required", arg.Value.GetPos())
		}
		return
	}
}
