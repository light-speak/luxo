package semantic

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

// The right operand is a type reference, not a value in the lexical scope.
func (a *Analyzer) checkTypeTestExpr(expr *ast.BinaryExpr, left *ResolvedType, scope *Scope) *ResolvedType {
	a.checkTypeTestValue(expr.Left, left, scope)
	target, ok := expr.Right.(*ast.Ident)
	if !ok {
		a.addError(expr.Pos, "expected a type after 'is' / 'is' 右侧需要类型名")
		return a.types["Boolean"]
	}
	a.setExprResolvedType(target, a.resolveTypeTestName(target.Name, target.Pos))
	return a.types["Boolean"]
}

func (a *Analyzer) checkTypeTestValue(expr ast.Expr, typ *ResolvedType, scope *Scope) {
	if typ != nil && (typ.Kind == TypeQueryBuilder || a.isBareTypeTestSubject(expr, scope)) {
		a.addError(expr.GetPos(), "expected a value before 'is' / 'is' 左侧需要一个值")
	}
}

func (a *Analyzer) resolveTypeTestName(name string, pos token.Position) *ResolvedType {
	if a.types[name] == nil {
		a.addErrorWithSuggestion(pos, unknownTypeError, name, "unknown type after 'is': '%s' / 'is' 右侧类型 '%s' 未定义", name, name)
		return nil
	}
	return a.resolveNamedType(&ast.TypeRef{Name: name}, pos, 0)
}

func (a *Analyzer) checkWhenTypePattern(expression *ast.WhenExpr, name string, subject *ResolvedType, scope *Scope) {
	if expression.Subject == nil {
		a.addError(expression.Pos, "an 'is' pattern requires a when subject / 'is' 模式需要 when 主体")
		return
	}
	if subject == nil || subject.Kind == TypeSealed {
		return
	}
	if isNullType(subject) {
		a.resolveNamedType(&ast.TypeRef{Name: name}, expression.Pos, 0)
		return
	}
	a.checkTypeTestValue(expression.Subject, subject, scope)
	a.resolveTypeTestName(name, expression.Pos)
}

// Normal type registration also defines the root-scope symbol; child scopes retain that root.
// Keep the missing-symbol fallback for inconsistent analyzer state.
func (a *Analyzer) isBareTypeTestSubject(expr ast.Expr, scope *Scope) bool {
	name, ok := expr.(*ast.Ident)
	if !ok {
		return false
	}
	symbol := scope.Lookup(name.Name)
	if symbol == nil {
		return a.types[name.Name] != nil
	}
	switch symbol.Kind {
	case SymModel, SymType, SymInterface, SymSealed:
		return true
	default:
		return false
	}
}

// ========== Pass 2: Resolve Inheritance ==========

func (a *Analyzer) resolveInheritance(file *ast.File) bool {
	hasInheritance := false
	for _, m := range file.Models {
		if len(m.Parents) == 0 {
			continue
		}
		hasInheritance = true
		typ := a.types[m.Name]
		if typ == nil || a.rejectedTypeDeclarations[typeDeclarationKey{model: m}] {
			continue
		}
		for _, parentName := range m.Parents {
			parent, ok := a.types[parentName]
			if !ok {
				a.addErrorWithSuggestion(m.Pos, unknownTypeError, parentName, "type '%s' not found / 类型 '%s' 未找到", parentName, parentName)
				continue
			}
			if a.isBuiltinIdentityDataType(parent) {
				a.reportIdentityDataType(m.Pos)
				continue
			}
			if parent.Kind == TypeSealed {
				a.addError(m.Pos, "model '%s' cannot inherit sealed type '%s' / 模型 '%s' 不能继承密封类型 '%s'", m.Name, parentName, m.Name, parentName)
				continue
			}
			typ.Parents = append(typ.Parents, parent)
		}
	}
	return hasInheritance
}

func (a *Analyzer) checkInheritanceCycles(files []*ast.File) {
	var states map[*ResolvedType]uint8
	for _, file := range files {
		for _, model := range file.Models {
			typ := a.types[model.Name]
			if typ == nil || len(typ.Parents) == 0 {
				continue
			}
			if states == nil {
				states = make(map[*ResolvedType]uint8)
			}
			a.checkInheritanceType(typ, states)
		}
	}
}

func (a *Analyzer) checkInheritanceType(typ *ResolvedType, states map[*ResolvedType]uint8) {
	if states[typ] != 0 {
		return
	}
	states[typ] = 1
	parents := typ.Parents[:0]
	for _, parent := range typ.Parents {
		if states[parent] == 1 {
			a.addError(typ.Pos, "inheritance cycle: '%s' inherits '%s' / 继承循环：'%s' 继承 '%s'", typ.Name, parent.Name, typ.Name, parent.Name)
			continue // Keep later diagnostic passes safe; the source AST is unchanged.
		}
		a.checkInheritanceType(parent, states)
		parents = append(parents, parent)
	}
	typ.Parents = parents
	states[typ] = 2
}

// ========== Pass 3: Resolve Fields ==========

func (a *Analyzer) resolveFields(file *ast.File) {
	a.resolveModelFields(file)
	a.resolveInterfaceFields(file)
	a.resolveTypeFields(file)
	a.resolveSealedFields(file)
	a.resolveEventTypes(file)
	a.resolveErrorTypes(file)
	a.resolveApiTypes(file)
	a.resolveFnTypes(file)
}

func (a *Analyzer) resolveSealedFields(file *ast.File) {
	for _, declaration := range file.Sealeds {
		typ := a.types[declaration.Name]
		if typ == nil || typ.Kind != TypeSealed || typ.Pos != declaration.Pos {
			continue
		}
		for _, variant := range typ.Variants {
			if variant.source == nil {
				continue
			}
			a.checkSealedPayloadParameters(variant.source.Fields)
			a.resolveParameterTypes("sealed variant", variant.Name, variant.source.Fields, 0, func(index int, resolved *ResolvedType) {
				field := variant.Fields[index]
				if resolved.Kind == TypeInterface || resolved.Kind == TypeTuple {
					a.addError(field.Pos, "sealed payload field '%s' requires a concrete data representation, got '%s' / 密封载荷字段 '%s' 必须具有具体数据表示，实际为 '%s'", field.Name, formatResolvedType(resolved), field.Name, formatResolvedType(resolved))
				}
				field.Type = resolved
				field.Nullable = resolved != nil && resolved.Nullable
				field.HasDefault = variant.source.Fields[index].Default != nil
			})
		}
	}
}

func (a *Analyzer) resolveErrorTypes(file *ast.File) {
	for _, declaration := range file.Errors {
		a.validateCallableParameters("error", declaration.Name, declaration.Fields)
	}
}

func (a *Analyzer) resolveEventTypes(file *ast.File) {
	for _, event := range file.Events {
		seen := make(map[string]bool, len(event.Params))
		for _, param := range event.Params {
			if seen[param.Name] {
				a.addError(param.Pos, "duplicate parameter '%s' in event '%s' / 事件 '%s' 中参数 '%s' 重复", param.Name, event.Name, event.Name, param.Name)
				continue
			}
			seen[param.Name] = true
			resolved := a.resolveWireTypeRef(param.Type, param.Pos)
			if resolved == nil || resolved.Kind == TypeUnknown {
				continue
			}
			a.validateParameterDefault(param, resolved)
			if param.Type.IsList && param.Type.Nullable {
				a.addError(param.Pos, "event parameter '%s.%s' cannot be a nullable list / 事件参数 '%s.%s' 不能是可空列表", event.Name, param.Name, event.Name, param.Name)
			}
			// Model references receive a path-aware snapshot diagnostic after all
			// declarations have resolved, including references nested in types.
			if resolved.Kind != TypeModel && !isEventWireKind(resolved.Kind) {
				a.addError(param.Pos, "event parameter '%s.%s' has unsupported wire type '%s' / 事件参数 '%s.%s' 使用了不支持的传输类型 '%s'",
					event.Name, param.Name, formatTypeRef(param.Type), event.Name, param.Name, formatTypeRef(param.Type))
			}
		}
	}
}

func (a *Analyzer) resolveModelFields(file *ast.File) {
	for _, m := range file.Models {
		typ := a.types[m.Name]
		if typ == nil || a.rejectedTypeDeclarations[typeDeclarationKey{model: m}] {
			continue
		}
		typ.managedTimestamps = inferred.ManagedTimestampName(m, "createdAt") != ""
		if typ.Fields == nil {
			typ.Fields = make(map[string]*FieldInfo, len(m.Fields))
		}
		fields := make([]FieldInfo, len(m.Fields))
		for index, field := range m.Fields {
			resolved := &fields[index]
			a.fillFieldDecl(field, resolved, true)
			a.validateStoredField(m.Name, field, resolved, false)
			a.registerDeclaredField(typ, resolved, "model", "模型")
		}
		a.validatePrimaryKeyFields(m)
		a.checkDirectives(m.Directives, OnModel)
		a.checkModelAuthOwnership(m)

	}
}

// Value and abstract declarations have no database relation or column mapping.
func (a *Analyzer) validateStoredField(owner string, field *ast.FieldDecl, resolved *FieldInfo, projection bool) {
	if field.Computed != nil {
		return
	}
	if field.Type != nil && len(field.Type.Tuple) != 0 {
		a.addError(field.Type.Pos, "polymorphic type has no database mapping for stored field '%s.%s'. Store the target kind and primary key explicitly / 持久化字段没有多态类型映射，请分别存储目标种类和主键", owner, field.Name)
		return
	}
	if resolved == nil || resolved.Type == nil {
		return
	}
	switch resolved.Type.Kind {
	case TypeModel:
		for _, directive := range field.Directives {
			switch directive.Name {
			case "index", "unique", "sortable", "brin", "search":
				a.addError(directive.Pos, "@%s cannot be applied to relation '%s.%s', use its stored key / 关系字段没有独立列，请在实际存储的关联键上声明", directive.Name, owner, field.Name)
			}
		}
	case TypeCustom, TypeInterface, TypeSealed:
		a.addError(field.Pos, "type '%s' has no database mapping for stored field '%s.%s'", resolved.Type.Name, owner, field.Name)
	default:
		a.validateColumnDirectives(owner, field, projection)
	}
}

func (a *Analyzer) validateColumnDirectives(owner string, field *ast.FieldDecl, projection bool) {
	for _, directive := range field.Directives {
		switch directive.Name {
		case "index", "unique", "brin":
			if projection {
				a.addError(directive.Pos, "@%s cannot be declared on extend field '%s.%s'. Put it on the stored field in the owning model / 请在所属模型的持久化字段上声明该注解", directive.Name, owner, field.Name)
			}
		case "length":
			a.addError(directive.Pos, "@length has no effect on a stored column, use String @varchar(n) in the owning model / @length 对持久化列无效，请在所属模型使用 String @varchar(n) 声明限长文本列")
		case "uuid":
			a.addError(directive.Pos, "@uuid has no effect on a stored column, use the UUID type in the owning model / @uuid 对持久化列无效，请在所属模型使用 UUID 类型")
		}
	}
}

// List and create need no row identity. Other generated CRUD operations address
// a row by key and must never assume a column named "id" is unique.
func crudNeedsKey(model *ast.ModelDecl, directive *ast.Directive) bool {
	if inferred.DeclaredPrimaryKeyField(model.Fields) != nil {
		return false
	}
	if len(directive.Args) == 0 {
		return true
	}
	for _, op := range model.CRUDOperations() {
		switch op {
		case "get", "update", "delete", "deleteMany":
			return true
		}
	}
	return false
}

type createHandler struct{ module, name string }

// A bodyless declaration still uses the generated handler. A function with
// the same name as an API can shadow its symbol without replacing its route.
func (a *Analyzer) collectCreateHandlerOverrides(files []*ast.File, overrides map[createHandler]bool) {
	for _, file := range files {
		for _, api := range file.APIs {
			if strings.HasPrefix(api.Name, "create") && !inferred.IsNameDerivedDeclaration(api) {
				overrides[createHandler{a.fileModule(file.Name), api.Name}] = true
			}
		}
	}
}

func (a *Analyzer) validateModelCRUD(fileName string, model *ast.ModelDecl, d *ast.Directive, overrides map[createHandler]bool) {
	if crudNeedsKey(model, d) {
		a.addError(d.Pos, "@crud requires a declared primary key (@id or @serial) for get, update, delete and deleteMany / 生成按主键读写的接口需要声明 @id 或 @serial 主键")
	}
	if a.columnChecks&checkInternalColumns == 0 {
		return
	}
	route := ast.CRUDAPIName(model.Name, "create")
	if !overrides[createHandler{a.fileModule(fileName), route}] && model.CRUDOperationForAPI(route) == "create" {
		a.warnInternalCreateFields(d.Pos, a.types[model.Name])
	}
}

// Validate the effective model after inheritance and implicit fields are known.
func (a *Analyzer) validateModelConstraints(fileName string, model *ast.ModelDecl, overrides map[createHandler]bool) {
	for i, d := range model.Directives {
		if d.Name == "crud" {
			a.validateModelCRUD(fileName, model, d, overrides)
			continue
		}
		if d.Name != "index" && d.Name != "unique" {
			continue
		}
		fields := d.IndexFields()
		if len(fields) == 0 {
			a.addError(d.Pos, "model @index needs a non-empty fields list, e.g. @index(fields: [ownerId, status]) / 模型索引需要非空字段列表")
			continue
		}
		seen := make(map[string]struct{}, len(fields))
		for _, item := range fields {
			name := ast.IndexFieldName(item)
			if name == "" {
				a.addError(item.GetPos(), "@%s expects a field name / 索引列必须为字段名", d.Name)
				continue
			}
			field := a.types[model.Name].LookupField(name)
			if field == nil || field.IsMethod || field.Computed || field.Type == nil || field.Type.Kind == TypeModel {
				a.addError(item.GetPos(), "@%s requires a persisted column for '%s.%s' / 索引必须引用实际存储的列", d.Name, model.Name, name)
				continue
			}
			if d.Name == "unique" && field.Type.IsList {
				a.addError(item.GetPos(), "@unique cannot be used on list field '%s.%s' / 唯一约束不支持列表字段", model.Name, name)
				continue
			}
			if a.rejectEncryptedColumn(field, item.GetPos(), "database index") {
				continue
			}
			if _, duplicate := seen[name]; duplicate {
				a.addError(item.GetPos(), "duplicate @%s field '%s.%s' / 索引字段重复", d.Name, model.Name, name)
			}
			seen[name] = struct{}{}
		}
		if d.Name == "unique" && len(seen) == len(fields) && hasUniqueSet(model.Directives[:i], seen) {
			a.addError(d.Pos, "duplicate @unique constraint on '%s' / 同一组字段只能声明一次联合唯一约束", model.Name)
		}
	}
}

// Order matters for the backing index, but not for uniqueness.
func hasUniqueSet(previous []*ast.Directive, columns map[string]struct{}) bool {
next:
	for _, d := range previous {
		if d.Name != "unique" {
			continue
		}
		fields := d.IndexFields()
		if len(fields) != len(columns) {
			continue
		}
		for _, item := range fields {
			if _, found := columns[ast.IndexFieldName(item)]; !found {
				continue next
			}
		}
		return true
	}
	return false
}

// Validate effective fields after inheritance and local overrides are resolved.
func (a *Analyzer) validateInheritedStoredFields(model *ast.ModelDecl) {
	if len(model.Parents) == 0 {
		return
	}
	for _, field := range model.Fields {
		if field.Type != nil {
			a.validateStoredField(model.Name, field, &FieldInfo{Type: a.types[field.Type.Name]}, false)
		}
	}
}

func (a *Analyzer) validatePrimaryKeyFields(model *ast.ModelDecl) {
	var first *ast.FieldDecl
	for _, field := range model.Fields {
		primary, serial, automatic := inferred.ColumnKeyDirectives(field.Directives)
		if serial || (automatic && field.Type != nil && field.Type.Name == "Int") {
			a.validateGeneratedInteger(model.Name, field)
		}
		if !primary {
			continue
		}
		if field.Type == nil || field.Type.Nullable || field.Type.IsList || !isPrimaryKeyType(field.Type.Name) {
			typeName := "unknown"
			if field.Type != nil {
				typeName = field.Type.Name
				if field.Type.IsList {
					typeName = "[" + typeName + "]"
				}
				if field.Type.Nullable {
					typeName += "?"
				}
			}
			a.addError(field.Pos, "@id field '%s.%s' must be a non-null Int, String, or UUID, got '%s' / @id 字段 '%s.%s' 必须是非空 Int、String 或 UUID，实际为 '%s'",
				model.Name, field.Name, typeName, model.Name, field.Name, typeName)
		}
		if first == nil {
			first = field
			continue
		}
		a.addError(field.Pos, "model '%s' has multiple @id or @serial fields ('%s' and '%s') / 模型 '%s' 有多个 @id 或 @serial 主键字段（'%s' 和 '%s'）",
			model.Name, first.Name, field.Name, model.Name, first.Name, field.Name)
	}
}

func (a *Analyzer) validateGeneratedInteger(model string, field *ast.FieldDecl) {
	if field.Type == nil || field.Type.Name != "Int" || field.Type.Nullable || field.Type.IsList || field.Default != nil {
		a.addError(field.Pos, "database-generated field '%s.%s' requires a non-null Int without a default / 数据库自增字段 '%s.%s' 必须为非空 Int 且不能声明默认值",
			model, field.Name, model, field.Name)
	}
	if hasModelDirective(field.Directives, "beforeSave") {
		a.addError(field.Pos, "@beforeSave cannot run on a database-generated integer '%s.%s' / 数据库自增整数字段 '%s.%s' 无法执行 @beforeSave",
			model, field.Name, model, field.Name)
	}
	if hasModelDirective(field.Directives, "range") {
		a.addError(field.Pos, "@range cannot check a database-generated integer '%s.%s' / 无法在写入前对数据库自增整数字段 '%s.%s' 检查范围",
			model, field.Name, model, field.Name)
	}
}

func isPrimaryKeyType(name string) bool {
	return inferred.RelationKeyType(name)
}

func (a *Analyzer) validateComputedFields(files []*ast.File) {
	if !hasComputedFields(files) {
		return
	}
	models := make(map[string]*ast.ModelDecl)
	modelModules := make(map[string]string)
	for _, file := range inferred.ExpandedFiles(files) {
		for _, model := range file.Models {
			models[model.Name] = model
			modelModules[model.Name] = a.fileModule(file.Name)
		}
	}
	// A model aggregate may refer to inherited columns. Only validate it at
	// its declaration, not on inherited properties with interface getters.
	for _, file := range files {
		for _, model := range file.Models {
			for _, field := range model.Fields {
				if field.Computed != nil {
					a.validateComputedField(models[model.Name], field, models, modelModules)
				}
			}
		}
	}
}

func hasComputedFields(files []*ast.File) bool {
	for _, file := range files {
		for _, model := range file.Models {
			for _, field := range model.Fields {
				if field.Computed != nil {
					return true
				}
			}
		}
	}
	return false
}

func (a *Analyzer) validateComputedField(model *ast.ModelDecl, field *ast.FieldDecl, models map[string]*ast.ModelDecl, modelModules map[string]string) {
	var aggregate *ast.Directive
	for _, directive := range field.Computed.Directives {
		if !isComputedAggregateDirective(directive.Name) {
			continue
		}
		if aggregate != nil {
			a.addError(directive.Pos,
				"computed field '%s.%s' must declare exactly one aggregate / 计算字段 '%s.%s' 只能声明一个聚合",
				model.Name, field.Name, model.Name, field.Name)
			return
		}
		aggregate = directive
	}
	if aggregate == nil {
		a.addError(field.Pos,
			"computed field '%s.%s' must declare exactly one aggregate / 计算字段 '%s.%s' 必须声明且只能声明一个聚合",
			model.Name, field.Name, model.Name, field.Name)
		return
	}
	if field.Computed.Body != nil {
		a.addError(field.Pos,
			"aggregate computed field '%s.%s' cannot also declare a body / 聚合计算字段 '%s.%s' 不能同时声明函数体",
			model.Name, field.Name, model.Name, field.Name)
		return
	}
	relationName, targetName, ok := computedAggregateTarget(aggregate)
	if !ok {
		a.addError(aggregate.Pos,
			"@%s requires a list relation%s / @%s 需要一个列表关系%s",
			aggregate.Name, computedAggregateTargetSuffix(aggregate.Name),
			aggregate.Name, computedAggregateTargetSuffix(aggregate.Name))
		return
	}
	relation := findModelField(model, relationName)
	if relation == nil || relation.Computed != nil || relation.Type == nil || !relation.Type.IsList || models[relation.Type.Name] == nil {
		a.addError(aggregate.Pos,
			"@%s target '%s' must be a list relation / @%s 目标 '%s' 必须是列表关系",
			aggregate.Name, relationName, aggregate.Name, relationName)
		return
	}
	if hasModelDirective(relation.Directives, "via") {
		a.addError(aggregate.Pos, "cannot aggregate over @via '%s.%s'; use the direct relation / 无法直接聚合 @via 字段，请指定原始关联", model.Name, relationName)
		return
	}
	targetModel := models[relation.Type.Name]
	if modelModules[model.Name] != modelModules[targetModel.Name] {
		a.addError(aggregate.Pos,
			"computed aggregate relation '%s.%s' must be stored in the same module / 计算聚合关系 '%s.%s' 必须存储在同一模块",
			model.Name, relationName, model.Name, relationName)
		return
	}
	if !a.validateComputedRelationKeys(model, relation, targetModel) {
		return
	}
	if aggregate.Name == "count" {
		a.validateComputedAggregateResult(model, field, aggregate.Name, "Int", "")
		return
	}
	targetField := findModelField(targetModel, targetName)
	if targetField == nil || targetField.Type == nil || targetField.Computed != nil {
		a.addError(aggregate.Pos,
			"aggregate target field '%s.%s' does not exist / 聚合目标字段 '%s.%s' 不存在",
			targetModel.Name, targetName, targetModel.Name, targetName)
		return
	}
	if targetField.Type.IsList || !isAggregateNumericType(targetField.Type.Name) {
		a.addError(aggregate.Pos,
			"@%s target field '%s.%s' must be numeric / @%s 目标字段 '%s.%s' 必须是数值类型",
			aggregate.Name, targetModel.Name, targetName, aggregate.Name, targetModel.Name, targetName)
		return
	}
	want := targetField.Type.Name
	if aggregate.Name == "avg" && want != "Decimal" {
		want = "Float"
	}
	a.validateComputedAggregateResult(model, field, aggregate.Name, want, targetField.Type.Name)
}

func (a *Analyzer) validateComputedRelationKeys(model *ast.ModelDecl, relation *ast.FieldDecl, target *ast.ModelDecl) bool {
	localName, remoteName := computedRelationKeyNames(model, relation)
	local := findModelField(model, localName)
	if !validComputedKey(local, false) {
		a.addError(relation.Pos,
			"computed relation '%s.%s' local key '%s.%s' must be a non-null Int, String, or UUID / 计算关系 '%s.%s' 的本地键 '%s.%s' 必须是非空 Int、String 或 UUID",
			model.Name, relation.Name, model.Name, localName, model.Name, relation.Name, model.Name, localName)
		return false
	}
	remote := findModelField(target, remoteName)
	if remote == nil {
		a.addError(relation.Pos,
			"computed relation '%s.%s' remote key '%s.%s' does not exist / 计算关系 '%s.%s' 的远端键 '%s.%s' 不存在",
			model.Name, relation.Name, target.Name, remoteName, model.Name, relation.Name, target.Name, remoteName)
		return false
	}
	if a.columnChecks&checkEncryptedColumns != 0 && (hasModelDirective(local.Directives, "encrypt") || hasModelDirective(remote.Directives, "encrypt")) {
		a.addError(relation.Pos, "@encrypt fields cannot be used as computed relation keys / @encrypt 字段不能用作计算关系的连接键")
		return false
	}
	if !validComputedKey(remote, true) || local.Type.Name != remote.Type.Name {
		a.addError(relation.Pos,
			"computed relation '%s.%s' key types must match (%s.%s: %s, %s.%s: %s) / 计算关系 '%s.%s' 的键类型必须一致",
			model.Name, relation.Name, model.Name, localName, local.Type.Name, target.Name, remoteName, computedFieldTypeName(remote), model.Name, relation.Name)
		return false
	}
	return true
}

func computedRelationKeyNames(model *ast.ModelDecl, relation *ast.FieldDecl) (local, remote string) {
	directive, _ := findAPIDirective(relation.Directives, "by")
	if from, to := directive.ByFields(); from != nil {
		return from.Name, to.Name
	}
	local = computedModelPrimaryKeyName(model)
	return local, inferred.ForeignKeyName(model.Name, local)
}

func computedModelPrimaryKeyName(model *ast.ModelDecl) string { return inferred.PrimaryKeyName(model) }

func validComputedKey(field *ast.FieldDecl, nullableAllowed bool) bool {
	return field != nil && field.Type != nil && field.Computed == nil && !field.Type.IsList &&
		(nullableAllowed || !field.Type.Nullable) && isPrimaryKeyType(field.Type.Name)
}

func computedFieldTypeName(field *ast.FieldDecl) string {
	if field == nil || field.Type == nil {
		return "unknown"
	}
	return field.Type.Name
}

func (a *Analyzer) validateComputedAggregateResult(model *ast.ModelDecl, field *ast.FieldDecl, function, want, targetType string) {
	if field.Type != nil && !field.Type.Nullable && !field.Type.IsList && field.Type.Name == want {
		return
	}
	if function == "sum" || function == "min" || function == "max" {
		a.addError(field.Pos,
			"@%s computed field '%s.%s' must match target type %s / @%s 计算字段 '%s.%s' 必须与目标类型 %s 一致",
			function, model.Name, field.Name, targetType, function, model.Name, field.Name, targetType)
		return
	}
	a.addError(field.Pos,
		"@%s computed field '%s.%s' must have type %s / @%s 计算字段 '%s.%s' 必须是 %s 类型",
		function, model.Name, field.Name, want, function, model.Name, field.Name, want)
}

func isComputedAggregateDirective(name string) bool {
	switch name {
	case "count", "sum", "avg", "min", "max":
		return true
	default:
		return false
	}
}

func computedAggregateTarget(directive *ast.Directive) (relation, field string, ok bool) {
	if len(directive.Args) != 1 {
		return "", "", false
	}
	switch target := directive.Args[0].Value.(type) {
	case *ast.Ident:
		return target.Name, "", directive.Name == "count"
	case *ast.MemberExpr:
		owner, ownerOK := target.Object.(*ast.Ident)
		if !ownerOK || directive.Name == "count" {
			return "", "", false
		}
		return owner.Name, target.Field, true
	default:
		return "", "", false
	}
}

func computedAggregateTargetSuffix(function string) string {
	if function == "count" {
		return " such as @count(posts) / 例如 @count(posts)"
	}
	return " and numeric field such as @" + function + "(posts.amount) / 以及数值字段，例如 @" + function + "(posts.amount)"
}

func findModelField(model *ast.ModelDecl, name string) *ast.FieldDecl {
	return inferred.FieldByName(model.Fields, name)
}

func isAggregateNumericType(name string) bool {
	return name == "Int" || name == "Float" || name == "Decimal"
}

func (a *Analyzer) resolveInterfaceFields(file *ast.File) {
	for _, i := range file.Interfaces {
		typ := a.types[i.Name]
		if typ == nil || a.rejectedTypeDeclarations[typeDeclarationKey{contract: i}] {
			continue
		}
		if typ.Fields == nil {
			typ.Fields = make(map[string]*FieldInfo)
		}
		for _, f := range i.Fields {
			fi := a.resolveFieldDecl(f)
			if fi != nil {
				a.registerDeclaredField(typ, fi, "interface", "接口")
			}
		}
	}
}

func (a *Analyzer) resolveTypeFields(file *ast.File) {
	for _, t := range file.Types {
		typ := a.types[t.Name]
		if typ == nil || a.rejectedTypeDeclarations[typeDeclarationKey{valueType: t}] {
			continue
		}
		if typ.Fields == nil {
			typ.Fields = make(map[string]*FieldInfo)
		}
		previous := a.activeType
		a.checkTypeParameters(t)
		a.activeType = t
		for _, f := range t.Fields {
			fi := a.resolveFieldDecl(f)
			if fi != nil {
				a.registerDeclaredField(typ, fi, "type", "类型")
			}
		}
		a.activeType = previous
	}
}

// Check raw declaration names without treating an inherited field as a local duplicate.
func (a *Analyzer) registerDeclaredField(owner *ResolvedType, field *FieldInfo, kind, localizedKind string) bool {
	if _, exists := owner.Fields[field.Name]; exists {
		a.addError(field.Pos, "duplicate field '%s' in %s '%s' / %s '%s' 中字段 '%s' 重复",
			field.Name, kind, owner.Name, localizedKind, owner.Name, field.Name)
		return false
	}
	owner.Fields[field.Name] = field
	return true
}

func (a *Analyzer) resolveApiTypes(file *ast.File) {
	for _, api := range file.APIs {
		sym := a.scope.Lookup(api.Name)
		if sym == nil {
			continue
		}
		if api.Body != nil && api.ReturnType == nil {
			a.addError(api.Pos, "API with a body must declare a return type")
		}
		retType := a.resolveWireTypeRef(api.ReturnType, api.Pos)
		if sym.Kind == SymFn || sym.Kind == SymType {
			if api.Body != nil {
				if a.apiBodyReturns == nil {
					a.apiBodyReturns = make(map[*ast.ApiDecl]*ResolvedType)
				}
				a.apiBodyReturns[api] = retType
			}
		} else {
			sym.Type = retType
		}
		if api.ReturnType != nil && api.ReturnType.Name == "Result" {
			a.addError(api.ReturnType.Pos, "API return types must be response values, not Result<T> / API 返回类型必须是响应值，不能是 Result<T>")
		}

		a.validateAPIParameters(api)
		a.checkDirectives(api.Directives, OnApi)
		a.checkAuthOwnership(api.Directives, api.Params)
		a.validatePaginateAPI(api)
		a.validateStreamAPI(api)
		a.validateNativeReturnType(api)
	}
}

func (a *Analyzer) validateAPIParameters(api *ast.ApiDecl) {
	a.validateCallableParameters("API", api.Name, api.Params)
	for _, param := range api.Params {
		if param.Spread {
			a.addError(param.Pos, "API parameter '%s' cannot be variadic; use [%s] / API 参数 '%s' 不能是不定参数，请使用 [%s]", param.Name, param.Type.Name, param.Name, param.Type.Name)
		}
	}
}

func (a *Analyzer) validateCallableParameters(kind, name string, params []*ast.ParamDecl) {
	a.validateCallableParametersInContext(kind, name, params, 0)
}

func (a *Analyzer) validateCallableParametersInContext(kind, name string, params []*ast.ParamDecl, context typeContext) {
	a.resolveParameterTypes(kind, name, params, context, nil)
}

func (a *Analyzer) resolveParameterTypes(kind, name string, params []*ast.ParamDecl, context typeContext, assign func(int, *ResolvedType)) {
	var seen map[string]bool
	if len(params) > 1 {
		seen = make(map[string]bool, len(params))
	}
	for index, param := range params {
		expected := a.resolveTypeRefInContext(param.Type, param.Pos, context)
		if seen != nil {
			if seen[param.Name] {
				a.addError(param.Pos, "duplicate parameter '%s' in %s '%s' / %s '%s' 中参数 '%s' 重复", param.Name, kind, name, kind, name, param.Name)
			} else {
				seen[param.Name] = true
			}
		}
		a.validateParameterDefault(param, expected)
		if assign != nil {
			assign(index, expected)
		}
	}
}

func (a *Analyzer) validateParameterDefault(param *ast.ParamDecl, expected *ResolvedType) {
	a.validateDefaultValue(param.Default, expected, param.Name, "parameter", "参数")
}

func (a *Analyzer) validateDefaultValue(value ast.Expr, expected *ResolvedType, name, kind, localizedKind string) {
	if value == nil {
		return
	}
	actual, constant := a.parameterDefaultType(value)
	if !constant {
		if kind == "field" {
			a.checkNumericLiteralTree(value)
		}
		a.addError(value.GetPos(), "default value for %s '%s' must be a compile-time constant / %s '%s' 的默认值必须是编译期常量", kind, name, localizedKind, name)
		return
	}
	if actual != nil && !isTypeAssignable(expected, actual) {
		a.addError(value.GetPos(), "default value for %s '%s' expects '%s', got '%s' / %s '%s' 的默认值需要 '%s'，实际得到 '%s'", kind, name, formatResolvedType(expected), formatDefaultValueType(actual), localizedKind, name, formatResolvedType(expected), formatDefaultValueType(actual))
	}
}

func (a *Analyzer) parameterDefaultType(expr ast.Expr) (*ResolvedType, bool) {
	switch value := expr.(type) {
	case *ast.Literal:
		return a.literalType(value), true
	case *ast.UnaryExpr:
		if literal, ok := signedIntegralLiteral(value); ok {
			return a.integralLiteralType(literal, true), true
		}
		literal, ok := value.Value.(*ast.Literal)
		if ok && (value.Op == "+" || value.Op == "-") && (literal.Kind == token.Int || literal.Kind == token.Float || literal.Kind == token.Duration) {
			return a.literalType(literal), true
		}
	case *ast.MemberExpr:
		owner, ok := value.Object.(*ast.Ident)
		if !ok {
			return nil, false
		}
		typ := a.types[owner.Name]
		if typ != nil && typ.Kind == TypeEnum && stringInSlice(value.Field, typ.EnumValues) {
			return typ, true
		}
	}
	return nil, false
}

func formatDefaultValueType(typ *ResolvedType) string {
	if typ.Kind == TypeUnknown && typ.Name == "null" {
		return "null"
	}
	return formatResolvedType(typ)
}

func (a *Analyzer) validatePaginateAPI(api *ast.ApiDecl) {
	paginate, count := findAPIDirective(api.Directives, "paginate")
	if paginate == nil {
		return
	}
	if count > 1 {
		a.addError(paginate.Pos, "@paginate may only be declared once / @paginate 只能声明一次")
	}
	if api.ReturnType == nil || !api.ReturnType.IsList || api.ReturnType.Nullable {
		a.addError(api.Pos, "@paginate API must return a non-nullable list / @paginate API 必须返回非空列表")
	} else if typ := a.types[api.ReturnType.Name]; typ == nil || typ.Kind != TypeModel {
		a.addError(api.ReturnType.Pos, "@paginate API must return a model list / @paginate API 必须返回模型列表")
	}
	if native, _ := findAPIDirective(api.Directives, "native"); native != nil {
		a.addError(native.Pos, "@paginate cannot be combined with @native / @paginate 不能与 @native 组合使用")
	}
	for _, param := range api.Params {
		if inferred.IsPaginationParameter(param.Name) {
			a.addError(param.Pos, "@paginate automatically injects '%s'; remove the declared parameter / @paginate 会自动注入 '%s'，请删除显式参数", param.Name, param.Name)
		}
	}
}

func (a *Analyzer) validateStreamAPI(api *ast.ApiDecl) {
	stream, count := findAPIDirective(api.Directives, "stream")
	if stream == nil {
		return
	}
	if count > 1 {
		a.addError(stream.Pos, "@stream may only be declared once / @stream 只能声明一次")
	}
	if api.ReturnType == nil {
		a.addError(api.Pos, "@stream API must declare a return type / @stream API 必须声明返回类型")
	}
	for _, incompatible := range []string{"cache", "paginate", "scope"} {
		if directive, _ := findAPIDirective(api.Directives, incompatible); directive != nil {
			a.addError(directive.Pos, "@stream cannot be combined with @%s / @stream 不能与 @%s 组合使用", incompatible, incompatible)
		}
	}

	native, _ := findAPIDirective(api.Directives, "native")
	if native != nil && api.Body != nil {
		a.addError(api.Body.Pos, "@native @stream API cannot declare a Luxo matcher body / @native @stream API 不能声明 Luxo 匹配器主体")
	}
	if len(stream.Args) == 0 {
		if native == nil {
			a.addError(stream.Pos, "@stream without an event source requires @native / 没有事件源的 @stream 必须使用 @native")
		}
		return
	}

	ident, ok := stream.Args[0].Value.(*ast.Ident)
	if !ok || ident.Name == "" {
		a.addError(stream.Pos, "@stream event source must be an event identifier / @stream 事件源必须是事件标识符")
		return
	}
	event := a.findEvent(ident.Name)
	if event == nil {
		a.addError(stream.Pos, "@stream event '%s' does not exist / @stream 事件 '%s' 不存在", ident.Name, ident.Name)
		return
	}
	if api.ReturnType != nil {
		matches := 0
		for _, param := range event.Params {
			if sameTypeRefExact(param.Type, api.ReturnType) {
				matches++
			}
		}
		if matches != 1 {
			a.addError(stream.Pos, "@stream event '%s' must contain exactly one payload parameter of type '%s', got %d / @stream 事件 '%s' 必须包含且仅包含一个 '%s' 类型的载荷参数，实际为 %d 个",
				ident.Name, formatTypeRef(api.ReturnType), matches, ident.Name, formatTypeRef(api.ReturnType), matches)
		}
	}
	if native == nil {
		a.validateGeneratedStreamMatcher(api, event)
	}
}

func findAPIDirective(directives []*ast.Directive, name string) (*ast.Directive, int) {
	var found *ast.Directive
	count := 0
	for _, directive := range directives {
		if directive.Name == name {
			if found == nil {
				found = directive
			}
			count++
		}
	}
	return found, count
}

// Declaration collection indexes every event before lookup; a nil index implies no source events.
// Keep the source scan for incomplete setup.
func (a *Analyzer) findEvent(name string) *ast.EventDecl {
	if a.events != nil {
		return a.events[name]
	}
	for _, file := range a.files {
		for _, event := range file.Events {
			if event.Name == name {
				return event
			}
		}
	}
	return nil
}

func sameTypeRefExact(left, right *ast.TypeRef) bool {
	if left == nil || right == nil {
		return left == right
	}
	if left.Name != right.Name || left.Nullable != right.Nullable || left.IsList != right.IsList || len(left.TypeArgs) != len(right.TypeArgs) || len(left.Tuple) != len(right.Tuple) {
		return false
	}
	for i := range left.TypeArgs {
		if !sameTypeRefExact(left.TypeArgs[i], right.TypeArgs[i]) {
			return false
		}
	}
	for i := range left.Tuple {
		if !sameTypeRefExact(left.Tuple[i], right.Tuple[i]) {
			return false
		}
	}
	return true
}

func formatTypeRef(ref *ast.TypeRef) string {
	if ref == nil {
		return ""
	}
	if len(ref.TypeArgs) != 0 || len(ref.Tuple) != 0 {
		var result strings.Builder
		writeFormattedTypeRef(&result, ref)
		return result.String()
	}
	name := ref.Name
	if ref.IsList {
		name = "[" + name + "]"
	}
	if ref.Nullable {
		name += "?"
	}
	return name
}

// The wrapper rejects a nil root and parsed/cloned type components are non-nil.
// Retain the nil guard for incomplete metadata.
func writeFormattedTypeRef(result *strings.Builder, ref *ast.TypeRef) {
	if ref == nil {
		return
	}
	if ref.IsList {
		result.WriteByte('[')
	}
	if len(ref.Tuple) != 0 {
		writeFormattedTypeArguments(result, ref.Tuple, '(', ')')
	} else {
		result.WriteString(ref.Name)
		writeFormattedTypeArguments(result, ref.TypeArgs, '<', '>')
	}
	if ref.IsList {
		result.WriteByte(']')
	}
	if ref.Nullable {
		result.WriteByte('?')
	}
}

func writeFormattedTypeArguments(result *strings.Builder, arguments []*ast.TypeRef, start, end byte) {
	if len(arguments) == 0 {
		return
	}
	result.WriteByte(start)
	for index, argument := range arguments {
		if index != 0 {
			result.WriteByte(',')
		}
		writeFormattedTypeRef(result, argument)
	}
	result.WriteByte(end)
}

func (a *Analyzer) validateGeneratedStreamMatcher(api *ast.ApiDecl, event *ast.EventDecl) {
	if api.Body == nil {
		return
	}
	if len(api.Body.Stmts) != 1 {
		a.addError(api.Body.Pos, "@stream matcher body must contain exactly one boolean expression / @stream 匹配器主体必须且只能包含一个布尔表达式")
		return
	}
	exprStmt, ok := api.Body.Stmts[0].(*ast.ExprStmt)
	if !ok || exprStmt.Expr == nil {
		a.addError(api.Body.Pos, "@stream matcher body must contain exactly one boolean expression / @stream 匹配器主体必须且只能包含一个布尔表达式")
		return
	}

	eventParams := make(map[string]*ast.ParamDecl, len(event.Params))
	for _, param := range event.Params {
		eventParams[param.Name] = param
	}
	apiParams := make(map[string]*ast.ParamDecl, len(api.Params))
	for _, param := range api.Params {
		apiParams[param.Name] = param
	}
	reported := make(map[string]bool)
	ast.WalkExprs(api.Body, func(expr ast.Expr) {
		a.validateStreamMatcherExpr(expr, eventParams, apiParams, reported)
	})
}

func (a *Analyzer) validateStreamMatcherExpr(expr ast.Expr, eventParams, apiParams map[string]*ast.ParamDecl, reported map[string]bool) {
	switch value := expr.(type) {
	case *ast.Literal, *ast.UnaryExpr:
		return
	case *ast.BinaryExpr:
		if value.Op == "in" || value.Op == "is" {
			a.addError(value.Pos, "operator '%s' is not supported by generated @stream matchers; use @native / 生成的 @stream 匹配器不支持运算符 '%s'，请使用 @native", value.Op, value.Op)
		}
	case *ast.Ident:
		if param := apiParams[value.Name]; param != nil {
			a.validateStreamMatcherType(value.Pos, "parameter", value.Name, param.Type, reported)
		}
	case *ast.MemberExpr:
		ident, ok := value.Object.(*ast.Ident)
		if !ok {
			a.addError(value.Pos, "generated @stream matchers only support direct it.field, my.field, and enum member access / 生成的 @stream 匹配器仅支持直接访问 it.field、my.field 和枚举成员")
			return
		}
		if ident.Name == "it" {
			if param := eventParams[value.Field]; param != nil {
				a.validateStreamMatcherType(value.Pos, "event field", value.Field, param.Type, reported)
			}
			return
		}
		if ident.Name == "my" {
			return
		}
		if typ := a.types[ident.Name]; typ != nil && typ.Kind == TypeEnum {
			return
		}
		a.addError(value.Pos, "generated @stream matchers do not support member access on '%s'; use @native / 生成的 @stream 匹配器不支持访问 '%s' 的成员，请使用 @native", ident.Name, ident.Name)
	case *ast.CallExpr, *ast.ElvisExpr, *ast.WhenExpr, *ast.LambdaExpr, *ast.ListExpr, *ast.ObjectExpr, *ast.RangeExpr, *ast.TransactionExpr, *ast.YieldExpr, *ast.AsyncExpr, *ast.AwaitExpr:
		a.addError(expr.GetPos(), "expression is not supported by generated @stream matchers; use @native / 生成的 @stream 匹配器不支持该表达式，请使用 @native")
	}
}

func (a *Analyzer) validateStreamMatcherType(pos token.Position, source, name string, ref *ast.TypeRef, reported map[string]bool) {
	key := source + ":" + name
	if reported[key] {
		return
	}
	supported := ref != nil && !ref.IsList && !ref.Nullable
	if supported {
		switch ref.Name {
		case "Int", "Float", "String", "Boolean", "Duration", "UUID":
			return
		default:
			typ := a.types[ref.Name]
			if typ != nil && typ.Kind == TypeEnum {
				return
			}
		}
	}
	reported[key] = true
	typeName := formatTypeRef(ref)
	a.addError(pos, "%s '%s' of type '%s' cannot be used in a generated @stream matcher; use @native / %s '%s' 的类型 '%s' 不能用于生成的 @stream 匹配器，请使用 @native",
		source, name, typeName, source, name, typeName)
}

// extractActionPrefix extracts the rest after a valid action prefix.
func extractActionPrefix(name string) (string, bool) {
	for _, p := range []string{"list", "get", "count", "exists", "delete"} {
		if strings.HasPrefix(name, p) && len(name) > len(p) {
			return name[len(p):], true
		}
	}
	return "", false
}

// stripTopFirstPrefix strips Top10/First5 prefixes from list actions.
func stripTopFirstPrefix(rest string) string {
	if strings.HasPrefix(rest, "Top") || strings.HasPrefix(rest, "First") {
		i := 3
		if strings.HasPrefix(rest, "First") {
			i = 5
		}
		for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
			i++
		}
		return rest[i:]
	}
	return rest
}

// findModelInName finds the longest matching model name at the start of rest.
func (a *Analyzer) findModelInName(rest string) (string, *ResolvedType) {
	var bestName string
	var bestType *ResolvedType
	for mn, mt := range a.types {
		if mt.Kind != TypeModel {
			continue
		}
		plural := ast.PluralModelName(mn)
		if strings.HasPrefix(rest, plural) && len(plural) > len(bestName) {
			bestName = plural
			bestType = mt
		} else if strings.HasPrefix(rest, mn) && len(mn) > len(bestName) {
			bestName = mn
			bestType = mt
		}
	}
	return bestName, bestType
}

// validateNativeReturnType checks that @native APIs declare a return type.
func (a *Analyzer) validateNativeReturnType(api *ast.ApiDecl) {
	for _, d := range api.Directives {
		if d.Name != "native" {
			continue
		}
		if api.ReturnType == nil {
			a.addError(api.Pos, "@native API must declare a return type")
		}
		if api.Body != nil && !hasNamedDirective(api.Directives, "stream") {
			a.addError(api.Body.Pos, "@native API cannot declare a Luxo body / @native API 不能声明 Luxo 函数体")
		}
		return
	}
}

func (a *Analyzer) validateScopeDirective(api *ast.ApiDecl, typ *ResolvedType, previous *explicitScopeBinding) {
	single, valid := a.checkScopeArgumentShapes(api)
	if !valid {
		return
	}
	if hasNamedDirective(api.Directives, "native") {
		a.addError(api.Pos, "@scope cannot be applied to a native API. Add an explicit where filter in the implementation / @scope 不能用于 native API，请在实现中显式设置 where")
		return
	}
	if inferred.IsNameDerivedDeclaration(api) {
		return // The inferred endpoint validates against its actual query model.
	}
	if api.ReturnType == nil {
		a.addError(api.Pos, "@scope requires an explicit return type and a model query. Add an explicit where filter on the query / @scope 需要显式返回类型和模型查询，请在实际查询上设置 where")
		return
	}
	if typ == nil {
		return // The return type already has its own diagnostic.
	}
	scopedModel := a.boundScopedModel()
	owner := scopedModel
	if typ.Kind == TypeModel {
		owner = typ.Name
	}
	var window inferredScopeWindow
	if owner != "" {
		window = a.checkModelScopeNames(api, owner, single, previous)
	}
	if api.Body == nil || scopedModel == "" {
		if api.Body != nil && typ.Kind == TypeModel {
			before := len(a.errors)
			a.checkExplicitScopeUses(api, typ.Name, inferredScopeWindow{})
			if len(a.errors) != before {
				return
			}
		}
		a.addError(api.Pos, "@scope requires a directly scoped query with one identifiable model. Add an explicit where filter on the query / @scope 需要可确定模型的直接查询，请在实际查询上设置 where")
		return
	}
	a.checkExplicitScopeUses(api, scopedModel, window)
}

func (a *Analyzer) checkScopeArgumentShapes(api *ast.ApiDecl) (*ast.NamedArg, bool) {
	var single *ast.NamedArg
	count := 0
	valid := true
	for _, directive := range api.Directives {
		if directive.Name != "scope" {
			continue
		}
		if len(directive.Args) == 0 {
			a.addError(directive.Pos, "%s", inferred.ScopeNamesRequired)
			valid = false
		}
		count += len(directive.Args)
		for _, argument := range directive.Args {
			single = argument
			if inferred.ScopeApplicationName(argument) == "" {
				a.addError(directive.Pos, "%s", inferred.ScopeNamesPositional)
				valid = false
			}
		}
	}
	if count != 1 {
		single = nil
	}
	return single, valid
}

// One file pass can reuse a successful single declaration binding. Every
// API still checks its own query, identity, window conflicts and writes.
type explicitScopeBinding struct {
	model, name string
	window      inferredScopeWindow
}

func (a *Analyzer) checkModelScopeNames(api *ast.ApiDecl, model string, single *ast.NamedArg, previous *explicitScopeBinding) inferredScopeWindow {
	name := inferred.ScopeApplicationName(single)
	if name != "" && previous.model == model && previous.name == name {
		single.Value.SetTypeTag(model)
		return previous.window
	}
	before := len(a.errors)
	window := a.checkQueryScopes(api, model, a.findModelScopes(model), nil)
	if name != "" && len(a.errors) == before {
		*previous = explicitScopeBinding{model, name, window}
	}
	return window
}

func (a *Analyzer) checkQueryScopes(api *ast.ApiDecl, modelName string, scopes []*ast.ScopeDecl, query *inferred.InferredAPI) inferredScopeWindow {
	var window inferredScopeWindow
	var firstApplied *ast.ScopeDecl
	var otherApplied map[*ast.ScopeDecl]bool
	for _, directive := range api.Directives {
		if directive.Name != "scope" {
			continue
		}
		for _, argument := range directive.Args {
			name := inferred.ScopeApplicationName(argument)
			if name == "" {
				continue
			}
			scope := a.checkModelScopeName(directive, modelName, name, scopes)
			if scope == nil {
				continue
			}
			if query != nil {
				if scope == firstApplied || otherApplied[scope] {
					a.addError(argument.Value.GetPos(), "inferred API '%[1]s' already applies scope '%[2]s' / 推导接口 '%[1]s' 已应用作用域 '%[2]s'", api.Name, name)
					continue
				}
				if firstApplied == nil {
					firstApplied = scope
				} else {
					if otherApplied == nil {
						otherApplied = make(map[*ast.ScopeDecl]bool)
					}
					otherApplied[scope] = true
				}
			}
			// Bind the scope reference to its owner. A second model in the
			// same handler may expose a different scope with the same name.
			argument.Value.SetTypeTag(modelName)
			conflict := window.conflict(scope, query)
			if conflict == "" {
				if query != nil && query.Action == "delete" {
					a.checkInferredDeleteScopeWindow(api, modelName, scope)
				}
				continue
			}
			if query == nil {
				a.addError(argument.Value.GetPos(), "@scope cannot apply more than one %s / @scope 不能应用多个 %s", conflict, conflict)
			} else {
				a.addError(argument.Value.GetPos(), "inferred API '%s' cannot combine this query with scope '%s' using %s. Write an explicit query body / 推导 API '%s' 与作用域 '%s' 的 %s 冲突，请显式编写查询体", api.Name, name, conflict, api.Name, name, conflict)
			}
		}
	}
	return window
}

func (a *Analyzer) checkModelScopeName(directive *ast.Directive, modelName, name string, scopes []*ast.ScopeDecl) *ast.ScopeDecl {
	for _, scope := range scopes {
		if scope.Name == name {
			if len(scope.Params) != 0 {
				a.addError(directive.Pos, "scope %q declares parameters. Apply an explicit where filter / 作用域 %q 声明了参数，请使用显式 where", name, name)
			}
			return scope
		}
	}
	names := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		names = append(names, scope.Name)
	}
	if closest := findClosestString(name, names); closest != "" {
		a.addError(directive.Pos, "scope '%s' not found on model '%s', did you mean '%s'? / 模型 '%s' 上未找到 scope '%s'，你是不是想写 '%s'？",
			name, modelName, closest, modelName, name, closest)
		return nil
	}
	a.addError(directive.Pos, "scope '%s' not found on model '%s' / 模型 '%s' 上未找到 scope '%s'",
		name, modelName, modelName, name)
	return nil
}

// findModelScopes returns scopes defined on a model across all files.
func (a *Analyzer) findModelScopes(modelName string) []*ast.ScopeDecl {
	var scopes []*ast.ScopeDecl
	for _, file := range a.files {
		for _, model := range file.Models {
			if model.Name != modelName || len(model.Scopes) == 0 {
				continue
			}
			if len(scopes) == 0 {
				scopes = model.Scopes
			} else {
				scopes = slices.Concat(scopes, model.Scopes)
			}
		}
	}
	return scopes
}

func (a *Analyzer) resolveFnTypes(file *ast.File) {
	for _, fn := range file.Functions {
		sym := a.valueBinding(a.scope.Lookup(fn.Name))
		if sym == nil {
			continue
		}
		if fn.ReturnType != nil {
			context := allowNativeResult
			if !hasNamedDirective(fn.Directives, "service") {
				context |= allowLocalChannel
			}
			if ref := fn.ReturnType; ref.Name == builtinResultName && len(ref.TypeArgs) == 1 &&
				ref.TypeArgs[0] != nil && ref.TypeArgs[0].Name == builtinChannelName && hasNamedDirective(fn.Directives, "native") {
				context |= nativeChannelModelValues
			}
			sym.Type = a.resolveTypeRefInContext(fn.ReturnType, fn.Pos, context)
		}
		a.validateFunctionParameters(fn)
		a.checkDirectives(fn.Directives, OnFn)
		a.checkAuthOwnership(fn.Directives, fn.Params)
		a.validateFunctionBoundary(fn)
		a.validateFunctionResult(fn)
	}
}

func (a *Analyzer) validateFunctionParameters(fn *ast.FnDecl) {
	context := allowLocalChannel
	service := hasNamedDirective(fn.Directives, "service")
	if service {
		context = 0
	}
	a.validateCallableParametersInContext("fn", fn.Name, fn.Params, context)
	variadicSeen := false
	for index, param := range fn.Params {
		if !param.Spread {
			continue
		}
		if variadicSeen {
			a.addError(param.Pos, "only one variadic parameter is allowed / 只允许一个不定参数")
		}
		variadicSeen = true
		if service {
			a.addError(param.Pos, "@service parameter '%[1]s' cannot be variadic, use [%[2]s] / 服务参数不能是不定参数，请使用 [%[2]s]", param.Name, param.Type.Name)
		}
		if param.Type.IsList || param.Type.Nullable || len(param.Type.Tuple) != 0 {
			a.addError(param.Pos, "variadic element must be a non-null, non-list named type / 不定参数的元素必须是非空、非列表的具名类型")
		}
		if index != len(fn.Params)-1 {
			a.addError(param.Pos, "variadic parameter '%s' must be last / 不定参数 '%s' 必须位于最后", param.Name, param.Name)
		}
		if param.Default != nil {
			a.addError(param.Pos, "variadic parameter '%s' cannot have a default value / 不定参数 '%s' 不能有默认值", param.Name, param.Name)
		}
	}
}

func (a *Analyzer) validateFunctionBoundary(fn *ast.FnDecl) {
	isNative := hasNamedDirective(fn.Directives, "native")
	isService := hasNamedDirective(fn.Directives, "service")
	if isNative && fn.Body != nil {
		a.addError(fn.Body.Pos, "@native fn '%s' cannot declare a Luxo body / @native fn '%s' 不能声明 Luxo 函数体", fn.Name, fn.Name)
	}
	if !isNative && fn.Body == nil {
		a.addError(fn.Pos, "fn '%s' must declare a Luxo body or use @native / fn '%s' 必须声明 Luxo 函数体或使用 @native", fn.Name, fn.Name)
	}
	if hasNamedDirective(fn.Directives, "auth") && !isService {
		a.addError(fn.Pos, "@auth on fn '%s' requires @service / fn '%s' 上的 @auth 必须与 @service 一起使用", fn.Name, fn.Name)
	}
}

func (a *Analyzer) validateFunctionResult(fn *ast.FnDecl) {
	if fn.ReturnType == nil {
		return
	}
	isNative := hasNamedDirective(fn.Directives, "native")
	isService := hasNamedDirective(fn.Directives, "service")
	isResult := fn.ReturnType.Name == "Result"
	if isResult {
		if len(fn.ReturnType.TypeArgs) != 1 || fn.ReturnType.IsList || fn.ReturnType.Nullable {
			a.addError(fn.ReturnType.Pos, "Result must have exactly one non-null wrapper type argument / Result 必须且只能有一个非空包装类型参数")
		}
		if !isNative {
			a.addError(fn.ReturnType.Pos, "Result<T> is only valid for @native fn declarations / Result<T> 只能用于 @native fn 声明")
		}
		return
	}
	if isNative && !isService {
		a.addError(fn.ReturnType.Pos, "@native fn return type must be Result<T>; @service boundaries may return T directly / @native fn 返回类型必须是 Result<T>；@service 边界可以直接返回 T")
	}
}

func hasNamedDirective(directives []*ast.Directive, name string) bool {
	for _, directive := range directives {
		if directive.Name == name {
			return true
		}
	}
	return false
}

// The generator merges projections by module, even across source files.
type extensionField struct{ module, model, field string }

// Extensions are visited in declaration order in both passes. Consume the
// appended fields in that order without rescanning a large relation list.
type promotedRelations map[string][]*ast.FieldDecl

func (p promotedRelations) consume(model string, field *ast.FieldDecl) bool {
	fields := p[model]
	if len(fields) == 0 || fields[0] != field {
		return false
	}
	p[model] = fields[1:]
	return true
}

func (a *Analyzer) resolveExtendFields(file *ast.File, seen map[extensionField]token.Position, promoted promotedRelations) {
	module := a.extensionModule(file.Name)
	for _, ext := range file.Extends {
		target := a.types[ext.Name]
		if a.isBuiltinIdentityDataType(target) {
			a.reportIdentityDataType(ext.Pos)
		}
		local := a.moduleMap != nil && module != "" && a.typeOwners.ownerOf(ext.Name) == module
		for _, f := range ext.Fields {
			key := extensionField{module, ext.Name, f.Name}
			if first, exists := seen[key]; exists {
				a.addError(f.Pos,
					"extend field '%[1]s.%[2]s' conflicts with previous declaration at %[3]s / extend 字段 '%[1]s.%[2]s' 与 %[3]s 的声明冲突",
					ext.Name, f.Name, first.String())
			} else {
				seen[key] = f.Pos
			}
			if local || promoted.consume(ext.Name, f) {
				continue
			}
			fi := a.resolveFieldDecl(f)
			a.validateStoredField(ext.Name, f, fi, true)
		}
	}
}

func (a *Analyzer) validateFederationExtendFields(promoted promotedRelations) {
	for _, file := range a.files {
		currentModule := a.fileModule(file.Name)
		for _, ext := range file.Extends {
			target := a.types[ext.Name]
			if target == nil || currentModule == "" {
				continue
			}
			if a.typeOwners.ownerOf(ext.Name) == currentModule {
				for _, field := range ext.Fields {
					if !promoted.consume(ext.Name, field) {
						a.validateLocalProjection(target, field)
					}
				}
				continue
			}
			// Every cross-module extension registers a primary-key batch loader.
			// It indexes decoded rows by the same key the gateway sends to resolvers.
			if key := resolvedPrimaryKeyField(target); key == nil {
				a.addError(ext.Pos, "federation model '%s' requires a primary key / 跨模块扩展的模型必须声明主键", ext.Name)
			} else {
				for _, directive := range key.Directives {
					a.checkFederationKeyDirective(ext.Pos, ext.Name, key.Name, directive)
				}
			}
			for _, field := range ext.Fields {
				a.validateFederationExtendField(currentModule, ext.Name, target, field)
			}
		}
	}
}

// Check projections after every owner is resolved, including inherited fields.
func (a *Analyzer) validateLocalProjection(target *ResolvedType, field *ast.FieldDecl) {
	owner := target.LookupField(field.Name)
	if owner == nil {
		if !a.rejectNonModelVia(field) {
			a.addError(field.Pos, "declare field '%s.%s' on the owning model / 请在所属模型中声明字段", target.Name, field.Name)
		}
		return
	}
	projection := a.resolveFieldDecl(field)
	a.validateStoredField(target.Name, field, projection, true)
	if !sameResolvedType(owner.Type, projection.Type) {
		a.addError(field.Pos, "projection '%s.%s' must match owner type '%s', got '%s' / 投影的类型必须匹配所属模型", target.Name, field.Name, formatResolvedType(owner.Type), formatResolvedType(projection.Type))
	}
	primary, serial, _ := inferred.ColumnKeyDirectives(field.Directives)
	if primary && (!declaresPrimaryKey(owner) || serial && !slices.Contains(owner.Directives, "serial")) {
		a.addError(field.Pos, "declare primary key '%s.%s' on the owning model / 请在所属模型中声明主键", target.Name, field.Name)
	}
}

func (a *Analyzer) checkFederationKeyDirective(pos token.Position, model, key, directive string) {
	switch directive {
	case "hidden", "internal", "mask", "transform":
		a.addError(pos, "federation primary key '%s.%s' must cross modules unchanged, cannot use @%s / 跨模块主键必须原样传递，不能隐藏或改写", model, key, directive)
	}
}

func (a *Analyzer) validateFederationExtendField(currentModule, modelName string, target *ResolvedType, field *ast.FieldDecl) {
	if field.Type == nil {
		return
	}
	fieldType := a.resolveTypeRef(field.Type, field.Pos)
	if ownerField := target.LookupField(field.Name); ownerField != nil {
		if declaresPrimaryKey(ownerField) {
			for _, directive := range field.Directives {
				a.checkFederationKeyDirective(directive.Pos, modelName, field.Name, directive.Name)
			}
		} else if primary, _, _ := inferred.ColumnKeyDirectives(field.Directives); primary {
			a.addError(field.Pos, "projection '%s.%s' cannot declare a different primary key / 投影不能改用与所属模型不同的主键", modelName, field.Name)
		}
		if ownerField.encrypted {
			a.validateEncryptedProjection(modelName, field, ownerField)
		}
		if !sameResolvedType(ownerField.Type, fieldType) {
			a.addError(field.Pos,
				"extend projection '%s.%s' must match owner type '%s', got '%s' / extend 投影 '%s.%s' 必须匹配所属模块类型 '%s'，实际为 '%s'",
				modelName, field.Name, formatResolvedType(ownerField.Type), formatResolvedType(fieldType),
				modelName, field.Name, formatResolvedType(ownerField.Type), formatResolvedType(fieldType))
		}
		return
	}
	if fieldType.Kind != TypeModel {
		a.addError(field.Pos,
			"scalar field '%s.%s' has no federation resolver; extend fields must reference a model / 标量字段 '%s.%s' 没有 Federation resolver，新增的 extend 字段必须引用模型",
			modelName, field.Name, modelName, field.Name)
		return
	}
	if owner := a.typeOwners.ownerOf(fieldType.Name); owner != currentModule {
		a.addError(field.Pos,
			"extend field '%s.%s' must resolve a model owned by module '%s' / extend 字段 '%s.%s' 必须解析当前模块 '%s' 所属的模型",
			modelName, field.Name, currentModule, modelName, field.Name, currentModule)
		return
	}
	a.validateFederationForeignKey(modelName, target, fieldType, field)
}

func (a *Analyzer) validateFederationForeignKey(modelName string, owner, related *ResolvedType, field *ast.FieldDecl) {
	primaryKey := resolvedPrimaryKeyField(owner)
	if primaryKey == nil || primaryKey.Type == nil {
		a.addError(field.Pos,
			"federation model '%s' requires a primary key / Federation 模型 '%s' 必须声明主键",
			modelName, modelName)
		return
	}
	foreignKey, localKey := federationRelationKeys(modelName, primaryKey.Name, field)
	if localKey != "" && localKey != primaryKey.Name {
		a.addError(field.Pos,
			"federation relation '%s.%s' must resolve by primary key '%s', got '%s' / Federation 关系 '%s.%s' 必须按主键 '%s' 解析，实际为 '%s'",
			modelName, field.Name, primaryKey.Name, localKey, modelName, field.Name, primaryKey.Name, localKey)
		return
	}
	foreignField := related.LookupField(foreignKey)
	if foreignField == nil || foreignField.Type == nil {
		a.addError(field.Pos,
			"federation relation '%s.%s' requires foreign-key field '%s' on model '%s' / Federation 关系 '%s.%s' 要求模型 '%s' 声明外键字段 '%s'",
			modelName, field.Name, foreignKey, related.Name, modelName, field.Name, related.Name, foreignKey)
		return
	}
	if a.rejectEncryptedColumn(primaryKey, field.Pos, "federation key") || a.rejectEncryptedColumn(foreignField, field.Pos, "federation key") {
		return
	}
	if !supportedRelationKey(foreignField) {
		a.addError(field.Pos, "foreign-key field '%[1]s.%[2]s' must be a stored scalar of type Int, String, or UUID / 外键字段 '%[1]s.%[2]s' 必须是持久化的 Int、String 或 UUID 标量",
			related.Name, foreignKey)
		return
	}
	if foreignField.Type.Kind != primaryKey.Type.Kind || foreignField.Type.Name != primaryKey.Type.Name {
		a.addError(field.Pos,
			"foreign-key field '%s.%s' must match primary key '%s.%s' type '%s', got '%s' / 外键字段 '%s.%s' 必须匹配主键 '%s.%s' 的类型 '%s'，实际为 '%s'",
			related.Name, foreignKey, modelName, primaryKey.Name, formatResolvedType(primaryKey.Type), formatResolvedType(foreignField.Type),
			related.Name, foreignKey, modelName, primaryKey.Name, formatResolvedType(primaryKey.Type), formatResolvedType(foreignField.Type))
	}
}

func federationRelationKeys(modelName, primaryKey string, field *ast.FieldDecl) (string, string) {
	directive, _ := findAPIDirective(field.Directives, "by")
	if local, target := directive.ByFields(); local != nil {
		return target.Name, local.Name
	}
	return inferred.ForeignKeyName(modelName, primaryKey), primaryKey
}

func upperFirstIdentifier(value string) string {
	if value == "" {
		return ""
	}
	r, size := utf8.DecodeRuneInString(value)
	return string(unicode.ToUpper(r)) + value[size:]
}

func (a *Analyzer) resolveFieldDecl(f *ast.FieldDecl) *FieldInfo {
	fi := new(FieldInfo)
	a.fillFieldDecl(f, fi, false)
	return fi
}

func (a *Analyzer) fillFieldDecl(f *ast.FieldDecl, fi *FieldInfo, storedModel bool) {
	*fi = FieldInfo{
		Name:     f.Name,
		Pos:      f.Pos,
		Doc:      f.Doc,
		Computed: f.Computed != nil,
	}

	if f.Type != nil {
		fi.Type = a.resolveWireTypeRef(f.Type, f.Pos)
		fi.Nullable = f.Type.Nullable
	}

	if f.Default != nil {
		fi.HasDefault = true
		a.validateFieldDefault(f, fi.Type)
	}

	if len(f.Directives) > 0 {
		fi.Directives = make([]string, len(f.Directives))
		for i, d := range f.Directives {
			fi.Directives[i] = d.Name
			switch d.Name {
			case "encrypt":
				fi.encrypted = true
			case "internal":
				// An interface or a value type may supply a model's only internal
				// column. Register it before bodies and generated handlers are checked.
				a.columnChecks |= checkInternalColumns
			}
		}
	}

	a.checkFieldDirectives(f)
	if !storedModel {
		a.rejectNonModelVia(f)
	}
	if fi.encrypted {
		a.validateEncryptionField(f, storedModel)
	}
}

func (a *Analyzer) rejectNonModelVia(field *ast.FieldDecl) bool {
	for _, directive := range field.Directives {
		if directive.Name == "via" {
			a.addError(directive.Pos, "@via is allowed only on a model / @via 只能声明在模型中")
			return true
		}
	}
	return false
}

func (a *Analyzer) validateFieldDefault(field *ast.FieldDecl, expected *ResolvedType) {
	if expected != nil {
		// JSON null is a field value; this does not change its SQL representation.
		if literal, ok := field.Default.(*ast.Literal); ok && literal.Kind == token.Null &&
			(expected.Nullable || (!expected.IsList && expected.Name == "JSON")) {
			return
		}
		// Preserve the existing unqualified enum defaults used by model declarations.
		if value, ok := field.Default.(*ast.Ident); ok && !expected.IsList && expected.Kind == TypeEnum && stringInSlice(value.Name, expected.EnumValues) {
			return
		}
	}
	a.validateDefaultValue(field.Default, expected, field.Name, "field", "字段")
}

func (a *Analyzer) resolveTypeRef(ref *ast.TypeRef, pos token.Position) *ResolvedType {
	return a.resolveTypeRefInContext(ref, pos, allowLocalChannel)
}

func (a *Analyzer) resolveWireTypeRef(ref *ast.TypeRef, pos token.Position) *ResolvedType {
	return a.resolveTypeRefInContext(ref, pos, 0)
}

func (a *Analyzer) resolveTypeRefInContext(ref *ast.TypeRef, pos token.Position, context typeContext) *ResolvedType {
	if ref == nil {
		return &ResolvedType{Kind: TypeVoid, Name: "Void"}
	}

	// Tuple type: (Post, Video, Product)
	if len(ref.Tuple) > 0 {
		result := &ResolvedType{
			Kind:     TypeTuple,
			Nullable: ref.Nullable,
		}
		for _, t := range ref.Tuple {
			resolved := a.resolveTypeRefInContext(t, pos, context&^(allowNativeResult|borrowBodyScalar))
			result.Tuple = append(result.Tuple, resolved)
		}
		return result
	}

	if a.activeType != nil && len(a.activeType.TypeParams) != 0 {
		if parameter := a.resolveTypeParameter(ref, pos); parameter != nil {
			return parameter
		}
	}
	typ := a.resolveNamedType(ref, pos, context)
	if typ == nil {
		return &ResolvedType{Kind: TypeUnknown, Name: ref.Name, Nullable: ref.Nullable}
	}
	// Body bindings only read the analyzer's builtins. Declaration types and
	// nested arguments retain independent metadata.
	if context&borrowBodyScalar != 0 && typ.Kind >= TypeInt && typ.Kind <= TypeJSON &&
		!ref.Nullable && !ref.IsList && len(ref.TypeArgs) == 0 {
		return typ
	}

	result := &ResolvedType{
		Kind:       typ.Kind,
		Name:       typ.Name,
		Nullable:   ref.Nullable,
		IsList:     ref.IsList,
		Fields:     typ.Fields,
		Parents:    typ.Parents,
		Pos:        typ.Pos,
		Variants:   typ.Variants,
		EnumValues: typ.EnumValues,
	}

	if len(ref.TypeArgs) != 0 {
		result.TypeArgs = make([]*ResolvedType, len(ref.TypeArgs))
		for index, arg := range ref.TypeArgs {
			result.TypeArgs[index] = a.resolveTypeRefInContext(arg, pos, context&^(allowNativeResult|borrowBodyScalar))
		}
		if context&nativeChannelModelValues != 0 && result.Name == builtinChannelName && len(result.TypeArgs) == 1 {
			result.legacyModelChannel = nativeChannelPayload(result.TypeArgs[0])
		}
		a.registerGenericInstance(result, ref, pos)
	}

	return result
}
