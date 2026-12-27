package semantic

import (
	"slices"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

// ========== Pass 1: Collect Declarations ==========

// A source pointer distinguishes rejected declarations even when positions coincide.
type typeDeclarationKey struct {
	model     *ast.ModelDecl
	contract  *ast.InterfaceDecl
	valueType *ast.TypeDecl
}

func (a *Analyzer) declareSourceType(name string, kind TypeKind, pos token.Position, doc, module string, source typeDeclarationKey) *ResolvedType {
	typ := a.declareType(name, kind, pos, doc)
	if typ != nil {
		if module != "" {
			a.typeOwners.register(name, module)
		}
		return typ
	}
	if source != (typeDeclarationKey{}) {
		if a.rejectedTypeDeclarations == nil {
			a.rejectedTypeDeclarations = make(map[typeDeclarationKey]bool)
		}
		a.rejectedTypeDeclarations[source] = true
	}
	return nil
}

func (a *Analyzer) collectDeclarations(file *ast.File) {
	modName := a.fileModule(file.Name)

	for _, m := range file.Models {
		a.declareSourceType(m.Name, TypeModel, m.Pos, m.Doc, modName, typeDeclarationKey{model: m})
	}
	for _, i := range file.Interfaces {
		a.declareSourceType(i.Name, TypeInterface, i.Pos, i.Doc, modName, typeDeclarationKey{contract: i})
	}
	for _, e := range file.Enums {
		typ := a.declareSourceType(e.Name, TypeEnum, e.Pos, e.Doc, modName, typeDeclarationKey{})
		if typ != nil {
			typ.EnumValues = e.Values
		}
	}
	for _, s := range file.Sealeds {
		typ := a.declareSourceType(s.Name, TypeSealed, s.Pos, s.Doc, modName, typeDeclarationKey{})
		if typ != nil {
			a.ensureValueTypes().sealed = true
			a.collectSealedVariants(typ, s.Variants)
		}
	}
	for _, t := range file.Types {
		if a.declareSourceType(t.Name, TypeCustom, t.Pos, t.Doc, modName, typeDeclarationKey{valueType: t}) != nil && len(t.TypeParams) != 0 {
			state := a.ensureValueTypes()
			if state.templates == nil {
				state.templates = make(map[string]*ast.TypeDecl)
			}
			state.templates[t.Name] = t
		}
	}
	for _, api := range file.APIs {
		a.scope.Define(&Symbol{
			Name: api.Name,
			Kind: SymApi,
			Pos:  api.Pos,
			Doc:  api.Doc,
		})
	}
	for _, fn := range file.Functions {
		symbol := &Symbol{Name: fn.Name, Kind: SymFn, Pos: fn.Pos, Doc: fn.Doc,
			serviceFunction: hasNamedDirective(fn.Directives, "service")}
		if !a.scope.Define(symbol) {
			switch previous := a.scope.LookupLocal(fn.Name); previous.Kind {
			case SymApi, SymSealed:
				// Source calls bind to fn; API names separately identify wire routes.
				*previous = *symbol
			case SymType:
				a.bindTypeFunction(previous, symbol)
			}
		}
	}
	for _, e := range file.Errors {
		a.collectErrorDeclaration(e)
	}
	for _, mw := range file.Middlewares {
		a.scope.Define(&Symbol{
			Name: mw.Name,
			Kind: SymMiddleware,
			Pos:  mw.Pos,
			Doc:  mw.Doc,
		})
	}
	for _, ev := range file.Events {
		if a.events == nil {
			a.events = make(map[string]*ast.EventDecl)
		}
		if _, exists := a.events[ev.Name]; exists {
			a.addError(ev.Pos, "event '%s' already declared / 事件 '%s' 已声明", ev.Name, ev.Name)
			continue
		}
		a.events[ev.Name] = ev
		a.scope.Define(&Symbol{
			Name: ev.Name,
			Kind: SymEvent,
			Pos:  ev.Pos,
		})
	}
}

// Error names identify generated constructors and wire errors across modules.
func (a *Analyzer) collectErrorDeclaration(declaration *ast.ErrorDecl) {
	if declaration.Code < 400 || declaration.Code > 599 {
		a.addError(declaration.Pos, "error status code must be between 400 and 599 / 错误状态码必须介于 400 和 599")
	}
	if a.errorConstructors == nil {
		a.errorConstructors = make(map[string]*ast.ErrorDecl)
	}
	if _, exists := a.errorConstructors[declaration.Name]; exists {
		a.addError(declaration.Pos, "error '%s' already declared / 错误 '%s' 已声明", declaration.Name, declaration.Name)
		return
	}
	a.errorConstructors[declaration.Name] = declaration
	a.scope.Define(&Symbol{Name: declaration.Name, Kind: SymError, Pos: declaration.Pos, Doc: declaration.Doc})
}

// fileModule returns the module name for a file. Returns "" when module isolation is disabled.
func (a *Analyzer) fileModule(filename string) string {
	if a.moduleMap == nil {
		return ""
	}
	if mi, ok := a.moduleMap[filename]; ok {
		return mi.Name
	}
	return ""
}

// Standalone analysis shares local relation ownership with the wire compiler
// without enabling module visibility rules for the rest of the program.
func (a *Analyzer) extensionModule(filename string) string {
	if a.moduleMap == nil {
		return fileModuleInfo(filename).Name
	}
	return a.fileModule(filename)
}

type localExtensions struct {
	owners extensionOwners
	fields promotedRelations
}

type extensionOwners struct {
	single string
	byName map[string]string
}

func (o extensionOwners) ownerOf(name string) string {
	if o.byName == nil {
		return o.single
	}
	return o.byName[name]
}

// Lexer positions identify diagnostic buffers, not the module being compiled.
// Standalone ownership is private to the extension pass so that it cannot
// enable cross-module restrictions or change unrelated cache dependencies.
func (a *Analyzer) extensionOwners() extensionOwners {
	if a.moduleMap != nil {
		return extensionOwners{byName: a.typeOwners.owners}
	}
	// A single module needs no index, however many models it contains.
	var first string
	count, mixed := 0, false
	for _, file := range a.files {
		if len(file.Models) == 0 {
			continue
		}
		module := fileModuleInfo(file.Name).Name
		if count == 0 {
			first = module
		} else if module != first {
			mixed = true
		}
		count += len(file.Models)
	}
	if !mixed {
		return extensionOwners{single: first}
	}
	owners := make(map[string]string, count)
	for _, file := range a.files {
		module := fileModuleInfo(file.Name).Name
		for _, model := range file.Models {
			owners[model.Name] = module
		}
	}
	return extensionOwners{byName: owners}
}

// collectExtendVisibility scans all files for extend declarations and records
// which types and fields are made visible in each module via extend.
func (a *Analyzer) collectExtendVisibility(local localExtensions) {
	for _, file := range a.files {
		if len(file.Extends) == 0 {
			continue
		}
		modName := a.extensionModule(file.Name)
		if modName == "" {
			continue
		}
		for _, ext := range file.Extends {
			if a.isLocalModel(local.owners, ext.Name, modName) {
				fields := localRelationCandidates(ext.Fields)
				if prior := local.fields[ext.Name]; prior == nil {
					local.fields[ext.Name] = fields
				} else {
					local.fields[ext.Name] = append(prior, fields...)
				}
				continue
			}
			if a.moduleMap == nil {
				continue
			}
			if a.extendVisible == nil {
				a.extendVisible = make(map[string]map[string]bool)
				a.extendFieldVisible = make(map[string]map[string]map[string]bool)
			}
			if a.extendVisible[modName] == nil {
				a.extendVisible[modName] = make(map[string]bool)
			}
			a.extendVisible[modName][ext.Name] = true

			// Track which fields are visible per extend model
			if a.extendFieldVisible[modName] == nil {
				a.extendFieldVisible[modName] = make(map[string]map[string]bool)
			}
			if a.extendFieldVisible[modName][ext.Name] == nil {
				a.extendFieldVisible[modName][ext.Name] = make(map[string]bool)
			}
			for _, f := range ext.Fields {
				a.extendFieldVisible[modName][ext.Name][f.Name] = true
			}
		}
	}
}

// Keep @via out of effective model fields and inherited relation candidates.
// Extension resolution reports the diagnostic on the original directive.
func localRelationCandidates(fields []*ast.FieldDecl) []*ast.FieldDecl {
	hasVia := func(field *ast.FieldDecl) bool { return hasNamedDirective(field.Directives, "via") }
	if slices.ContainsFunc(fields, hasVia) {
		return slices.DeleteFunc(slices.Clone(fields), hasVia)
	}
	// A later block must not append into the source AST.
	return fields[:len(fields):len(fields)]
}

// checkCrossModuleDuplicates reports errors when different (non-common) modules
// declare types with the same name. The "already declared" error from declareType
// catches in-module duplicates; this catches cross-module name collisions.
func (a *Analyzer) checkCrossModuleDuplicates() {
	// type name → first declaring module + position
	type firstDecl struct {
		module string
		pos    token.Position
	}
	seen := make(map[string]firstDecl)

	for _, file := range a.files {
		mi := a.moduleMap[file.Name]
		if mi == nil || mi.IsCommon {
			continue
		}
		for _, decls := range a.fileTypeDecls(file) {
			name, pos := decls.name, decls.pos
			if prev, ok := seen[name]; ok {
				if prev.module != mi.Name {
					a.addError(pos,
						"type '%s' already declared in module '%s', different modules cannot define same-named types / 类型 '%s' 已在模块 '%s' 中声明，不同模块不能定义同名类型",
						name, prev.module, name, prev.module)
				}
			} else {
				seen[name] = firstDecl{module: mi.Name, pos: pos}
			}
		}
	}
}

// typeDecl is a helper pair for iteration.
type typeDecl struct {
	name string
	pos  token.Position
}

// fileTypeDecls returns all type declarations in a file (model, enum, sealed, type, interface).
func (a *Analyzer) fileTypeDecls(file *ast.File) []typeDecl {
	var decls []typeDecl
	for _, m := range file.Models {
		decls = append(decls, typeDecl{m.Name, m.Pos})
	}
	for _, i := range file.Interfaces {
		decls = append(decls, typeDecl{i.Name, i.Pos})
	}
	for _, e := range file.Enums {
		decls = append(decls, typeDecl{e.Name, e.Pos})
	}
	for _, s := range file.Sealeds {
		decls = append(decls, typeDecl{s.Name, s.Pos})
	}
	for _, t := range file.Types {
		decls = append(decls, typeDecl{t.Name, t.Pos})
	}
	return decls
}

// checkModuleVisibility checks that type references in each file only refer to
// types within the same module, in common/, or made visible via extend.
func (a *Analyzer) checkModuleVisibility() {
	for _, file := range a.files {
		mi := a.moduleMap[file.Name]
		if mi == nil {
			continue
		}
		a.checkFileTypeRefs(file, mi)
	}
}

// checkFileTypeRefs checks all type references in a file for module visibility.
func (a *Analyzer) checkFileTypeRefs(file *ast.File, mi *ModuleInfo) {
	a.checkModelTypeRefs(file, mi)
	a.checkDeclTypeRefs(file, mi)
}

func (a *Analyzer) checkModelTypeRefs(file *ast.File, mi *ModuleInfo) {
	for _, m := range file.Models {
		for _, f := range m.Fields {
			a.checkTypeRefVisibility(f.Type, mi, f.Pos)
		}
		for _, parentName := range m.Parents {
			a.checkNameVisibility(parentName, mi, m.Pos)
		}
	}
	for _, iface := range file.Interfaces {
		for _, f := range iface.Fields {
			a.checkTypeRefVisibility(f.Type, mi, f.Pos)
		}
	}
	for _, t := range file.Types {
		for _, f := range t.Fields {
			a.checkTypeRefVisibilityInScope(f.Type, mi, f.Pos, t.TypeParams)
		}
	}
}

func (a *Analyzer) checkDeclTypeRefs(file *ast.File, mi *ModuleInfo) {
	for _, api := range file.APIs {
		a.checkTypeRefVisibility(api.ReturnType, mi, api.Pos)
		a.checkParameterTypeRefs(api.Params, mi)
	}
	for _, fn := range file.Functions {
		a.checkTypeRefVisibility(fn.ReturnType, mi, fn.Pos)
		a.checkParameterTypeRefs(fn.Params, mi)
	}
	for _, ev := range file.Events {
		a.checkParameterTypeRefs(ev.Params, mi)
	}
	for _, declaration := range file.Errors {
		a.checkParameterTypeRefs(declaration.Fields, mi)
	}
	// sealed variant fields
	for _, s := range file.Sealeds {
		for _, v := range s.Variants {
			for _, f := range v.Fields {
				a.checkTypeRefVisibility(f.Type, mi, f.Pos)
			}
		}
	}
}

func (a *Analyzer) checkParameterTypeRefs(params []*ast.ParamDecl, mi *ModuleInfo) {
	for _, param := range params {
		a.checkTypeRefVisibility(param.Type, mi, param.Pos)
	}
}

// checkTypeRefVisibility checks if a type reference is visible from the given module.
func (a *Analyzer) checkTypeRefVisibility(ref *ast.TypeRef, mi *ModuleInfo, pos token.Position) {
	a.checkTypeRefVisibilityInScope(ref, mi, pos, nil)
}

func (a *Analyzer) checkTypeRefVisibilityInScope(ref *ast.TypeRef, mi *ModuleInfo, pos token.Position, parameters []string) {
	if ref == nil {
		return
	}
	if !slices.Contains(parameters, ref.Name) {
		a.checkNameVisibility(ref.Name, mi, pos)
	}
	// check generic args
	for _, arg := range ref.TypeArgs {
		a.checkTypeRefVisibilityInScope(arg, mi, pos, parameters)
	}
	// check tuple elements
	for _, t := range ref.Tuple {
		a.checkTypeRefVisibilityInScope(t, mi, pos, parameters)
	}
}

// checkNameVisibility checks if a type name is visible from the given module.
func (a *Analyzer) checkNameVisibility(name string, mi *ModuleInfo, pos token.Position) {
	if name == "" {
		return
	}
	// built-in types are always visible
	if IsBuiltinTypeName(name) {
		return
	}
	// check ownership
	ownerMod := a.typeOwners.ownerOf(name)
	if ownerMod == "" {
		return // unknown type — will be caught by resolveTypeRef
	}
	// same module — ok
	if ownerMod == mi.Name {
		return
	}
	// common module types are globally visible
	if a.isCommonModule(ownerMod) {
		return
	}
	// common module can see everything
	if mi.IsCommon {
		return
	}
	// check if visible via extend
	if visible, ok := a.extendVisible[mi.Name]; ok && visible[name] {
		return
	}
	a.addError(pos,
		"type '%s' is from module '%s', use 'extend %s { ... }' to access it / 类型 '%s' 来自模块 '%s'，使用 'extend %s { ... }' 来访问",
		name, ownerMod, name, name, ownerMod, name)
}

// isCommonModule checks if the given module name is the common module.
func (a *Analyzer) isCommonModule(modName string) bool {
	for _, mi := range a.moduleMap {
		if mi.Name == modName && mi.IsCommon {
			return true
		}
	}
	return false
}

// collectSealedVariants populates a sealed type with its variant information.
func (a *Analyzer) collectSealedVariants(typ *ResolvedType, variants []*ast.SealedVariant) {
	seen := make(map[string]bool, len(variants))
	for _, v := range variants {
		if seen[v.Name] {
			a.addError(typ.Pos, "duplicate sealed variant '%s' in '%s' / sealed 类型 '%s' 中变体 '%s' 重复", v.Name, typ.Name, typ.Name, v.Name)
			continue
		}
		seen[v.Name] = true
		vi := &SealedVariantInfo{Name: v.Name, source: v}
		for _, f := range v.Fields {
			vi.Fields = append(vi.Fields, &FieldInfo{
				Name: f.Name,
				Pos:  f.Pos,
			})
		}
		typ.Variants = append(typ.Variants, vi)
	}
}

type typeFunctionBinding struct {
	typ, function *Symbol
}

// The public symbol remains the type regardless of the order of input files.
func (a *Analyzer) bindTypeFunction(typ, fn *Symbol) {
	if a.firstTypeFunction.typ == nil || a.firstTypeFunction.typ == typ {
		a.firstTypeFunction = typeFunctionBinding{typ, fn}
		return
	}
	if a.typeFunctions == nil {
		a.typeFunctions = make(map[*Symbol]*Symbol)
	}
	a.typeFunctions[typ] = fn
}

func (a *Analyzer) declareType(name string, kind TypeKind, pos token.Position, doc string) *ResolvedType {
	if _, exists := a.types[name]; exists {
		a.addError(pos, "type '%s' already declared / 类型 '%s' 已声明", name, name)
		return nil
	}
	typ := &ResolvedType{
		Kind:   kind,
		Name:   name,
		Fields: make(map[string]*FieldInfo),
		Pos:    pos,
	}
	a.types[name] = typ
	symbol := &Symbol{
		Name: name,
		Kind: kindToSymbol(kind),
		Type: typ,
		Pos:  pos,
		Doc:  doc,
	}
	if !a.scope.Define(symbol) && symbol.Kind == SymType {
		if previous := a.scope.LookupLocal(name); previous.Kind == SymFn {
			a.scope.symbols[name] = symbol
			a.bindTypeFunction(symbol, previous)
		}
	}
	return typ
}
