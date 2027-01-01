package codegen

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
	"github.com/light-speak/luxo/pkg/semantic"
)

// RelationType describes how two models are related.
type RelationType int

const (
	BelongsTo RelationType = iota // user: User, FK = userId (on this model)
	HasMany                       // posts: [Post], FK = Post.userId (on the other model)
	HasOne                        // profile: Profile, FK = Profile.userId (on the other model)
	Via                           // teams: [Team] @via(memberships.team)
)

// Relation describes a single model relationship.
type Relation struct {
	FieldName         string       // field name in the model (e.g., "user", "posts")
	TargetName        string       // target model name (e.g., "User", "Post")
	Type              RelationType // belongsTo, hasMany, hasOne
	LocalKey          string       // key on this model (e.g., "userId" for belongsTo, "id" for hasMany)
	RemoteKey         string       // key on target model (e.g., "id" for belongsTo, "userId" for hasMany)
	IsList            bool         // [Post] vs Post
	FKNullable        bool         // true if the FK field is nullable (e.g., userId: Int?)
	Projects          bool         // the direct collection supplies one or more @via fields
	RemoteKeyNullable bool         // the target row stores its grouping key as a pointer
	KeyGoType         string       // Go type of the local key (e.g., "int64", "uuid.UUID")
}

// analyzeRelations extracts all relations from a model's fields.
func analyzeRelations(m *ast.ModelDecl, enums map[string]bool) []Relation {
	return defaultGenerator().analyzeRelations(m, enums)
}

func (g *GeneratorContext) analyzeRelations(m *ast.ModelDecl, enums map[string]bool) []Relation {
	var relations []Relation
	hasVia := false
	for _, f := range m.Fields {
		if f.Type == nil || f.Computed != nil {
			continue
		}
		if !isRelationField(f, enums) {
			continue
		}

		rel := Relation{
			FieldName:  f.Name,
			TargetName: f.Type.Name,
			IsList:     f.Type.IsList,
		}

		// A projected list uses the collection's real local key. It has no
		// direct foreign key on the final target and creates no third loader.
		origin := f
		if via := findDirective(f.Directives, "via"); via != nil {
			collection, _ := via.ViaFields()
			origin = modelField(m, collection)
			hasVia = true
		}
		byDirective := findDirective(origin.Directives, "by")
		if byDirective != nil {
			local, target := byDirective.ByFields()
			if local == nil {
				continue
			}
			rel.LocalKey, rel.RemoteKey = local.Name, target.Name
			if rel.IsList {
				rel.Type = HasMany
			} else if hasFKField(m.Fields, rel.LocalKey) {
				rel.Type = BelongsTo
			} else {
				rel.Type = HasOne
			}
		} else {
			var belongsTo bool
			rel.LocalKey, rel.RemoteKey, belongsTo = inferred.ImplicitRelationKeys(m, origin, g.externalModelIDFieldName(origin.Type.Name))
			switch {
			case rel.IsList:
				rel.Type = HasMany
			case belongsTo:
				rel.Type = BelongsTo
			default:
				rel.Type = HasOne
			}

		}

		if origin != f {
			rel.Type, rel.RemoteKey = Via, ""
		}
		// Read the key type and nullability from the same declaration.
		name, nullable := fkType(m.Fields, rel.LocalKey)
		rel.FKNullable = nullable
		rel.KeyGoType = mapBaseType(name)

		relations = append(relations, rel)
	}
	if hasVia {
		markViaRoots(m, relations)
	}
	return relations
}

// loadCallInfo describes a unique load() call pattern found in .luxo code.
type loadCallInfo struct {
	modelName    string   // "Post"
	sourceModule string   // module containing the load call
	argNames     []string // ["userId", "type"] — named args; empty = PK load
	argTypes     []string // Go type per argName, resolved from the model field decl
	argTypeNames []string // Luxo type per argName (e.g. ["Int", "String"])
}

// loaderNameFromLoadCall returns the DataLoader field name for a load call.
// Post.load(id) → "ExtendPost"
// Post.load(userId: x) → "PostByUserId"
// Post.load(userId: x, type: y) → "PostByUserIdAndType"
func loaderNameFromLoadCall(lc loadCallInfo) string {
	if len(lc.argNames) == 0 {
		return "Extend" + lc.modelName
	}
	name := lc.modelName + "By"
	for i, arg := range lc.argNames {
		if i > 0 {
			name += "And"
		}
		name += str.Capitalize(arg)
	}
	return name
}

func namedLoadKeyType(loaderName string) string {
	name := loaderName + "Key"
	if normalizedGoNameIsExported(name) {
		return name
	}
	return embeddedBindingFieldName(name)
}

func loadServiceName(lc loadCallInfo) string {
	return "svc:load:" + lc.modelName + ":" + strings.Join(lc.argNames, ":")
}

// Positional loads need no field metadata. Build the shared index only
// when a named load first needs its argument types.
type loadCallFieldIndex struct {
	source *semantic.Result
	fields map[string][]*ast.FieldDecl
}

func (index *loadCallFieldIndex) modelFields(model string) []*ast.FieldDecl {
	if index == nil {
		return nil
	}
	if index.fields == nil {
		index.fields = buildModelFieldIndex(index.source)
	}
	return index.fields[model]
}

// buildModelFieldIndex maps each model name to its field declarations, merging
// in extend fields. Used to resolve load() argument types from the schema.
func buildModelFieldIndex(result *semantic.Result) map[string][]*ast.FieldDecl {
	idx := make(map[string][]*ast.FieldDecl)
	for _, file := range result.Files {
		for _, m := range file.Models {
			idx[m.Name] = append(idx[m.Name], m.Fields...)
		}
		for _, e := range file.Extends {
			idx[e.Name] = append(idx[e.Name], e.Fields...)
		}
	}
	return idx
}

// collectLoadCalls scans executable bodies and applied scopes for Model.load(...) calls
// and returns unique (model, args) combinations for DataLoader generation.
func collectLoadCalls(result *semantic.Result) []loadCallInfo {
	scopes := indexScopeLoads(result.Files)
	if len(scopes) == 0 && !hasLoadCallBodies(result) {
		return nil
	}
	var calls []loadCallInfo
	fieldIndex := loadCallFieldIndex{source: result}
	seenByModule := make(map[string]map[string]bool)

	for _, file := range result.Files {
		moduleName := moduleNameFromFile(file.Name)
		seen := seenByModule[moduleName]
		if seen == nil {
			seen = make(map[string]bool)
			seenByModule[moduleName] = seen
		}
		start := len(calls)
		record := func(expr ast.Expr) { recordLoadCallExpr(expr, seen, &calls, &fieldIndex) }
		visitQueryBodies(file, func(body *ast.Block, _ *ast.ApiDecl) bool {
			ast.WalkExprs(body, record)
			return false
		})
		if len(scopes) != 0 {
			scopes.visit(file.APIs, record)
		}
		for i := start; i < len(calls); i++ {
			calls[i].sourceModule = moduleName
		}
	}
	return calls
}

type scopeLoadKey struct{ model, name string }
type scopeLoads map[scopeLoadKey][]ast.Expr

// A scope is declared on a model but executed by the API which applies it.
// Index only direct loads, without allocating an index for ordinary scopes.
func indexScopeLoads(files []*ast.File) scopeLoads {
	// Without an API, no file can apply a scope. Check all files before
	// skipping the model walk: an API can live outside its model's file.
	if !slices.ContainsFunc(files, func(file *ast.File) bool { return len(file.APIs) > 0 }) {
		return nil
	}
	var loads scopeLoads
	for _, file := range files {
		for _, model := range file.Models {
			for _, scope := range model.Scopes {
				ast.WalkExpr(scope.Expr, func(expr ast.Expr) {
					if _, ok := directLoadModel(expr); !ok {
						return
					}
					if loads == nil {
						loads = make(scopeLoads)
					}
					key := scopeLoadKey{model.Name, scope.Name}
					loads[key] = append(loads[key], expr)
				})
			}
		}
	}
	return loads
}

func (loads scopeLoads) visit(apis []*ast.ApiDecl, record func(ast.Expr)) {
	for _, api := range apis {
		for _, directive := range api.Directives {
			if directive.Name != "scope" {
				continue
			}
			for _, arg := range directive.Args {
				name := inferred.ScopeApplicationName(arg)
				if name == "" {
					continue
				}
				for _, load := range loads[scopeLoadKey{arg.Value.GetTypeTag(), name}] {
					record(load)
				}
			}
		}
	}
}

func hasLoadCallBodies(result *semantic.Result) bool {
	for _, file := range result.Files {
		if visitQueryBodies(file, func(*ast.Block, *ast.ApiDecl) bool { return true }) {
			return true
		}
	}
	return false
}

func visitQueryBodies(file *ast.File, visit func(*ast.Block, *ast.ApiDecl) bool) bool {
	for _, api := range file.APIs {
		if api.Body != nil && visit(api.Body, api) {
			return true
		}
	}
	for _, fn := range file.Functions {
		if fn.Body != nil && visit(fn.Body, nil) {
			return true
		}
	}
	for _, listener := range file.Listeners {
		if listener.Body != nil && visit(listener.Body, nil) {
			return true
		}
	}
	return false
}

// scanLoadCalls recursively scans an AST statement for Model.load(...) calls.
func scanLoadCalls(stmt ast.Stmt, seen map[string]bool, calls *[]loadCallInfo, fieldIndex *loadCallFieldIndex) {
	ast.WalkExprs(&ast.Block{Stmts: []ast.Stmt{stmt}}, func(expr ast.Expr) {
		recordLoadCallExpr(expr, seen, calls, fieldIndex)
	})
}

// scanLoadCallsExpr recursively scans an expression for Model.load(...) calls.
func scanLoadCallsExpr(expr ast.Expr, seen map[string]bool, calls *[]loadCallInfo, fieldIndex *loadCallFieldIndex) {
	ast.WalkExprs(&ast.Block{Stmts: []ast.Stmt{&ast.ExprStmt{Expr: expr}}}, func(nested ast.Expr) {
		recordLoadCallExpr(nested, seen, calls, fieldIndex)
	})
}

func recordLoadCallExpr(expr ast.Expr, seen map[string]bool, calls *[]loadCallInfo, fieldIndex *loadCallFieldIndex) {
	if expr == nil {
		return
	}
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return
	}
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok || member.Field != "load" || member.DeclaredField {
		return
	}
	ident, ok := member.Object.(*ast.Ident)
	if !ok {
		return
	}
	modelName := ident.Name
	if tagged := ident.GetTypeTag(); tagged != "" {
		if !ident.IsModelType() || ident.IsQueryBuilderType() || tagged != modelName || !call.IsModelType() || call.GetTypeTag() != modelName {
			return
		}
	} else if len(modelName) == 0 || modelName[0] < 'A' || modelName[0] > 'Z' {
		// Keep the spelling rule only for callers supplying untyped syntax.
		return
	}

	var fields []*ast.FieldDecl
	var argNames []string
	var argTypes []string
	var argTypeNames []string
	for _, arg := range call.Args {
		if arg.Name == "" {
			continue
		}
		if len(argNames) == 0 {
			fields = fieldIndex.modelFields(modelName)
		}
		// Resolve the key type from the field declaration, defaulting to Int
		// when the field cannot be found.
		typeName, _ := fkType(fields, arg.Name)
		argNames = append(argNames, arg.Name)
		argTypes = append(argTypes, mapBaseType(typeName))
		argTypeNames = append(argTypeNames, typeName)
	}

	// Dedup
	key := modelName + ":"
	for i, n := range argNames {
		if i > 0 {
			key += ","
		}
		key += n
	}
	if seen[key] {
		return
	}
	seen[key] = true
	*calls = append(*calls, loadCallInfo{
		modelName: modelName, argNames: argNames, argTypes: argTypes, argTypeNames: argTypeNames,
	})
}

// collectExtendModels finds cross-module extended model names for load-by-PK DataLoader.
// For each `extend User { ... }` where User is from another module, we need a
// DataLoader that loads User by primary key.
func collectExtendModels(result *semantic.Result) []string {
	if !hasExtensions(result) {
		return nil
	}
	// Collect which models are defined in each module
	moduleModels := make(map[string]map[string]bool)
	for _, file := range result.Files {
		modName := moduleNameFromFile(file.Name)
		if moduleModels[modName] == nil {
			moduleModels[modName] = make(map[string]bool)
		}
		for _, m := range file.Models {
			moduleModels[modName][m.Name] = true
		}
	}
	seen := make(map[string]bool)
	var models []string
	for _, file := range result.Files {
		modName := moduleNameFromFile(file.Name)
		for _, ext := range file.Extends {
			if moduleModels[modName][ext.Name] {
				continue // same module, not cross-module
			}
			if seen[ext.Name] {
				continue
			}
			seen[ext.Name] = true
			models = append(models, ext.Name)
		}
	}
	return models
}

func hasExtensions(result *semantic.Result) bool {
	for _, file := range result.Files {
		if len(file.Extends) > 0 {
			return true
		}
	}
	return false
}

type modelRelations struct {
	modelName string
	relations []Relation
}

type dataLoaderInputs struct {
	relations      []modelRelations
	pkModels       []string
	remotePKModels []string
	loadCalls      []loadCallInfo
	softModels     map[string]bool
	hasRemote      bool
}

func (inputs dataLoaderInputs) needed() bool {
	return len(inputs.relations) > 0 || len(inputs.pkModels) > 0 || len(inputs.loadCalls) > 0
}

// Use the same loader plan for dataloader.gen.go and App.Tx. In particular,
// custom transaction factories need the same computed bindings as App.SetLoaders.
type generatedLoaders struct {
	source        []byte
	computed      bool
	embeddedOwner bool
}

// Keep the source-only entry point available when the loader benchmark
// compiles independently. Full generation also needs the transaction bindings.
func (g *GeneratorContext) generateDataLoaderFile(result *semantic.Result, packageName string, enums, softModels map[string]bool) []byte {
	if g.bindingSource != result && g.needsEmbeddedLoaders(result.Files) {
		g = g.withModelReferences(result)
		g.prepareBindingSymbols(result, enums, softModels)
	}
	return g.emitDataLoaders(result, packageName, enums, softModels, g.embeddedBindingSuffix(result, enums)).source
}

func (g *GeneratorContext) emitDataLoaders(result *semantic.Result, packageName string, enums map[string]bool, externalSoftModels map[string]bool, embeddedSuffix string) generatedLoaders {
	var inputs dataLoaderInputs
	plan := g.bindingPlan
	if g.bindingSource != result {
		plan = nil
	}
	if plan != nil && plan.loaders != nil {
		inputs = *plan.loaders
	} else {
		inputs = g.collectDataLoaderInputs(result, enums, externalSoftModels)
	}
	if !inputs.needed() {
		return generatedLoaders{}
	}
	extensions := g.planExtensionLoads(result, inputs)
	extensions.embeddedSuffix = embeddedSuffix
	embedded := g.needsEmbeddedLoaders(result.Files)
	if embedded || !extensions.plain() {
		extensions.avoidPrivateNameConflicts(plan)
	}
	needsUUID := g.dataLoaderNeedsUUID(inputs.relations, inputs.pkModels, inputs.loadCalls)

	var b strings.Builder
	luxImportOffset := writeDataLoaderHeader(&b, packageName, inputs.hasRemote, needsUUID, extensions)
	seenTypes := make(map[string]bool)
	generateRelationLoaderTypes(&b, inputs.relations, seenTypes)
	g.generateExtendLoaderTypes(&b, inputs.pkModels, seenTypes)
	generateNamedLoaderTypes(&b, inputs.loadCalls, seenTypes)
	computed := g.generateLoadersStruct(&b, inputs, extensions)
	if plan != nil {
		for _, loader := range computed {
			name := loader.model.Name
			g.addComputedBindingSymbol(name)
			plan.computed[name] = append(plan.computed[name], loader.name)
		}
	}
	imports := g.generateDefaultLoaders(&b, inputs.relations, inputs.softModels, inputs.pkModels, inputs.loadCalls, computed, embedded, extensions)
	imports |= g.generateRemoteLoaders(&b, result, inputs, computed, extensions)
	if plan != nil && plan.storedBatch != nil {
		g.writeStoredBatchProjections(&b, plan.storedBatch, enums)
	}

	var source []byte
	if imports.has("lux") {
		const luxImport = "\t\"github.com/light-speak/luxo/pkg/lux\"\n"
		text := b.String()
		source = joinGeneratedSource(text[:luxImportOffset], luxImport, text[luxImportOffset:])
	} else {
		source = []byte(b.String())
	}
	return generatedLoaders{source: source, computed: len(computed) > 0, embeddedOwner: g.ownsEmbeddedLoaders(result.Files)}
}

func writeDataLoaderHeader(b *strings.Builder, packageName string, remote, needsUUID bool, extensions loaderProjectionPlan) int {
	writeHeader(b, packageName, "dataloader.gen.go")
	b.WriteString("import (\n\t\"context\"\n")
	if remote {
		b.WriteString("\t\"fmt\"\n")
	}
	b.WriteByte('\n')
	luxImportOffset := b.Len()
	b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/dataloader\"\n")
	if len(extensions.local) > 0 {
		b.WriteByte('\t')
		if extensions.prefix != "" {
			b.WriteString(extensions.prefix)
			b.WriteString("errors ")
		}
		b.WriteString("\"github.com/light-speak/luxo/pkg/lux/errors\"\n")
	}
	b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/selection\"\n")
	if needsUUID {
		b.WriteString("\t\"github.com/google/uuid\"\n")
	}
	if remote {
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/api\"\n")
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/codec\"\n")
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/luvia\"\n")
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/rpc\"\n")
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/schema\"\n")
	}
	b.WriteString(")\n\n")
	return luxImportOffset
}

func (g *GeneratorContext) usesStoredBatchProjection(model *ast.ModelDecl) bool {
	if model == nil || g.events == nil || g.modelDeclarations[model.Name] != nil || g.events.embeddedModels[model.Name].owner == nil {
		return false
	}
	return g.events.embedsModelRelations(&ast.ExtendDecl{Name: model.Name, Fields: model.Fields})
}

type storedBatchProjectionPlan struct {
	prefix string
	models []*ast.ModelDecl
	views  map[string]bool // The value is true for a model read directly through this view.
	output map[string]*columnOmissions
}

func (g *GeneratorContext) planStoredBatchProjections(result *semantic.Result, symbols *bindingSymbolPlan) *storedBatchProjectionPlan {
	if !g.needsEmbeddedLoaders(result.Files) {
		return nil
	}
	_, owned := collectHandlerModels(result)
	models := g.collectSelectionModels(result, owned)
	available := make(map[string]*ast.ModelDecl, len(models))
	for _, model := range models {
		available[model.Name] = model
	}
	views := make(map[string]bool)
	var output map[string]*columnOmissions
	for _, model := range models {
		if g.modelDeclarations[model.Name] == nil {
			if state := ownerOutputState(model, g.events.embeddedModels[model.Name].outputFields); state != nil {
				if output == nil {
					output = make(map[string]*columnOmissions)
				}
				output[model.Name] = state
			}
		}
		if g.usesStoredBatchProjection(model) {
			addStoredBatchProjection(model, available, views)
			views[model.Name] = true
		}
	}
	if len(views) == 0 && len(output) == 0 {
		return nil
	}
	models = slices.DeleteFunc(models, func(model *ast.ModelDecl) bool {
		_, used := views[model.Name]
		return !used
	})
	// Use the same prefix for roots and children, including cycles. Only
	// move the package symbols when this module actually has a collision.
	prefix := "storedBatchProjection"
	for slices.ContainsFunc(models, func(m *ast.ModelDecl) bool { return symbols.contains(prefix + m.Name) }) {
		prefix = "_" + prefix
	}
	return &storedBatchProjectionPlan{prefix: prefix, models: models, views: views, output: output}
}

func addStoredBatchProjection(model *ast.ModelDecl, available map[string]*ast.ModelDecl, views map[string]bool) {
	if _, planned := views[model.Name]; planned {
		return
	}
	views[model.Name] = false
	for _, field := range model.Fields {
		if field.Type != nil && available[field.Type.Name] != nil {
			addStoredBatchProjection(available[field.Type.Name], available, views)
		}
	}
}

// Nil on a model or relation selects its visible stored fields. Expand only
// the consumer's declared view, before another caller merges its selections.
func (g *GeneratorContext) writeStoredBatchProjections(b *strings.Builder, plan *storedBatchProjectionPlan, enums map[string]bool) {
	var relations strings.Builder
	for _, model := range plan.models {
		g.writeStoredBatchProjection(b, &relations, plan, model, enums)
	}
	if relations.Len() != 0 {
		writeStringParts(b, "\nfunc init() {\n", relations.String(), "}\n")
	}
}

func (g *GeneratorContext) writeStoredBatchProjection(b, relations *strings.Builder, plan *storedBatchProjectionPlan, model *ast.ModelDecl, enums map[string]bool) {
	writeStringParts(b, "\nvar ", plan.prefix, model.Name, " = selection.ReadProjection{Stored: []*selection.Field{\n")
	policies := g.projectionFields(model.Name)
	children := 0
	for _, field := range model.Fields {
		if field.Type == nil || field.Computed != nil || policies[field.Name].hideFromSchema || hasDirective(field.Directives, "hidden") || hasDirective(field.Directives, "internal") {
			continue
		}
		if !isRelationField(field, enums) {
			b.WriteString("\t{Name: ")
			writeGoString(b, field.Name)
			b.WriteString("},\n")
		} else if _, used := plan.views[field.Type.Name]; used {
			writeStringParts(relations, "\t", plan.prefix, model.Name, ".Children[")
			writeGoString(relations, field.Name)
			writeStringParts(relations, "] = ", plan.prefix, field.Type.Name, "\n")
			children++
		}
	}
	writeStringParts(b, "}, Children: make(map[string]selection.ReadProjection, ", strconv.Itoa(children), ")}\n")
}

func (g *GeneratorContext) needsEmbeddedLoaders(files []*ast.File) bool {
	if g.events == nil || len(g.events.embeddedModels) == 0 {
		return false
	}
	for _, file := range files {
		for _, extension := range file.Extends {
			if g.events.ModelModule[extension.Name] != moduleNameFromFile(file.Name) && g.events.embedsModelRelations(extension) {
				return true
			}
		}
	}
	return false
}

func (g *GeneratorContext) ownsEmbeddedLoaders(files []*ast.File) bool {
	if g.events == nil || len(g.events.embeddedModels) == 0 {
		return false
	}
	for _, file := range files {
		for _, model := range file.Models {
			if g.events.embeddedModels[model.Name].owner != nil {
				return true
			}
		}
	}
	return false
}

func (g *GeneratorContext) collectDataLoaderInputs(result *semantic.Result, enums map[string]bool, externalSoftModels map[string]bool) dataLoaderInputs {
	var inputs dataLoaderInputs

	if len(externalSoftModels) > 0 {
		inputs.softModels = make(map[string]bool, len(externalSoftModels))
		for k, v := range externalSoftModels {
			if v {
				inputs.softModels[k] = true
			}
		}
	}
	for _, file := range result.Files {
		for _, m := range file.Models {
			if isSoftDelete(m) {
				if inputs.softModels == nil {
					inputs.softModels = make(map[string]bool)
				}
				inputs.softModels[m.Name] = true
			}
			rels := g.analyzeRelations(m, enums)
			n := 0
			for i := range rels {
				if rels[i].Type == Via {
					continue
				}
				rels[i].RemoteKeyNullable = relationRemoteKeyNullable(result, rels[i])
				if n != i {
					rels[n] = rels[i]
				}
				n++
			}
			rels = rels[:n]
			if len(rels) > 0 {
				inputs.relations = append(inputs.relations, modelRelations{m.Name, rels})
			}
		}
	}

	inputs.collectLoadCalls(g, result)
	inputs.hasRemote = inputs.hasRemote || len(inputs.remotePKModels) > 0
	return inputs
}

func (inputs *dataLoaderInputs) collectLoadCalls(g *GeneratorContext, result *semantic.Result) {
	inputs.remotePKModels = collectExtendModels(result)
	inputs.pkModels = slices.Clip(inputs.remotePKModels)
	for _, call := range collectLoadCalls(result) {
		if len(call.argNames) > 0 {
			inputs.loadCalls = append(inputs.loadCalls, call)
			inputs.hasRemote = inputs.hasRemote || g.isRemoteLoadCall(call)
			continue
		}
		if !slices.Contains(inputs.pkModels, call.modelName) {
			inputs.pkModels = append(inputs.pkModels, call.modelName)
		}
		if g.isRemoteLoadCall(call) && !slices.Contains(inputs.remotePKModels, call.modelName) {
			inputs.remotePKModels = append(inputs.remotePKModels, call.modelName)
		}
	}
}

func generateRelationLoaderTypes(b *strings.Builder, relations []modelRelations, seenTypes map[string]bool) {
	for _, mr := range relations {
		for _, rel := range mr.relations {
			typeName := loaderTypeName(mr.modelName, rel)
			if seenTypes[typeName] {
				continue
			}
			seenTypes[typeName] = true
			generateLoaderType(b, mr.modelName, rel)
		}
	}
}

func (g *GeneratorContext) generateExtendLoaderTypes(b *strings.Builder, extendModels []string, seenTypes map[string]bool) {
	for _, name := range extendModels {
		typeName := "Extend" + name + "ByIdLoader"
		if !seenTypes[typeName] {
			seenTypes[typeName] = true
			fmt.Fprintf(b, "// %s is the batch function for loading %s by primary key.\n", typeName, name)
			fmt.Fprintf(b, "type %s = dataloader.BatchFn[%s, *%s]\n\n", typeName, g.externalModelIDGoType(name), name)
		}
	}
}

// Composite loader keys cross package boundaries; their source names still
// identify the model fields and the parameters sent on the wire.
func namedLoadKeyField(fields []string, field string) string {
	if !strings.HasPrefix(field, "_") {
		return str.Capitalize(field)
	}
	name := "LuxoKey" + strconv.Itoa(len(field)) + field
	for slices.ContainsFunc(fields, func(other string) bool {
		return str.Capitalize(other) == name
	}) {
		name += "_"
	}
	return name
}

func generateNamedLoaderTypes(b *strings.Builder, loadCalls []loadCallInfo, seenTypes map[string]bool) {
	for _, lc := range loadCalls {
		loaderName := loaderNameFromLoadCall(lc)
		typeName := loaderName + "Loader"
		if seenTypes[typeName] {
			continue
		}
		seenTypes[typeName] = true

		if len(lc.argNames) == 1 {
			// Single FK: BatchFn[<keyType>, []*Post]
			fmt.Fprintf(b, "// %s is the batch function for %s.load(%s: ...).\n", typeName, lc.modelName, lc.argNames[0])
			fmt.Fprintf(b, "type %s = dataloader.BatchFn[%s, []*%s]\n\n", typeName, lc.argTypes[0], lc.modelName)
		} else {
			// Composite key: generate key struct + BatchFn
			keyType := namedLoadKeyType(loaderName)
			fmt.Fprintf(b, "// %s is the composite key for %s.load(%s).\n", keyType, lc.modelName, strings.Join(lc.argNames, ", "))
			fmt.Fprintf(b, "type %s struct {\n", keyType)
			for i, arg := range lc.argNames {
				// Field type resolved from the model declaration (FK → int64, etc.).
				fmt.Fprintf(b, "\t%s %s\n", namedLoadKeyField(lc.argNames, arg), lc.argTypes[i])
			}
			fmt.Fprintf(b, "}\n\n")
			fmt.Fprintf(b, "// %s is the batch function for %s.load(%s).\n", typeName, lc.modelName, strings.Join(lc.argNames, ", "))
			fmt.Fprintf(b, "type %s = dataloader.BatchFn[%s, []*%s]\n\n", typeName, keyType, lc.modelName)
		}
	}
}

// generateLoaderType generates the BatchFn type alias for a relation.
func generateLoaderType(b *strings.Builder, modelName string, rel Relation) {
	loaderName := loaderTypeName(modelName, rel)
	localGoType := rel.KeyGoType
	if rel.IsList {
		fmt.Fprintf(b, "// %s is the batch function for %s.%s (hasMany).\n", loaderName, modelName, rel.FieldName)
		fmt.Fprintf(b, "type %s = dataloader.BatchFn[%s, []*%s]\n\n", loaderName, localGoType, rel.TargetName)
	} else {
		fmt.Fprintf(b, "// %s is the batch function for %s.%s (%s).\n", loaderName, modelName, rel.FieldName, relTypeName(rel.Type))
		fmt.Fprintf(b, "type %s = dataloader.BatchFn[%s, *%s]\n\n", loaderName, localGoType, rel.TargetName)
	}
}

// loaderEntry is a deduplicated loader for code generation.
type loaderEntry struct {
	fieldName string
	typeName  string
	rel       Relation
}

// deduplicateLoaders returns unique loaders across all relations.
func deduplicateLoaders(allRelations []modelRelations) []loaderEntry {
	seen := make(map[string]bool)
	var entries []loaderEntry
	for _, mr := range allRelations {
		for _, rel := range mr.relations {
			name := loaderFieldName(mr.modelName, rel)
			if seen[name] {
				continue
			}
			seen[name] = true
			entries = append(entries, loaderEntry{
				fieldName: name,
				typeName:  loaderTypeName(mr.modelName, rel),
				rel:       rel,
			})
		}
	}
	return entries
}

// generateLoadersStruct generates the Loaders struct with actual Loader instances.
func (g *GeneratorContext) generateLoadersStruct(b *strings.Builder, inputs dataLoaderInputs, extensions loaderProjectionPlan) []computedLoader {
	extendModels, fkLoadCalls := inputs.pkModels, inputs.loadCalls
	entries := deduplicateLoaders(inputs.relations)
	slots := g.loaderBindingSlots(entries, extendModels, fkLoadCalls)
	computed := g.computedLoaders(inputs, slots[len(entries):])
	writeLoaderDeclarations(b, slots, computed...)
	writeCustomLoaderTransactionFactory(b)

	// Constructor
	b.WriteString("// NewLoaders creates Loaders from batch functions.\n")
	b.WriteString("func NewLoaders(cfg dataloader.Config,\n")
	var params []string
	for _, e := range entries {
		params = append(params, fmt.Sprintf("\t%sFn %s", str.LowerFirst(e.fieldName), e.typeName))
	}
	for _, name := range extendModels {
		params = append(params, fmt.Sprintf("\textend%sFn Extend%sByIdLoader", name, name))
	}
	for _, lc := range fkLoadCalls {
		loaderName := loaderNameFromLoadCall(lc)
		typeName := loaderName + "Loader"
		params = append(params, fmt.Sprintf("\t%sFn %s", str.LowerFirst(loaderName), typeName))
	}
	b.WriteString(strings.Join(params, ",\n"))
	b.WriteString(",\n) Loaders {\n")
	loaderProjectionPlan{}.writeLoaders(b, entries, inputs)
	extensions.write(b, params, entries, inputs)
	generateEnsureFieldHelper(b)

	b.WriteString("// SetLoaders injects DataLoader instances into the App.\n")
	b.WriteString("func (a *App) SetLoaders(l Loaders) {\n")
	for _, loader := range computed {
		loader.writeAdapter(b)
	}
	b.WriteString("\ta.loaders = l\n")
	b.WriteString("}\n\n")
	return computed
}

type loaderBindingSlot struct {
	name      string
	valueType string
}

func (g *GeneratorContext) loaderBindingSlots(entries []loaderEntry, extends []string, calls []loadCallInfo) []loaderBindingSlot {
	slots := make([]loaderBindingSlot, 0, len(entries)+len(extends)+len(calls))
	for _, entry := range entries {
		value := "*" + entry.rel.TargetName
		if entry.rel.IsList {
			value = "[]*" + entry.rel.TargetName
		}
		slots = append(slots, loaderBindingSlot{entry.fieldName, fmt.Sprintf("*dataloader.Loader[%s, %s]", entry.rel.KeyGoType, value)})
	}
	for _, name := range extends {
		slots = append(slots, loaderBindingSlot{"Extend" + name, fmt.Sprintf("*dataloader.Loader[%s, *%s]", g.externalModelIDGoType(name), name)})
	}
	for _, call := range calls {
		name := loaderNameFromLoadCall(call)
		var key string
		if len(call.argNames) == 1 {
			key = call.argTypes[0]
		} else {
			key = namedLoadKeyType(name)
		}
		slots = append(slots, loaderBindingSlot{name, fmt.Sprintf("*dataloader.Loader[%s, []*%s]", key, call.modelName)})
	}
	return slots
}

func writeLoaderDeclarations(b *strings.Builder, slots []loaderBindingSlot, computed ...computedLoader) {
	var fields strings.Builder
	for _, slot := range slots {
		fmt.Fprintf(&fields, "\t%s %s\n", slot.name, slot.valueType)
	}
	b.WriteString("// Loaders holds DataLoader instances for all relations.\n")
	b.WriteString("type Loaders struct {\n\trebind func(*App) Loaders\n\tbound loaderBinding\n")
	for _, loader := range computed {
		fmt.Fprintf(b, "\tresolved%s %s\n", loader.name, loader.valueType)
	}
	for _, loader := range computed {
		fmt.Fprintf(b, "\tcustom%s bool\n", loader.name)
	}
	b.WriteString(fields.String())
	b.WriteString("}\n\n// loaderBinding is the exact loader set covered by a transaction factory.\n")
	b.WriteString("type loaderBinding struct {\n")
	b.WriteString(fields.String())
	b.WriteString("}\n\nfunc (l *Loaders) binding() loaderBinding {\n\treturn loaderBinding{\n")
	for _, slot := range slots {
		fmt.Fprintf(b, "\t\t%s: l.%s,\n", slot.name, slot.name)
	}
	b.WriteString("\t}\n}\n\n")
}

func writeCustomLoaderTransactionFactory(b *strings.Builder) {
	b.WriteString("// WithTransactionFactory binds custom loaders to each transaction's App.\n")
	b.WriteString("// The factory must create fresh loaders using tx, never captured outer clients.\n")
	b.WriteString("// Transaction loaders must finish dispatch before Tx returns (for example, MaxBatch=1).\n")
	b.WriteString("func (l Loaders) WithTransactionFactory(factory func(tx *App) Loaders) Loaders {\n")
	b.WriteString("\tl.rebind = factory\n\tl.bound = l.binding()\n\treturn l\n}\n\n")
	b.WriteString("func (l *Loaders) transactionFactoryRequired() bool {\n")
	b.WriteString("\tif l.rebind != nil { return l.bound != l.binding() }\n")
	b.WriteString("\treturn l.binding() != (loaderBinding{})\n}\n\n")
}

// generateDefaultLoaders generates NewDefaultLoaders that uses the module's own Clients.
func (g *GeneratorContext) generateDefaultLoaders(b *strings.Builder, allRelations []modelRelations, softModels map[string]bool, extendModels []string, fkLoadCalls []loadCallInfo, computed []computedLoader, embedded bool, extensions loaderProjectionPlan) generatedImports {
	b.WriteString("// NewDefaultLoaders creates Loaders with default batch functions using the module's Clients.\n")
	b.WriteString("// Used in embedded mode — all models share the same database.\n")
	b.WriteString("func NewDefaultLoaders(app *App, cfg dataloader.Config) Loaders {\n")
	constructor := "NewDefaultLoaders(tx, cfg)"
	if embedded {
		fmt.Fprintf(b, "\treturn NewEmbeddedLoaders%s(app, cfg, EmbeddedLoaderBindings%s{})\n}\n\n", extensions.embeddedSuffix, extensions.embeddedSuffix)
		g.writeEmbeddedLoaderBindings(b, allRelations, extendModels, fkLoadCalls, extensions.embeddedSuffix)
		constructor = "NewEmbeddedLoaders(tx, cfg, bindings)"
		if extensions.embeddedSuffix != "" {
			constructor = "NewEmbeddedLoaders" + extensions.embeddedSuffix + "(tx, cfg, bindings)"
		}
	}
	extensions.startConstructor(b, false)

	var imports generatedImports
	seen := make(map[string]bool)
	for _, mr := range allRelations {
		for _, rel := range mr.relations {
			name := loaderFieldName(mr.modelName, rel)
			if seen[name] {
				continue
			}
			seen[name] = true
			imports |= extensions.writeDefaultBatch(b, embedded, name, func(out *strings.Builder) generatedImports {
				return g.generateBatchFunc(out, mr.modelName, rel, softModels[rel.TargetName])
			})
		}
	}

	// Primary-key batch functions for local and extended models
	for _, name := range extendModels {
		var binding string
		if embedded {
			binding = "Extend" + name
		}
		imports |= extensions.writeDefaultBatch(b, embedded, binding, func(out *strings.Builder) generatedImports {
			return g.generateExtendByPKBatchFunc(out, name, softModels[name])
		})
	}

	// FK/multi-condition batch functions from load() calls
	for _, lc := range fkLoadCalls {
		var binding string
		if embedded {
			binding = loaderNameFromLoadCall(lc)
		}
		imports |= extensions.writeDefaultBatch(b, embedded, binding, func(out *strings.Builder) generatedImports {
			return g.generateFKLoadBatchFunc(out, lc, softModels[lc.modelName])
		})
	}

	b.WriteString("\t)\n")
	writeLoaderTransactionFactory(b, constructor, computed)
	b.WriteString("}\n")
	if embedded {
		fmt.Fprintf(b, embeddedBatchBinder, extensions.prefix)
	}
	return imports
}

func (g *GeneratorContext) writeEmbeddedLoaderBindings(b *strings.Builder, relations []modelRelations, models []string, calls []loadCallInfo, suffix string) {
	fmt.Fprintf(b, "// EmbeddedLoaderBindings%s replaces batch reads selected by the application entry.\ntype EmbeddedLoaderBindings%s struct {\n", suffix, suffix)
	for _, slot := range g.loaderBindingSlots(deduplicateLoaders(relations), models, calls) {
		batch := strings.Replace(slot.valueType, "*dataloader.Loader[", "dataloader.BatchFn[", 1)
		fmt.Fprintf(b, "\t%s func(*App, %s) %s\n", embeddedBindingFieldName(slot.name), batch, batch)
	}
	b.WriteString("}\n\n")
	fmt.Fprintf(b, `// NewEmbeddedLoaders%s preserves the application's batch bindings across transactions.
func NewEmbeddedLoaders%s(app *App, cfg dataloader.Config, bindings EmbeddedLoaderBindings%s) Loaders {
`, suffix, suffix, suffix)
}

func (plan loaderProjectionPlan) writeDefaultBatch(b *strings.Builder, embedded bool, name string, emit func(*strings.Builder) generatedImports) generatedImports {
	if !embedded {
		return emit(b)
	}
	var batch strings.Builder
	imports := emit(&batch)
	fmt.Fprintf(b, "\t\t%sbindEmbeddedBatch(app, bindings.%s,\n%s),\n", plan.prefix, embeddedBindingFieldName(name), strings.TrimSuffix(batch.String(), ",\n"))
	return imports
}

const embeddedBatchBinder = `
func %sbindEmbeddedBatch[K comparable, V any](app *App, bind func(*App, dataloader.BatchFn[K, V]) dataloader.BatchFn[K, V], fallback dataloader.BatchFn[K, V]) dataloader.BatchFn[K, V] {
	if bind == nil { return fallback }
	return bind(app, fallback)
}
`

func writeLoaderTransactionFactory(b *strings.Builder, constructor string, computed []computedLoader) {
	for _, loader := range computed {
		fmt.Fprintf(b, "\tloaders.resolved%s = loaders.%s\n", loader.name, loader.name)
	}
	b.WriteString("\treturn loaders.WithTransactionFactory(func(tx *App) Loaders {\n")
	b.WriteString("\t\t// Dispatch on the caller before transaction completion, without a batch window.\n")
	b.WriteString("\t\tcfg := cfg\n")
	b.WriteString("\t\tcfg.MaxBatch = 1\n")
	fmt.Fprintf(b, "\t\treturn %s\n", constructor)
	b.WriteString("\t})\n")
}

// generateFKLoadBatchFunc generates a batch function for FK/multi-condition load().
func (g *GeneratorContext) generateFKLoadBatchFunc(b *strings.Builder, lc loadCallInfo, softTarget bool) generatedImports {
	loaderName := loaderNameFromLoadCall(lc)

	fmt.Fprintf(b, "\t\t// %s: %s.load(%s)\n", loaderName, lc.modelName, strings.Join(lc.argNames, ", "))

	var imports generatedImports
	if len(lc.argNames) == 1 {
		// Single FK: match the requested keys on one column.
		col := g.sqlColumn(lc.argNames[0])
		goField := str.Capitalize(lc.argNames[0])
		keyType := lc.argTypes[0]
		fmt.Fprintf(b, "\t\tfunc(ctx context.Context, keys []%s, selected []*selection.Field) (map[%s][]*%s, error) {\n", keyType, keyType, lc.modelName)
		fmt.Fprintf(b, "\t\t\tfields := %s(selected)\n", g.loadSQLColumnSelector(lc.modelName))
		fmt.Fprintf(b, "\t\t\tfields = ensureField(fields, %q)\n", col)
		imports = g.writeBatchQuery(b, "\t\t\t", lc.modelName, batchReadKey{keyType, col, "keys"}, softTarget)
		g.generateModelLoadBatchRows(b, lc.modelName)
		fmt.Fprintf(b, "\t\t\tresult := make(map[%s][]*%s, len(keys))\n", keyType, lc.modelName)
		fmt.Fprintf(b, "\t\t\tfor _, row := range rows {\n")
		fmt.Fprintf(b, "\t\t\t\tresult[row.%s] = append(result[row.%s], row)\n", goField, goField)
		fmt.Fprintf(b, "\t\t\t}\n")
		fmt.Fprintf(b, "\t\t\treturn result, nil\n")
		fmt.Fprintf(b, "\t\t},\n")
	} else {
		// Multi-condition: composite key
		keyType := namedLoadKeyType(loaderName)
		fmt.Fprintf(b, "\t\tfunc(ctx context.Context, keys []%s, selected []*selection.Field) (map[%s][]*%s, error) {\n", keyType, keyType, lc.modelName)
		fmt.Fprintf(b, "\t\t\tfields := %s(selected)\n", g.loadSQLColumnSelector(lc.modelName))

		for _, arg := range lc.argNames {
			col := g.sqlColumn(arg)
			fmt.Fprintf(b, "\t\t\tfields = ensureField(fields, %q)\n", col)
		}
		g.generateCompositeLoadConditions(b, "\t\t\t", lc, false)
		imports = g.writeBatchQuery(b, "\t\t\t", lc.modelName, batchReadKey{}, softTarget)
		g.generateModelLoadBatchRows(b, lc.modelName)

		// Group by composite key
		fmt.Fprintf(b, "\t\t\tresult := make(map[%s][]*%s, len(keys))\n", keyType, lc.modelName)
		fmt.Fprintf(b, "\t\t\tfor _, row := range rows {\n")
		fmt.Fprintf(b, "\t\t\t\tkey := %s{", keyType)
		for i, arg := range lc.argNames {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(b, "%s: row.%s", namedLoadKeyField(lc.argNames, arg), str.Capitalize(arg))
		}
		fmt.Fprintf(b, "}\n")
		fmt.Fprintf(b, "\t\t\t\tresult[key] = append(result[key], row)\n")
		fmt.Fprintf(b, "\t\t\t}\n")
		fmt.Fprintf(b, "\t\t\treturn result, nil\n")
		fmt.Fprintf(b, "\t\t},\n")
	}
	return imports
}

func (g *GeneratorContext) generateModelLoadBatchRows(b *strings.Builder, modelName string) {
	b.WriteString("\t\t\tif err != nil {\n\t\t\t\treturn nil, err\n\t\t\t}\n")
	if modelHasComputedAggregates(g.modelDeclarations[modelName]) {
		// A nil selection means all fields. An explicit empty selection only needs the grouping keys.
		b.WriteString("\t\t\tif selected == nil || len(selected) != 0 {\n")
		fmt.Fprintf(b, "\t\t\t\tif err := resolve%sComputedFields(ctx, app, rows, selected); err != nil {\n", modelName)
		b.WriteString("\t\t\t\t\treturn nil, err\n\t\t\t\t}\n\t\t\t}\n")
	}
}

// The zero value selects a composite read using the emitted tuple conditions.
type batchReadKey struct{ goType, column, keys string }

// Preserve the driver's literal binding for String columns whose
// PostgreSQL representation is not text. Match the actual lookup column,
// including foreign keys and renamed or embedded relation fields.
func (g *GeneratorContext) literalBatchKey(model, column string) bool {
	m, declared := g.modelDeclarations[model]
	if m == nil {
		// An extension without its owner only knows the projected fields.
		// Keep its local fallback independent of the owner's storage type.
		return declared
	}
	for _, f := range m.Fields {
		for _, d := range f.Directives {
			switch d.Name {
			case "inet", "point", "vector":
				if g.sqlColumn(f.Name) == column {
					return true
				}
			}
		}
	}
	return false
}

func (g *GeneratorContext) writeBatchQuery(b *strings.Builder, indent, model string, key batchReadKey, soft bool) generatedImports {
	table := g.sqlTable(model)
	if key.keys == "" {
		if soft {
			writeStringParts(b, indent, "conds = append(conds, ")
			g.writeSoftDeletePredicate(b)
			b.WriteString(")\n")
		}
		writeStringParts(b, indent, "query, args := lux.BuildSelectSQL(")
		writeGoString(b, table)
		writeStringParts(b, ", fields, conds, nil, 0, 0)\n")
		writeStringParts(b, indent, "rows, err := app.DB.QueryRows(ctx, scan", model, ", query, args...)\n")
		return generatedPackageBit("lux")
	}

	kind := strings.TrimSuffix(goTypeToCondField(key.goType), "Field")
	if kind == "String" && g.literalBatchKey(model, key.column) {
		kind = "Literal"
	}
	writeStringParts(b, indent, "rows, err := app.DB.Query", kind, "Batch(ctx, scan", model, ", ")
	writeGoString(b, table)
	b.WriteString(", fields, ")
	writeGoString(b, key.column)
	writeStringParts(b, ", ", key.keys)
	var imports generatedImports
	if soft {
		b.WriteString(", ")
		g.writeSoftDeletePredicate(b)
		imports = generatedPackageBit("lux")
	}
	b.WriteString(")\n")
	return imports
}

func (g *GeneratorContext) writeSoftDeletePredicate(b *strings.Builder) {
	b.WriteString("lux.NewTimeField(")
	writeGoString(b, g.sqlColumn("deletedAt"))
	b.WriteString(").IsNull()")
}

func (g *GeneratorContext) generateCompositeLoadConditions(b *strings.Builder, indent string, call loadCallInfo, parallelKeys bool) {
	lengthExpr := "keys"
	loop := "for i, k := range keys {"
	if parallelKeys {
		lengthExpr = call.argNames[0] + "Keys"
		loop = "for i := range " + lengthExpr + " {"
	}
	fmt.Fprintf(b, "%sgroups := make([]lux.Condition, len(%s))\n", indent, lengthExpr)
	fmt.Fprintf(b, "%s%s\n", indent, loop)
	fmt.Fprintf(b, "%s\tgroups[i] = lux.AllOf(\n", indent)
	for i, argName := range call.argNames {
		valueExpr := argName + "Keys[i]"
		if !parallelKeys {
			valueExpr = "k." + namedLoadKeyField(call.argNames, argName)
		}
		fmt.Fprintf(b, "%s\t\tlux.New%s(%q).Eq(%s),\n", indent,
			goTypeToCondField(call.argTypes[i]), g.sqlColumn(argName), valueExpr)
	}
	fmt.Fprintf(b, "%s\t)\n", indent)
	fmt.Fprintf(b, "%s}\n", indent)
	fmt.Fprintf(b, "%sconds := []lux.Condition{lux.AnyOf(groups...)}\n", indent)
}

// generateRemoteLoaders generates NewRemoteLoaders for cluster mode.
// Same-module relations use local DB. Cross-module (extend) loaders use RPC.
func (g *GeneratorContext) generateRemoteLoaders(b *strings.Builder, result *semantic.Result, inputs dataLoaderInputs, computed []computedLoader, extensions loaderProjectionPlan) generatedImports {
	if !inputs.hasRemote {
		return 0
	}

	encoder := g.writeRemoteDefaults(b, result)
	b.WriteString("// NewRemoteLoaders creates Loaders with RPC-backed batch functions for cross-module models.\n")
	b.WriteString("// Same-module relations use local DB. Cross-module (extend) loaders call remote service.\n")
	b.WriteString("// Used in cluster mode (DEPLOY_MODE=cluster).\n")
	b.WriteString("func NewRemoteLoaders(app *App, rpcClients map[string]*rpc.Client, registry *schema.Schema, cfg dataloader.Config) Loaders {\n")
	extensions.startConstructor(b, true)

	// Same-module relations use the local DB. A belongs-to relation whose target
	// model is owned by another module must use that module's batch-load RPC.
	var imports generatedImports
	seen := make(map[string]bool)
	for _, mr := range inputs.relations {
		for _, rel := range mr.relations {
			name := loaderFieldName(mr.modelName, rel)
			if seen[name] {
				continue
			}
			seen[name] = true
			if g.isRemoteBelongsToRelation(mr.modelName, rel) {
				g.generateRemoteByPKBatchFunc(b, rel.TargetName, encoder, rel.FieldName)
			} else {
				imports |= g.generateBatchFunc(b, mr.modelName, rel, inputs.softModels[rel.TargetName])
			}
		}
	}

	// Local primary-key loads keep the transaction-bound database path.
	for _, name := range inputs.pkModels {
		if slices.Contains(inputs.remotePKModels, name) {
			g.generateRemoteByPKBatchFunc(b, name, encoder, "")
		} else {
			imports |= g.generateExtendByPKBatchFunc(b, name, inputs.softModels[name])
		}
	}

	// Named loads use RPC only when the target model belongs to another module.
	for _, lc := range inputs.loadCalls {
		if g.isRemoteLoadCall(lc) {
			g.generateRemoteNamedLoadBatchFunc(b, lc, encoder)
		} else {
			imports |= g.generateFKLoadBatchFunc(b, lc, inputs.softModels[lc.modelName])
		}
	}

	b.WriteString("\t)\n")
	writeLoaderTransactionFactory(b, "NewRemoteLoaders(tx, rpcClients, registry, cfg)", computed)
	b.WriteString("}\n\n")
	return imports
}

// generateRemoteByPKBatchFunc generates an RPC-backed batch function for cross-module PK loads.
func (g *GeneratorContext) generateRemoteByPKBatchFunc(b *strings.Builder, modelName, encoder, fieldName string) {
	keyType := g.externalModelIDGoType(modelName)
	idField := g.externalModelIDFieldName(modelName)
	idGoName := str.Capitalize(idField)
	fmt.Fprintf(b, "\t\t// Extend %s: RPC batch load (cluster mode)\n", modelName)
	fmt.Fprintf(b, "\t\tfunc(ctx context.Context, keys []%s, fields []*selection.Field) (map[%s]*%s, error) {\n", keyType, keyType, modelName)
	fmt.Fprintf(b, "\t\t\tclient := rpcClients[%q]\n", g.remoteModelModule(modelName))
	fmt.Fprintf(b, "\t\t\tif client == nil {\n")
	fmt.Fprintf(b, "\t\t\t\treturn nil, fmt.Errorf(\"no RPC client for module %%s\", %q)\n", g.remoteModelModule(modelName))
	fmt.Fprintf(b, "\t\t\t}\n")
	fmt.Fprintf(b, "\t\t\tfields = selection.EnsureField(fields, %q)\n", idField)
	generateRemoteFieldMask(b, modelName, encoder)
	// Encode keys as one canonical typed list param.
	fmt.Fprintf(b, "\t\t\tvar enc codec.Encoder\n")
	svcName := "svc:batchLoad:" + modelName
	generateRemoteKeyEncoding(b, g.externalModelIDTypeName(modelName), g.apiParamID(svcName, "keys"))
	fmt.Fprintf(b, "\t\t\tenc.WriteEnd()\n")
	apiID := g.apiID(svcName)
	fmt.Fprintf(b, "\t\t\tresp, err := client.CallWithMaskTargetContext(ctx, luvia.BearerToken(ctx), %d, selectionMask, enc.Bytes(), rpc.TraceTarget{Operation: %q, Field: %q, Selection: selection.Format(fields), Dependency: api.TraceDependencySequential})\n", apiID, svcName, fieldName)
	fmt.Fprintf(b, "\t\t\tif err != nil {\n\t\t\t\treturn nil, err\n\t\t\t}\n")
	// Decode response: [varint count][model1 ReadLuxo][model2 ReadLuxo]...
	fmt.Fprintf(b, "\t\t\tcount, n := codec.ReadArrayHeader(resp, 0)\n")
	fmt.Fprintf(b, "\t\t\tif n <= 0 || count > len(keys) || !codec.HasElementBytes(resp, n, count, 2) {\n\t\t\t\treturn nil, fmt.Errorf(\"invalid batch response\")\n\t\t\t}\n")
	fmt.Fprintf(b, "\t\t\tresult := make(map[%s]*%s, count)\n", keyType, modelName)
	fmt.Fprintf(b, "\t\t\tdec := codec.NewDecoder(resp[n:])\n")
	fmt.Fprintf(b, "\t\t\tfor i := 0; i < count; i++ {\n")
	fmt.Fprintf(b, "\t\t\t\titem := &%s{}\n", modelName)
	fmt.Fprintf(b, "\t\t\t\titem.ReadLuxo(dec)\n")
	b.WriteString("\t\t\t\tif err := dec.Err(); err != nil { return nil, err }\n")
	fmt.Fprintf(b, "\t\t\t\tresult[item.%s] = item\n", idGoName)
	fmt.Fprintf(b, "\t\t\t}\n")
	b.WriteString("\t\t\tif err := dec.Finish(); err != nil { return nil, err }\n")
	fmt.Fprintf(b, "\t\t\treturn result, nil\n")
	fmt.Fprintf(b, "\t\t},\n")
}

func (g *GeneratorContext) isRemoteBelongsToRelation(modelName string, relation Relation) bool {
	if g.events == nil || relation.Type != BelongsTo {
		return false
	}
	sourceModule := g.events.ModelModule[modelName]
	targetModule := g.events.ModelModule[relation.TargetName]
	return sourceModule != "" && targetModule != "" && sourceModule != targetModule &&
		relation.RemoteKey == g.externalModelIDFieldName(relation.TargetName)
}

// generateRemoteNamedLoadBatchFunc generates an RPC-backed batch function for
// Model.load(field: value, ...). The service returns one length-prefixed group
// per requested key so the caller never needs hidden grouping fields.
func (g *GeneratorContext) generateRemoteNamedLoadBatchFunc(b *strings.Builder, call loadCallInfo, encoder string) {
	loaderName := loaderNameFromLoadCall(call)
	keyType := call.argTypes[0]
	if len(call.argNames) > 1 {
		keyType = namedLoadKeyType(loaderName)
	}
	fmt.Fprintf(b, "\t\t// %s: RPC named load (cluster mode)\n", loaderName)
	fmt.Fprintf(b, "\t\tfunc(ctx context.Context, keys []%s, fields []*selection.Field) (map[%s][]*%s, error) {\n", keyType, keyType, call.modelName)
	moduleName := g.remoteModelModule(call.modelName)
	fmt.Fprintf(b, "\t\t\tclient := rpcClients[%q]\n", moduleName)
	fmt.Fprintf(b, "\t\t\tif client == nil { return nil, fmt.Errorf(\"no RPC client for module %%s\", %q) }\n", moduleName)
	generateRemoteFieldMask(b, call.modelName, encoder)
	if len(call.argNames) > 1 {
		for i, argName := range call.argNames {
			fmt.Fprintf(b, "\t\t\t%sKeys := make([]%s, len(keys))\n", argName, call.argTypes[i])
		}
		b.WriteString("\t\t\tfor i, key := range keys {\n")
		for _, argName := range call.argNames {
			fmt.Fprintf(b, "\t\t\t\t%sKeys[i] = key.%s\n", argName, namedLoadKeyField(call.argNames, argName))
		}
		b.WriteString("\t\t\t}\n")
	}
	b.WriteString("\t\t\tvar enc codec.Encoder\n")
	serviceName := loadServiceName(call)
	for i, argName := range call.argNames {
		keysName := "keys"
		if len(call.argNames) > 1 {
			keysName = argName + "Keys"
		}
		generateRemoteArrayEncoding(b, g.apiParamID(serviceName, argName), call.argTypeNames[i], keysName)
	}
	b.WriteString("\t\t\tenc.WriteEnd()\n")
	fmt.Fprintf(b, "\t\t\tresp, err := client.CallWithMaskTargetContext(ctx, luvia.BearerToken(ctx), %d, selectionMask, enc.Bytes(), rpc.TraceTarget{Operation: %q, Selection: selection.Format(fields), Dependency: api.TraceDependencySequential})\n", g.apiID(serviceName), serviceName)
	b.WriteString("\t\t\tif err != nil { return nil, err }\n")
	b.WriteString("\t\t\tgroupCount, n := codec.ReadVarint(resp, 0)\n")
	b.WriteString("\t\t\tif n <= 0 || groupCount != uint64(len(keys)) || !codec.HasElementBytes(resp, n, len(keys), 1) { return nil, fmt.Errorf(\"invalid grouped load response\") }\n")
	fmt.Fprintf(b, "\t\t\tresult := make(map[%s][]*%s, len(keys))\n", keyType, call.modelName)
	b.WriteString("\t\t\toff := n\n")
	b.WriteString("\t\t\tfor i, key := range keys {\n")
	b.WriteString("\t\t\t\titemCount, consumed := codec.ReadArrayHeader(resp, off)\n")
	b.WriteString("\t\t\t\tif consumed <= 0 || !codec.HasElementBytes(resp, off+consumed, itemCount, 3) { return nil, fmt.Errorf(\"invalid grouped load response at key %d\", i) }\n")
	b.WriteString("\t\t\t\toff += consumed\n")
	fmt.Fprintf(b, "\t\t\t\titems := make([]*%s, 0, itemCount)\n", call.modelName)
	b.WriteString("\t\t\t\tfor j := 0; j < itemCount; j++ {\n")
	b.WriteString("\t\t\t\t\traw, size := codec.ReadBytes(resp, off)\n")
	b.WriteString("\t\t\t\t\tif size == 0 { return nil, fmt.Errorf(\"invalid grouped load item at key %d\", i) }\n")
	b.WriteString("\t\t\t\t\toff += size\n")
	fmt.Fprintf(b, "\t\t\t\t\titem := &%s{}\n", call.modelName)
	b.WriteString("\t\t\t\t\tdec := codec.NewDecoder(raw)\n")
	b.WriteString("\t\t\t\t\titem.ReadLuxo(dec)\n")
	b.WriteString("\t\t\t\t\tif err := dec.Finish(); err != nil { return nil, err }\n")
	b.WriteString("\t\t\t\t\titems = append(items, item)\n")
	b.WriteString("\t\t\t\t}\n")
	b.WriteString("\t\t\t\tresult[key] = items\n")
	b.WriteString("\t\t\t}\n")
	b.WriteString("\t\t\tif off != len(resp) { return nil, fmt.Errorf(\"trailing grouped load data\") }\n")
	b.WriteString("\t\t\treturn result, nil\n")
	b.WriteString("\t\t},\n")
}

// generateExtendByPKBatchFunc generates a load-by-primary-key batch function for a cross-module model.
// User.load(id) batches lookups on the users table's primary key.
func (g *GeneratorContext) generateExtendByPKBatchFunc(b *strings.Builder, modelName string, soft bool) generatedImports {
	keyType := g.externalModelIDGoType(modelName)
	idField := g.externalModelIDFieldName(modelName)
	idColumn := g.sqlColumn(idField)
	idGoName := str.Capitalize(idField)

	fmt.Fprintf(b, "\t\t// %s: load by primary key\n", modelName)
	fmt.Fprintf(b, "\t\tfunc(ctx context.Context, keys []%s, selected []*selection.Field) (map[%s]*%s, error) {\n", keyType, keyType, modelName)
	fmt.Fprintf(b, "\t\t\tfields := %s(selected)\n", g.loadSQLColumnSelector(modelName))
	fmt.Fprintf(b, "\t\t\tfields = ensureField(fields, %q)\n", idColumn)
	imports := g.writeBatchQuery(b, "\t\t\t", modelName, batchReadKey{keyType, idColumn, "keys"}, soft)
	g.generateModelLoadBatchRows(b, modelName)
	fmt.Fprintf(b, "\t\t\tresult := make(map[%s]*%s, len(keys))\n", keyType, modelName)
	fmt.Fprintf(b, "\t\t\tfor _, row := range rows {\n")
	fmt.Fprintf(b, "\t\t\t\tresult[row.%s] = row\n", idGoName)
	fmt.Fprintf(b, "\t\t\t}\n")
	fmt.Fprintf(b, "\t\t\treturn result, nil\n")
	fmt.Fprintf(b, "\t\t},\n")
	return imports
}

func generateRemoteKeyEncoding(b *strings.Builder, typeName string, fieldID int) {
	writeRemoteArrayEncoding(b, fieldID, typeName, "keys")
}

func generateRemoteArrayEncoding(b *strings.Builder, fieldID int, typeName, keysName string) {
	writeRemoteArrayEncoding(b, fieldID, typeName, keysName)
}

func writeRemoteArrayEncoding(b *strings.Builder, fieldID int, typeName, keysName string) {
	switch typeName {
	case "String":
		writeBinaryCall(b, "\t\t\t", fmt.Sprintf("enc.WriteFieldStringArray(%d, %s)", fieldID, keysName), "return nil, err")
	case "UUID":
		fmt.Fprintf(b, "\t\t\tenc.WriteFieldHeader(%d)\n", fieldID)
		writeBinaryCall(b, "\t\t\t", fmt.Sprintf("enc.WriteArrayHeader(len(%s))", keysName), "return nil, err")
		fmt.Fprintf(b, "\t\t\tfor _, key := range %s { enc.WriteUUID([16]byte(key)) }\n", keysName)
	default:
		writeBinaryCall(b, "\t\t\t", fmt.Sprintf("enc.WriteFieldIntArray(%d, %s)", fieldID, keysName), "return nil, err")
	}
}

func (g *GeneratorContext) externalModelIDGoType(modelName string) string {
	return mapBaseType(g.externalModelIDTypeName(modelName))
}

func dataLoaderNeedsUUID(allRelations []modelRelations, extendModels []string, loadCalls []loadCallInfo) bool {
	return defaultGenerator().dataLoaderNeedsUUID(allRelations, extendModels, loadCalls)
}

func (g *GeneratorContext) dataLoaderNeedsUUID(allRelations []modelRelations, extendModels []string, loadCalls []loadCallInfo) bool {
	for _, model := range extendModels {
		if g.externalModelIDTypeName(model) == "UUID" {
			return true
		}
	}
	for _, group := range allRelations {
		for _, relation := range group.relations {
			if relation.KeyGoType == "uuid.UUID" {
				return true
			}
		}
	}
	for _, call := range loadCalls {
		for _, argType := range call.argTypes {
			if argType == "uuid.UUID" {
				return true
			}
		}
	}
	return false
}

func generateRemoteFieldMask(b *strings.Builder, modelName, encoder string) {
	fmt.Fprintf(b, "\t\t\tmodel := registry.Models[%q]\n", modelName)
	fmt.Fprintf(b, "\t\t\tselectionMask, err := %s.SelectToBatchFieldMask(fields, model, registry)\n", encoder)
	b.WriteString("\t\t\tif err == nil { selectionMask, err = rpc.CompactBatchFieldMask(selectionMask) }\n")
	b.WriteString("\t\t\tif err != nil { return nil, err }\n")
}

// Only a relationship resolved by its owner may use the owner's bare form.
// Emit stable IDs once, outside loader and transaction factories.
func (g *GeneratorContext) writeRemoteDefaults(b *strings.Builder, result *semantic.Result) string {
	if g.wirePlan == nil {
		return "schema"
	}
	models := g.wirePlan.Catalog.Models
	targets := make(map[string][]int)
	for _, file := range result.Files {
		for _, ext := range file.Extends {
			parent := models[ext.Name]
			if parent == nil {
				continue
			}
			for _, field := range ext.Fields {
				f := parent.Fields[field.Name]
				if f.Role() != wire.Relation || f.Source() != "" || field.Type == nil {
					continue
				}
				name := field.Type.Name
				owner := models[name]
				if owner == nil || owner.Service != parent.Service || targets[name] != nil {
					continue
				}
				if ids := g.remoteDefaultIDs(result, name, owner); len(ids) > 0 {
					targets[name] = ids
				}
			}
		}
	}
	if len(targets) == 0 {
		return "schema"
	}
	name := "luxoRemoteDefaults"
	for g.bindingPlan != nil && g.bindingPlan.contains(name) {
		name = "_" + name
	}
	b.WriteString("var ")
	b.WriteString(name)
	b.WriteString(" = schema.RemoteDefaults{\n")
	for _, name := range slices.Sorted(maps.Keys(targets)) {
		fmt.Fprintf(b, "\t%q: {", name)
		for _, id := range targets[name] {
			fmt.Fprintf(b, "%d,", id)
		}
		b.WriteString("},\n")
	}
	b.WriteString("}\n\n")
	return name
}

func (g *GeneratorContext) remoteDefaultIDs(result *semantic.Result, name string, owner *wire.Object) []int {
	stored := func(f wire.Field) bool {
		return f.Source() == "" && (f.Role() == wire.Column || f.Role() == wire.Key) &&
			(f.Access() == wire.Public || f.Access() == wire.Conditional)
	}
	count := 0
	for _, f := range owner.Fields {
		if stored(f) {
			count++
		}
	}
	ids := make([]int, 0, count)
	for _, column := range g.externalModelFieldNames(result, name) {
		if f, ok := owner.Fields[column]; !ok || !stored(f) {
			continue
		}
		id := g.modelFieldID(name, column)
		if id <= 0 {
			return nil
		}
		ids = append(ids, id)
	}
	if len(ids) != count {
		return nil
	}
	slices.Sort(ids)
	return ids
}

func (g *GeneratorContext) externalModelFieldNames(result *semantic.Result, modelName string) []string {
	idField := g.externalModelIDFieldName(modelName)
	seen := map[string]bool{idField: true}
	names := []string{idField}
	for _, file := range result.Files {
		for _, ext := range file.Extends {
			if ext.Name != modelName {
				continue
			}
			for _, field := range ext.Fields {
				if field.Computed != nil || seen[field.Name] {
					continue
				}
				seen[field.Name] = true
				names = append(names, field.Name)
			}
		}
	}
	return names
}

func (g *GeneratorContext) isRemoteLoadCall(call loadCallInfo) bool {
	if g.events == nil {
		return false
	}
	owner := g.events.ModelModule[call.modelName]
	return owner != "" && call.sourceModule != "" && owner != call.sourceModule
}

func (g *GeneratorContext) remoteModelModule(modelName string) string {
	if g.events != nil {
		if moduleName := g.events.ModelModule[modelName]; moduleName != "" {
			return moduleName
		}
	}
	return str.ToSnakeCase(modelName)
}

// generateBatchFunc generates an inline batch function for a relation.
// Uses DB.QueryRows with the module's scan function — no cross-module Client dependency.
func (g *GeneratorContext) generateBatchFunc(b *strings.Builder, modelName string, rel Relation, softTarget bool) generatedImports {
	remoteCol := g.sqlColumn(rel.RemoteKey)
	keyType := rel.KeyGoType
	if rel.IsList {
		fmt.Fprintf(b, "\t\tfunc(ctx context.Context, keys []%s, selected []*selection.Field) (map[%s][]*%s, error) {\n", keyType, keyType, rel.TargetName)
	} else {
		fmt.Fprintf(b, "\t\tfunc(ctx context.Context, keys []%s, selected []*selection.Field) (map[%s]*%s, error) {\n", keyType, keyType, rel.TargetName)
	}
	fmt.Fprintf(b, "\t\t\tfields := %s(selected)\n", g.loadSQLColumnSelector(rel.TargetName))
	fmt.Fprintf(b, "\t\t\tfields = ensureField(fields, %q)\n", remoteCol)
	imports := g.writeBatchQuery(b, "\t\t\t", rel.TargetName, batchReadKey{keyType, remoteCol, "keys"}, softTarget)
	b.WriteString("\t\t\tif err != nil {\n\t\t\t\treturn nil, err\n\t\t\t}\n")
	writeRelationBatchResult(b, rel)
	return imports
}

// A private result map cannot escape before the check. A single-object batch
// must retain one distinct key per non-NULL row, otherwise a row was overwritten.
func writeRelationBatchResult(b *strings.Builder, rel Relation) {
	if rel.IsList {
		fmt.Fprintf(b, "\t\t\tresult := make(map[%s][]*%s, len(keys))\n", rel.KeyGoType, rel.TargetName)
	} else {
		fmt.Fprintf(b, "\t\t\tresult := make(map[%s]*%s, len(keys))\n", rel.KeyGoType, rel.TargetName)
	}
	if !rel.IsList && rel.RemoteKeyNullable {
		b.WriteString("\t\t\tnullKeys := 0\n")
	}
	b.WriteString("\t\t\tfor _, row := range rows {\n")
	field, dereference := str.Capitalize(rel.RemoteKey), ""
	if rel.RemoteKeyNullable {
		if rel.IsList {
			fmt.Fprintf(b, "\t\t\t\tif row.%s == nil { continue }\n", field)
		} else {
			fmt.Fprintf(b, "\t\t\t\tif row.%s == nil { nullKeys++; continue }\n", field)
		}
		dereference = "*"
	}
	if rel.IsList {
		fmt.Fprintf(b, "\t\t\t\tresult[%srow.%s] = append(result[%srow.%s], row)\n", dereference, field, dereference, field)
	} else {
		fmt.Fprintf(b, "\t\t\t\tresult[%srow.%s] = row\n", dereference, field)
	}
	b.WriteString("\t\t\t}\n")
	if !rel.IsList {
		count := "len(rows)"
		if rel.RemoteKeyNullable {
			count += " - nullKeys"
		}
		fmt.Fprintf(b, "\t\t\tif len(result) != %s { return nil, dataloader.ErrNonUniqueRelation }\n", count)
	}
	b.WriteString("\t\t\treturn result, nil\n\t\t},\n")
}

// NULL cannot match the loader's non-null IN keys. Keep zero-valued keys
// distinct from NULL and group nullable columns by their scalar value.
func relationRemoteKeyNullable(result *semantic.Result, rel Relation) bool {
	if target := result.Types[rel.TargetName]; target != nil {
		field := target.LookupField(rel.RemoteKey)
		return field != nil && field.Type != nil && (field.Nullable || field.Type.Nullable)
	}
	for _, file := range result.Files {
		for _, model := range file.Models {
			if model.Name == rel.TargetName {
				return isFKNullable(model.Fields, rel.RemoteKey)
			}
		}
	}
	return false
}

// loaderTypeName returns the type name for a loader function.
func loaderTypeName(modelName string, rel Relation) string {
	if rel.IsList {
		return ast.PluralModelName(rel.TargetName) + "By" + str.Capitalize(rel.RemoteKey) + "Loader"
	}
	return rel.TargetName + "By" + str.Capitalize(rel.RemoteKey) + "Loader"
}

// loaderFieldName returns the field name for a loader in the Loaders struct.
func loaderFieldName(modelName string, rel Relation) string {
	return str.Capitalize(modelName) + str.Capitalize(rel.FieldName)
}

// CollectEnumsFromResult collects all enum names from the result (exported for CLI).
func CollectEnumsFromResult(result *semantic.Result) map[string]bool {
	return collectEnums(result)
}

// collectEnums collects all enum names from the result.
func collectEnums(result *semantic.Result) map[string]bool {
	enums := make(map[string]bool)
	for _, file := range result.Files {
		for _, e := range file.Enums {
			enums[e.Name] = true
		}
	}
	return enums
}

// findDirective finds a directive by name, returns nil if not found.
func findDirective(directives []*ast.Directive, name string) *ast.Directive {
	for _, d := range directives {
		if d.Name == name {
			return d
		}
	}
	return nil
}

// hasFKField checks if a field with the given name exists in the field list.
func hasFKField(fields []*ast.FieldDecl, name string) bool {
	for _, f := range fields {
		if f.Name == name {
			return true
		}
	}
	return false
}

// goTypeToCondField maps a Go type to the lux condition field type name.
func goTypeToCondField(goType string) string {
	switch goType {
	case "int64":
		return "IntField"
	case "string":
		return "StringField"
	case "uuid.UUID":
		return "UUIDField"
	default:
		return "IntField"
	}
}

// fkType defaults an implicit integer key to non-nullable Int.
func fkType(fields []*ast.FieldDecl, fkName string) (string, bool) {
	for _, f := range fields {
		if f.Name == fkName && f.Type != nil {
			return f.Type.Name, f.Type.Nullable
		}
	}
	return "Int", false
}

// isFKNullable checks if a FK field is nullable.
func isFKNullable(fields []*ast.FieldDecl, fkName string) bool {
	_, nullable := fkType(fields, fkName)
	return nullable
}

// relTypeName returns a display name for a relation type.
func relTypeName(t RelationType) string {
	switch t {
	case BelongsTo:
		return "belongsTo"
	case HasMany:
		return "hasMany"
	case HasOne:
		return "hasOne"
	}
	return "unknown"
}

func generateEnsureFieldHelper(b *strings.Builder) {
	// ensureField helper
	b.WriteString("// ensureField adds a field to the list if not already present.\n")
	b.WriteString("func ensureField(fields []string, name string) []string {\n")
	b.WriteString("\tif fields == nil {\n\t\treturn nil\n\t}\n")
	b.WriteString("\tfor _, f := range fields {\n")
	b.WriteString("\t\tif f == name {\n\t\t\treturn fields\n\t\t}\n")
	b.WriteString("\t}\n")
	b.WriteString("\treturn append(fields, name)\n")
	b.WriteString("}\n\n")

}

func (g *GeneratorContext) loadSQLColumnSelector(modelName string) string {
	if hasPrivateSQLFields(g.modelDeclarations[modelName]) {
		return "(*" + modelName + ")(nil).loadSQLColumns"
	}
	return "select" + modelName + "SQLColumns"
}
