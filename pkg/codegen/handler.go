package codegen

import (
	"cmp"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/internal/builtin"
	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

// handlerFeatures holds feature detection flags for handler imports.
type handlerFeatures struct {
	hasOrGroups       bool
	hasSortable       bool
	hasAwait          bool
	hasTransaction    bool
	hasTemplateStr    bool
	hasAuth           bool
	hasCrypto         bool
	hasTimeFunc       bool
	hasEmit           bool
	hasLog            bool
	crossEventImports map[string]string // module → alias for cross-module emit
}

// detectHandlerFeatures scans models and APIs to determine which imports are needed.
func detectHandlerFeatures(result *semantic.Result, models []*ast.ModelDecl, inferredAPIs []*ast.ApiDecl, modelMap map[string]*ast.ModelDecl) handlerFeatures {
	return defaultGenerator().detectHandlerFeatures(result, models, inferredAPIs, modelMap)
}

func (g *GeneratorContext) detectHandlerFeatures(result *semantic.Result, models []*ast.ModelDecl, inferredAPIs []*ast.ApiDecl, modelMap map[string]*ast.ModelDecl) handlerFeatures {
	f := handlerFeatures{
		hasOrGroups: inferredAPIsHaveOrGroups(inferredAPIs, modelMap),
		hasSortable: modelsHaveSortableFields(models),
	}
	detectCompiledBodyFeatures(result, &f)
	f.hasAuth = detectAuthNeeded(result, models)
	g.scanHandlerBodyBuiltins(result, &f)
	return f
}

func inferredAPIsHaveOrGroups(apis []*ast.ApiDecl, modelMap map[string]*ast.ModelDecl) bool {
	for _, api := range apis {
		if inferred := InferAPI(api.Name, modelMap); inferred != nil && len(inferred.Groups) > 1 {
			return true
		}
	}
	return false
}

func modelsHaveSortableFields(models []*ast.ModelDecl) bool {
	for _, model := range models {
		for _, field := range model.Fields {
			if hasDirective(field.Directives, "sortable") && field.Type != nil && field.Computed == nil {
				return true
			}
		}
	}
	return false
}

func detectCompiledBodyFeatures(result *semantic.Result, features *handlerFeatures) {
	for _, file := range result.Files {
		for _, api := range file.APIs {
			if api.Body == nil {
				continue
			}
			features.hasTemplateStr = features.hasTemplateStr || bodyContainsTemplateString(api.Body)
			if !hasDirective(api.Directives, "native") {
				mergeCompiledBodyFeatures(features, api.Body)
			}
		}
		for _, fn := range file.Functions {
			if fn.Body != nil && !hasDirective(fn.Directives, "native") {
				mergeCompiledBodyFeatures(features, fn.Body)
			}
		}
	}
}

func mergeCompiledBodyFeatures(features *handlerFeatures, body *ast.Block) {
	features.hasAwait = features.hasAwait || bodyContainsAwait(body)
	features.hasTransaction = features.hasTransaction || bodyContainsTransaction(body)
	features.hasTemplateStr = features.hasTemplateStr || bodyContainsTemplateString(body)
}

func (g *GeneratorContext) scanHandlerBodyBuiltins(result *semantic.Result, features *handlerFeatures) {
	currentModule := ""
	if len(result.Files) > 0 {
		currentModule = moduleNameFromFile(result.Files[0].Name)
	}
	for _, file := range result.Files {
		for _, api := range file.APIs {
			if api.Body == nil {
				continue
			}
			g.scanBodyForBuiltins(api.Body, features, currentModule)
		}
		for _, fn := range file.Functions {
			if fn.Body != nil && !hasDirective(fn.Directives, "native") {
				g.scanBodyForBuiltins(fn.Body, features, currentModule)
			}
		}
	}
}

// generateHandlers emits CRUD and inferred handlers with their registrations.
func (g *GeneratorContext) generateHandlers(result *semantic.Result, packageName string, enums map[string]bool, declarations []schemaAPIInfo, modelMap map[string]*ast.ModelDecl, inferredAPIs []*ast.ApiDecl) ([]byte, error) {
	g = g.bindingContext(result, enums)
	models, allModels := collectHandlerModels(result)
	hasCompiledAPIs, hasNativeAPIs, hasServiceFns := handlerDeclarationKinds(result)
	compiledFunctions := collectCompiledFunctions(result)
	functionDeclarations := collectFunctionDeclarations(result)
	selectionFunctions := collectSelectionAwareFunctions(compiledFunctions, modelMap)
	var callableEnums map[string]bool
	if hasCompiledAPIs || hasServiceFns {
		// Only callable bodies need a retained enum index; share it across handlers.
		callableEnums = CollectEnumsFromResult(result)
	}
	remoteLoads := g.remoteLoadCallsForResult(result)
	if len(models) == 0 && len(inferredAPIs) == 0 && !hasCompiledAPIs && !hasNativeAPIs && !hasServiceFns && len(remoteLoads) == 0 && !g.needsInternalModelHandlers(result, allModels, enums) {
		return nil, nil
	}
	g = g.withRequestDeclarations(declarations)
	g.querySQLSelectors = nil
	g.scopeFunctions = collectScopeAwareFunctions(compiledFunctions)
	g.awaitHandler = pendingAwaitHandlerPlan
	types := generationTypes{generator: g, models: modelMap, enums: callableEnums}
	g.queryWritebacks = types.analyzeQueryWritebacks(result, functionDeclarations)
	if owner := g.emissionOwner; owner != nil {
		owner.queryWritebacks = g.queryWritebacks
	}

	features := g.detectHandlerFeatures(result, models, inferredAPIs, modelMap)

	// Body is generated into its own builder first so the import block can be
	// derived from what the generated code actually references (e.g. a module
	// whose native list handlers all became columnar no longer needs codec).
	var b strings.Builder
	// Explicit pagination plans emit an additional count/window path. Include
	// their weight without reserving that space for simple CRUD list handlers.
	b.Grow(initialSourceSize(1024 * (int64(len(declarations)) + int64(len(g.paginationPlans)))))
	selectionModels := g.collectSelectionModels(result, allModels)
	g.addHandlerBindingSymbols(selectionModels)
	g.addImportBindingSymbols(features.crossEventImports)
	g.generateComputedResolvers(&b, allModels, modelMap, enums)

	// Generate defaultCols for models with @hidden fields (excludes hidden from SELECT *)
	for _, m := range models {
		if hasHiddenFields(m) {
			g.generateDefaultCols(&b, m, enums)
		}
	}

	g.generateCompiledFunctions(&b, result, compiledFunctions, functionDeclarations, selectionFunctions, modelMap, callableEnums)
	nativeFunctions := collectNativeFunctionNames(result)
	compiledNames := g.generateCompiledHandlers(&b, result, modelMap, callableEnums, functionDeclarations, selectionFunctions, nativeFunctions)
	nativeNames := g.generateNativeAPIHandlers(&b, result)
	queries := inferredHandlers{
		GeneratorContext: g, models: modelMap, enums: enums,
		functions: functionDeclarations, nativeFunctions: nativeFunctions, selectionFunctions: selectionFunctions,
	}
	inferredNames, err := queries.generate(&b, inferredAPIs, result.Files)
	if err != nil {
		return nil, err
	}

	unaryNames := append(inferredNames, compiledNames...)
	unaryNames = append(unaryNames, nativeNames...)
	var overrides map[string]bool
	if len(models) != 0 {
		overrides = g.crudHandlerOverrides(unaryNames)
	}
	g.generateCRUDHandlers(&b, models, enums, overrides, allModels)
	g.generateRegisterHandlers(&b, models, unaryNames, collectAPIDirectives(result), enums, overrides, true)

	// fn @service handlers
	serviceNames := g.generateServiceFnHandlers(&b, result, modelMap, callableEnums, functionDeclarations, selectionFunctions)
	g.generateRegisterServiceFns(&b, serviceNames, enums)

	// DataLoader RPC endpoints — batch load for each model (cluster mode)
	batchModels := g.collectBatchLoadModels(models, allModels)
	g.generateBatchLoadHandlers(&b, batchModels, enums)
	g.generateRemoteNamedLoadHandlers(&b, result, allModels, remoteLoads, enums)

	// Federation resolve endpoints — svc:resolve:{Model}:{FK} for cross-module extends
	g.generateFederationResolvers(&b, result, allModels, enums)
	if g.scopeExpansion != nil && g.scopeExpansion.err != nil {
		return nil, g.scopeExpansion.err
	}
	if plan := g.awaitHandler; plan != pendingAwaitHandlerPlan {
		b.WriteString(plan.body.String())
	}
	selectorImports := ""
	if len(selectionModels) > 0 {
		// Selector signatures only reference selection; avoid buffering their source.
		selectorImports = "selection.Field"
	}

	body := b.String()
	var out strings.Builder
	out.Grow(512)
	writeHeader(&out, packageName, "handler.gen.go")
	g.writeHandlerImports(&out, result, allModels, features, strings.Contains(body, "codec."), body, selectorImports)
	for _, model := range selectionModels {
		g.generateSQLColumnSelector(&out, model, enums)
	}
	return joinGeneratedSource(out.String(), body), nil
}

func (g *GeneratorContext) needsInternalModelHandlers(result *semantic.Result, models []*ast.ModelDecl, enums map[string]bool) bool {
	for _, file := range result.Files {
		if len(file.Extends) > 0 {
			return true
		}
	}
	for _, model := range models {
		if g.events != nil && g.events.hasRemotePrimaryKey(model.Name) {
			return true
		}
		for _, field := range model.Fields {
			if field.Type != nil && field.Computed == nil && isRelationField(field, enums) {
				return true
			}
		}
	}
	return false
}

func collectHandlerModels(result *semantic.Result) (crudModels, allModels []*ast.ModelDecl) {
	for _, file := range result.Files {
		for _, model := range file.Models {
			allModels = append(allModels, model)
			if hasCrud(model) {
				crudModels = append(crudModels, model)
			}
		}
	}
	return crudModels, allModels
}

func handlerDeclarationKinds(result *semantic.Result) (hasCompiled, hasNative, hasService bool) {
	for _, file := range result.Files {
		for _, api := range file.APIs {
			if hasDirective(api.Directives, "stream") {
				continue
			}
			hasNative = hasNative || hasDirective(api.Directives, "native")
			hasCompiled = hasCompiled || api.Body != nil && !hasDirective(api.Directives, "native")
		}
		for _, fn := range file.Functions {
			hasCompiled = hasCompiled || fn.Body != nil && !hasDirective(fn.Directives, "native")
		}
		for _, listener := range file.Listeners {
			hasCompiled = hasCompiled || listener.Body != nil
		}
		hasService = hasService || functionsHaveDirective(file.Functions, "service")
	}
	return hasCompiled, hasNative, hasService
}

func collectSelectionModels(result *semantic.Result, models []*ast.ModelDecl) []*ast.ModelDecl {
	return defaultGenerator().collectSelectionModels(result, models)
}

func (g *GeneratorContext) collectSelectionModels(result *semantic.Result, models []*ast.ModelDecl) []*ast.ModelDecl {
	selectionModels := append([]*ast.ModelDecl(nil), models...)
	seen := make(map[string]bool, len(selectionModels))
	for _, model := range selectionModels {
		seen[model.Name] = true
	}
	for _, file := range result.Files {
		for _, ext := range file.Extends {
			if !seen[ext.Name] {
				selectionModels = append(selectionModels, g.extendStubModel(ext))
				seen[ext.Name] = true
			}
		}
	}
	return selectionModels
}

func generateCRUDHandlers(b *strings.Builder, models []*ast.ModelDecl, enums map[string]bool, skipNames map[string]bool, universes ...[]*ast.ModelDecl) {
	defaultGenerator().generateCRUDHandlers(b, models, enums, skipNames, universes...)
}

func (g *GeneratorContext) generateCRUDHandlers(b *strings.Builder, models []*ast.ModelDecl, enums map[string]bool, skipNames map[string]bool, universes ...[]*ast.ModelDecl) {
	computedUniverse := models
	if len(universes) > 0 {
		computedUniverse = universes[0]
	}
	// Collect all model relations for recursive resolve support
	modelRels := make(map[string]bool)
	for _, m := range computedUniverse {
		rels := g.analyzeRelations(m, enums)
		if len(rels) > 0 {
			generateRelationSelectionCheck(b, m.Name, rels)
			modelRels[m.Name] = true
		}
	}
	computedModels := make(map[string]bool)
	for _, model := range computedUniverse {
		computedModels[model.Name] = modelHasComputedAggregates(model)
	}

	// The generated setting is configured once before serving requests.
	b.WriteString("// MaxRelationDepth bounds relation loading; configure it before serving requests.\n")
	b.WriteString("var MaxRelationDepth = 5\n\n")

	for _, m := range models {
		rels := g.analyzeRelations(m, enums)
		ops := crudOperations(m)
		for _, op := range ops {
			// Skip CRUD only when the operation has a replacement handler.
			if skipNames[ast.CRUDAPIName(m.Name, op)] {
				continue
			}
			g.generateHandler(b, m, op, enums, rels)
		}
		g.generateFilterParser(b, m, enums)
		g.generateSorterParser(b, m, enums)
	}
	// Relation resolution is also needed by explicit and inferred APIs without @crud.
	for _, m := range computedUniverse {
		rels := g.analyzeRelations(m, enums)
		if len(rels) > 0 {
			writeViaLoaders(b, m, rels, computedModels)
			generateRelationResolver(b, m, rels, modelRels, computedModels)
			generateListRelationResolver(b, m, rels, modelRels, computedModels)
			generateValueListRelationResolver(b, m, rels, modelRels, computedModels)
		}
	}
}

func (h *inferredHandlers) generate(b *strings.Builder, apis []*ast.ApiDecl, files []*ast.File) ([]string, error) {
	var names []string
	facts := inferred.QueryFacts{
		Files: files,
		Inherits: func(actual, target string) bool {
			return h.modelInherits(h.models, actual, target)
		},
	}
	for _, api := range apis {
		inf := InferAPI(api.Name, h.models)
		if inf != nil {
			if problem := inf.QueryProblem(api, h.models[inf.ModelName], &facts); problem != "" {
				return nil, fmt.Errorf("%s:%d: %s", api.Pos.File, api.Pos.Line, problem)
			}
			if problem := ValidateInferredReturnType(api, inf); problem != "" {
				return nil, fmt.Errorf("%s:%d: %s", api.Pos.File, api.Pos.Line, problem)
			}
			if inf.CRUDListModel(api, h.models) != nil {
				continue
			}
			h.writeHandler(b, api, inf, h.models[inf.ModelName])
			names = append(names, api.Name)
		}
	}
	return names, nil
}

func generateCompiledHandlers(b *strings.Builder, result *semantic.Result, modelMap map[string]*ast.ModelDecl) []string {
	functions := collectFunctionDeclarations(result)
	return defaultGenerator().generateCompiledHandlers(b, result, modelMap, CollectEnumsFromResult(result), functions, collectSelectionAwareFunctions(collectCompiledFunctions(result), modelMap), collectNativeFunctionNames(result))
}

func (g *GeneratorContext) generateCompiledHandlers(b *strings.Builder, result *semantic.Result, modelMap map[string]*ast.ModelDecl, enumSet map[string]bool, functions map[string]*ast.FnDecl, selectionFunctions, nativeFunctions map[string]bool) []string {
	var names []string
	for _, file := range result.Files {
		for _, api := range file.APIs {
			if api.Body != nil && !hasDirective(api.Directives, "native") && !hasDirective(api.Directives, "stream") {
				g.compileAPIBody(b, api, modelMap, enumSet, nativeFunctions, functions, selectionFunctions)
				names = append(names, api.Name)
			}
		}
	}
	return names
}

func collectCompiledFunctions(result *semantic.Result) map[string]*ast.FnDecl {
	var functions map[string]*ast.FnDecl
	for _, file := range result.Files {
		for _, fn := range file.Functions {
			if fn.Body != nil && !hasDirective(fn.Directives, "native") && !hasDirective(fn.Directives, "service") {
				if functions == nil {
					functions = make(map[string]*ast.FnDecl)
				}
				functions[fn.Name] = fn
			}
		}
	}
	return functions
}

func collectFunctionDeclarations(result *semantic.Result) map[string]*ast.FnDecl {
	var functions map[string]*ast.FnDecl
	for _, file := range result.Files {
		for _, fn := range file.Functions {
			if functions == nil {
				functions = make(map[string]*ast.FnDecl)
			}
			functions[fn.Name] = fn
		}
	}
	return functions
}

func (g *GeneratorContext) generateCompiledFunctions(b *strings.Builder, result *semantic.Result, compiledFunctions, functionDeclarations map[string]*ast.FnDecl, selectionFunctions map[string]bool, models map[string]*ast.ModelDecl, enums map[string]bool) {
	if len(compiledFunctions) == 0 {
		return
	}
	names := make([]string, 0, len(compiledFunctions))
	for name := range compiledFunctions {
		names = append(names, name)
	}
	sort.Strings(names)
	nativeFunctions := collectNativeFunctionNames(result)
	for _, name := range names {
		g.compileLocalFunction(b, compiledFunctions[name], models, enums, nativeFunctions, functionDeclarations, selectionFunctions)
	}
}

func collectSelectionAwareFunctions(functions map[string]*ast.FnDecl, models map[string]*ast.ModelDecl) map[string]bool {
	needs := collectFunctionRequirements(functions, func(call *ast.CallExpr) bool {
		if model, load := directLoadModel(call); load {
			return modelHasStoredRelations(models[model], models)
		}
		return selectedQueryModel(call, models) != ""
	})
	for name := range needs {
		result := functions[name].ReturnType
		if result == nil || !inferred.StructuredType(result.Name) {
			delete(needs, name)
		}
	}
	return needs
}

func collectFunctionRequirements(functions map[string]*ast.FnDecl, required func(*ast.CallExpr) bool) map[string]bool {
	if len(functions) == 0 {
		return nil
	}
	selectionFunctions := make(map[string]bool)
	callers := make(map[string][]string, len(functions))
	for name, function := range functions {
		ast.WalkExprs(function.Body, func(expr ast.Expr) {
			call, ok := expr.(*ast.CallExpr)
			if !ok {
				return
			}
			if required(call) {
				selectionFunctions[name] = true
			}
			if ident, ok := call.Func.(*ast.Ident); ok && functions[ident.Name] != nil {
				callers[ident.Name] = append(callers[ident.Name], name)
			}
		})
	}
	propagateSelectionFunctions(selectionFunctions, callers)
	return selectionFunctions
}

func propagateSelectionFunctions(selectionFunctions map[string]bool, callers map[string][]string) {
	queue := make([]string, 0, len(selectionFunctions))
	for function := range selectionFunctions {
		queue = append(queue, function)
	}
	for index := 0; index < len(queue); index++ {
		for _, caller := range callers[queue[index]] {
			if selectionFunctions[caller] {
				continue
			}
			selectionFunctions[caller] = true
			queue = append(queue, caller)
		}
	}
}

func collectNativeFunctionNames(result *semantic.Result) map[string]bool {
	names := make(map[string]bool)
	for _, file := range result.Files {
		for _, fn := range file.Functions {
			if hasDirective(fn.Directives, "native") {
				names[fn.Name] = true
			}
		}
	}
	return names
}

// generateServiceFnHandlers compiles fn @service bodies to Go handlers.
// Handles both compiled fn (with body) and @native fn (delegating to NativeResolver).
// Returns service fn names for RegisterServiceFns generation.
func generateServiceFnHandlers(b *strings.Builder, result *semantic.Result, modelMap map[string]*ast.ModelDecl) []string {
	functions := collectFunctionDeclarations(result)
	return defaultGenerator().withModelReferences(result).generateServiceFnHandlers(b, result, modelMap, CollectEnumsFromResult(result), functions, collectSelectionAwareFunctions(collectCompiledFunctions(result), modelMap))
}

func (g *GeneratorContext) generateServiceFnHandlers(b *strings.Builder, result *semantic.Result, modelMap map[string]*ast.ModelDecl, enumSet map[string]bool, functions map[string]*ast.FnDecl, selectionFunctions map[string]bool) []string {
	nativeFunctions := collectNativeFunctionNames(result)
	var names []string
	for _, file := range result.Files {
		for _, fn := range file.Functions {
			if !hasDirective(fn.Directives, "service") {
				continue
			}
			if hasDirective(fn.Directives, "native") {
				// @native @service — delegate to NativeResolver
				g.generateNativeServiceHandler(b, fn, modelMap, enumSet)
			} else if fn.Body != nil {
				// Compiled fn @service
				g.compileFnBodyWithFunctions(b, fn, modelMap, enumSet, nativeFunctions, functions, selectionFunctions)
			}
			names = append(names, fn.Name)
		}
	}
	return names
}

// generateNativeAPIHandlers generates handlers for api @native declarations.
// Returns native API names for registration in RegisterHandlers.
func generateNativeAPIHandlers(b *strings.Builder, result *semantic.Result) []string {
	return defaultGenerator().withModelReferences(result).generateNativeAPIHandlers(b, result)
}

func (g *GeneratorContext) generateNativeAPIHandlers(b *strings.Builder, result *semantic.Result) []string {
	// Model names — list returns need the []Model → []*Model adapter for
	// WriteColumnar (types get a value-slice writer, models a pointer-slice one)
	models := make(map[string]*ast.ModelDecl)
	enums := make(map[string]bool)
	for _, file := range result.Files {
		for _, m := range file.Models {
			models[m.Name] = m
		}
		for _, enum := range file.Enums {
			enums[enum.Name] = true
		}
	}
	var names []string
	for _, file := range result.Files {
		for _, api := range file.APIs {
			if !hasDirective(api.Directives, "native") || hasDirective(api.Directives, "stream") {
				continue
			}
			g.generateNativeAPIHandler(b, api, models, enums)
			names = append(names, api.Name)
		}
	}
	return names
}

// generateNativeAPIHandler generates a single handler for an api @native declaration.
func generateNativeAPIHandler(b *strings.Builder, api *ast.ApiDecl, models map[string]*ast.ModelDecl, enums map[string]bool) {
	defaultGenerator().generateNativeAPIHandler(b, api, models, enums)
}

func (g *GeneratorContext) generateNativeAPIHandler(b *strings.Builder, api *ast.ApiDecl, models map[string]*ast.ModelDecl, enums map[string]bool) {
	name := api.Name
	fmt.Fprintf(b, "func handle%s(app *App) api.HandlerFunc {\n", str.Capitalize(name))
	fmt.Fprintf(b, "\treturn func(ctx context.Context, req *api.Request) error {\n")

	// @auth check (reuse writeAuthCheck for role/own/permission support)
	for _, d := range api.Directives {
		if d.Name == "auth" {
			writeAuthCheck(b, "\t\t", d)
			break
		}
	}

	// Parse params
	var paramNames []string
	bindings := g.parameterBindings(api.Params, api.Body, models, enums)
	for _, p := range api.Params {
		writeCallableParamBinding(b, p, bindings.name(p.Name), enums, "\t\t", models)
		paramNames = append(paramNames, bindings.name(p.Name))
	}
	cached := writeCachedBodyStart(b, api.Directives)

	// Call NativeResolver
	if api.ReturnType != nil {
		fmt.Fprintf(b, "\t\tresult, err := app.Resolver.%s(ctx", str.Capitalize(name))
	} else {
		fmt.Fprintf(b, "\t\t_, err := app.Resolver.%s(ctx", str.Capitalize(name))
	}
	for _, pn := range paramNames {
		fmt.Fprintf(b, ", %s", pn)
	}
	fmt.Fprintf(b, ")\n")
	fmt.Fprintf(b, "\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n")

	// Write response
	if api.ReturnType != nil {
		writeNativeReturnEncoding(b, api.ReturnType, models, enums)
	}
	fmt.Fprintf(b, "\t\treturn nil\n")
	writeCachedBodyEnd(b, cached)
	fmt.Fprintf(b, "\t}\n}\n\n")
}

// writeNativeReturnEncoding writes the binary encoding for a native API return value.
func writeNativeReturnEncoding(b *strings.Builder, rt *ast.TypeRef, models map[string]*ast.ModelDecl, enums map[string]bool) {
	if rt.Nullable {
		fmt.Fprintf(b, "\t\tif %s { req.Buf.B = codec.AppendNull(req.Buf.B); return nil }\n", nullableNullCondition(rt, "result"))
		b.WriteString("\t\treq.Buf.B = codec.AppendPresent(req.Buf.B)\n")
		if !rt.IsList {
			b.WriteString("\t\t{\n\t\tresult := *result\n")
			writeNativePresentEncoding(b, rt, models, enums)
			b.WriteString("\t\t}\n")
			return
		}
	}
	writeNativePresentEncoding(b, rt, models, enums)
}

func writeNativePresentEncoding(b *strings.Builder, rt *ast.TypeRef, models map[string]*ast.ModelDecl, enums map[string]bool) {
	if rt.IsList {
		writeNativeListEncoding(b, rt, models, enums)
		return
	}
	if model := models[rt.Name]; model != nil {
		writeComputedResolve(b, model, "[]*"+rt.Name+"{&result}", "\t\t")
	}
	writeNativeScalarEncoding(b, rt, "result", enums)
}

// writeNativeListEncoding writes list encoding. Primitive lists are
// length-prefixed; struct lists are columnar — the wire protocol for all
// list responses (Luvia's BinaryListToJSON reads columnar).
func writeNativeListEncoding(b *strings.Builder, rt *ast.TypeRef, models map[string]*ast.ModelDecl, enums map[string]bool) {
	if appendExpr, ok := binaryScalarAppend(rt.Name, "req.Buf.B", "v", enums[rt.Name]); ok {
		writeBinaryAppend(b, "\t\t", "req.Buf.B", "codec.AppendArrayHeader(req.Buf.B, len(result))", "return err")
		fmt.Fprintf(b, "\t\tfor _, v := range result {\n")
		writeBinaryAppend(b, "\t\t\t", "req.Buf.B", appendExpr, "return err")
		fmt.Fprintf(b, "\t\t}\n")
		return
	}
	if model := models[rt.Name]; model != nil {
		writeComputedResolve(b, model, "result", "\t\t")
		fmt.Fprintf(b, "\t\tif err := WriteColumnar%s(req.Buf, result, req.FieldMask); err != nil { return err }\n", rt.Name)
	} else {
		// Type declaration list — value-slice columnar writer
		fmt.Fprintf(b, "\t\tif err := WriteColumnar%s(req.Buf, result, req.FieldMask); err != nil { return err }\n", rt.Name)
	}
}

// writeNativeScalarEncoding writes encoding for a single return value.
func writeNativeScalarEncoding(b *strings.Builder, rt *ast.TypeRef, varName string, enums map[string]bool) {
	if appendExpr, ok := binaryScalarAppend(rt.Name, "req.Buf.B", varName, enums[rt.Name]); ok {
		writeBinaryAppend(b, "\t\t", "req.Buf.B", appendExpr, "return err")
		return
	}
	// Struct type — use WriteLuxo.
	fmt.Fprintf(b, "\t\tif err := %s.WriteLuxo(req.Buf, req.FieldMask); err != nil { return err }\n", varName)
}

// generateNativeServiceHandler generates a handler that delegates to NativeResolver.
func generateNativeServiceHandler(b *strings.Builder, fn *ast.FnDecl, models map[string]*ast.ModelDecl, enums map[string]bool) {
	defaultGenerator().generateNativeServiceHandler(b, fn, models, enums)
}

func (g *GeneratorContext) generateNativeServiceHandler(b *strings.Builder, fn *ast.FnDecl, models map[string]*ast.ModelDecl, enums map[string]bool) {
	name := fn.Name
	fmt.Fprintf(b, "func %s(app *App) api.HandlerFunc {\n", serviceHandlerGoName(name))
	fmt.Fprintf(b, "\treturn func(ctx context.Context, req *api.Request) error {\n")
	if directive := findDirective(fn.Directives, "auth"); directive != nil {
		writeAuthCheck(b, "\t\t", directive)
	}

	// Parse params
	var paramNames []string
	bindings := g.parameterBindings(fn.Params, fn.Body, models, enums)
	for _, p := range fn.Params {
		writeCallableParamBinding(b, p, bindings.name(p.Name), enums, "\t\t", models)
		paramNames = append(paramNames, bindings.name(p.Name))
	}

	// Call NativeResolver
	if fn.ReturnType == nil {
		fmt.Fprintf(b, "\t\terr := app.Resolver.%s(ctx", str.Capitalize(name))
	} else {
		fmt.Fprintf(b, "\t\tresult, err := app.Resolver.%s(ctx", str.Capitalize(name))
	}
	for _, pn := range paramNames {
		fmt.Fprintf(b, ", %s", pn)
	}
	fmt.Fprintf(b, ")\n")
	fmt.Fprintf(b, "\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n")

	// Write response — always binary (Luvia converts to JSON if needed)
	if fn.ReturnType != nil {
		writeNativeReturnEncoding(b, unwrapResultType(fn.ReturnType), models, enums)
	}
	fmt.Fprintf(b, "\t\treturn nil\n")
	fmt.Fprintf(b, "\t}\n}\n\n")
}

// generateRegisterServiceFns generates RegisterServiceFns with svc: prefix.
func generateRegisterServiceFns(b *strings.Builder, serviceNames []string) {
	defaultGenerator().generateRegisterServiceFns(b, serviceNames)
}

func (g *GeneratorContext) generateRegisterServiceFns(b *strings.Builder, serviceNames []string, enumSets ...map[string]bool) {
	if len(serviceNames) == 0 {
		return
	}
	b.WriteString("// RegisterServiceFns registers fn @service handlers with the router.\n")
	b.WriteString("// Service fns are RPC-only; svc: is a naming convention, not access control.\n")
	b.WriteString("func RegisterServiceFns(router *api.Router, app *App) error {\n")

	for _, name := range serviceNames {
		svcName := "svc:" + name
		fmt.Fprintf(b, "\trouter.HandleInternal(%q, %s(app))\n", svcName, serviceHandlerGoName(name))
		g.writeAPIRegistration(b, svcName, firstBoolSet(enumSets))
	}

	b.WriteString("\treturn nil\n}\n\n")
}

// Public handler names start with handle; service handlers occupy a private namespace.
func serviceHandlerGoName(name string) string { return "_handleService_" + name }

// writeHandlerImports writes handler.gen.go imports.
// writeSortedCrossModuleImports writes cross-module event imports in deterministic order.
func writeSortedCrossModuleImports(b *strings.Builder, imports map[string]string) {
	defaultGenerator().writeSortedCrossModuleImports(b, imports)
}

func (g *GeneratorContext) writeSortedCrossModuleImports(b *strings.Builder, imports map[string]string) {
	if g.events == nil || len(imports) == 0 {
		return
	}
	modNames := make([]string, 0, len(imports))
	for modName := range imports {
		modNames = append(modNames, modName)
	}
	sort.Strings(modNames)
	for _, modName := range modNames {
		fmt.Fprintf(b, "\t%s \"%s/%s/luxo\"\n", imports[modName], g.events.ModulePath, modName)
	}
}

// needsFmtImport checks if fmt package is needed (emit + CRUD create/update validation).
func needsFmtImport(models []*ast.ModelDecl, hasEmit bool) bool {
	if hasEmit {
		return true
	}
	for _, m := range models {
		ops := crudOperations(m)
		for _, op := range ops {
			if op == "create" || op == "update" {
				return true
			}
		}
	}
	return false
}

func writeHandlerImports(b *strings.Builder, result *semantic.Result, models []*ast.ModelDecl, feat handlerFeatures, needsCodec bool, generatedBody ...string) {
	defaultGenerator().writeHandlerImports(b, result, models, feat, needsCodec, generatedBody...)
}

func handlerImportPackages(bodies []string) generatedImports {
	var packages generatedImports
	for _, body := range bodies {
		packages |= generatedPackages(body)
	}
	return packages
}

func (g *GeneratorContext) writeHandlerImports(b *strings.Builder, result *semantic.Result, models []*ast.ModelDecl, feat handlerFeatures, needsCodec bool, generatedBody ...string) {
	hasOrGroups := feat.hasOrGroups
	hasSortable := feat.hasSortable
	hasAwait := feat.hasAwait
	hasTransaction := feat.hasTransaction
	hasTemplateStr := feat.hasTemplateStr
	hasAuth := feat.hasAuth
	hasHash := scanModelsForHash(models)
	hasTime := scanForTimeImport(result, models)
	needsJSON := scanModelsForJSON(models)
	hasValidation, hasPattern := scanModelsForValidation(models)
	needsFmt := needsFmtImport(models, feat.hasEmit)
	needsLux := len(models) > 0
	needsErrors := true
	needsSelection := len(models) > 0
	needsPG := len(models) > 0
	needsUUID := false
	needsDecimal := false
	needsContext := true
	var packages generatedImports
	if len(generatedBody) > 0 {
		packages = handlerImportPackages(generatedBody)
		needsContext = packages.has("context")
		hasOrGroups = packages.has("strconv")
		hasSortable = packages.has("strings")
		hasTemplateStr = false
		hasAuth = packages.has("luvia")
		hasHash = false
		feat.hasCrypto = packages.has("luxocrypto")
		hasTime = packages.has("time")
		needsJSON = packages.has("json")
		needsFmt = packages.has("fmt")
		hasValidation = false
		hasPattern = packages.has("regexp")
		needsLux = packages.has("lux")
		needsErrors = packages.has("errors")
		needsSelection = packages.has("selection")
		needsPG = packages.has("pg")
		needsUUID = packages.has("uuid")
		needsDecimal = packages.has("decimal")
		needsCodec = packages.has("codec")
		hasAwait = packages.has("errgroup")
		hasTransaction = false
		feat.hasLog = packages.has("luxolog")
	}
	b.WriteString("import (\n")
	if needsContext {
		b.WriteString("\t\"context\"\n")
	}
	if needsFmt {
		b.WriteString("\t\"fmt\"\n")
	}
	if hasOrGroups || hasTemplateStr {
		b.WriteString("\t\"strconv\"\n")
	}
	if hasSortable || hasTemplateStr || hasValidation {
		b.WriteString("\t\"strings\"\n")
	}
	if hasPattern {
		b.WriteString("\t\"regexp\"\n")
	}
	if hasTime {
		b.WriteString("\t\"time\"\n")
	}
	// crypto.randomHex uses luxocrypto import (covered by hasHash || hasCrypto check)
	if needsJSON {
		b.WriteString("\n\t\"encoding/json\"\n")
	} else {
		b.WriteString("\n")
	}
	if needsLux {
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux\"\n")
	}
	b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/api\"\n")
	if needsCodec {
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/codec\"\n")
	}
	if hasHash || feat.hasCrypto {
		b.WriteString("\tluxocrypto \"github.com/light-speak/luxo/pkg/lux/crypto\"\n")
	}
	if needsErrors {
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/errors\"\n")
	}
	if feat.hasLog {
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/luxolog\"\n")
	}
	if hasAuth {
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/luvia\"\n")
	}
	if needsSelection {
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/selection\"\n")
	}
	if needsUUID {
		b.WriteString("\t\"github.com/google/uuid\"\n")
	}
	if needsDecimal {
		b.WriteString("\t\"github.com/shopspring/decimal\"\n")
	}
	writeRuntimeUtilityImports(b, packages)
	writeOptionalStandardImports(b, packages, "slices", "math", "sync")
	g.writeSortedCrossModuleImports(b, feat.crossEventImports)
	if hasAwait {
		b.WriteString("\t\"golang.org/x/sync/errgroup\"\n")
	}
	// pg import: raw aggregate queries and transaction callbacks need the pg driver
	if needsPG {
		fmt.Fprintf(b, "\tpg %q\n", DriverPG.DriverImport())
	} else if hasTransaction {
		fmt.Fprintf(b, "\t%q\n", DriverPG.DriverImport())
	}
	b.WriteString(")\n\n")
}

// collectInferredAPIs builds a model map and collects zero-body APIs.
func collectInferredAPIs(result *semantic.Result) (map[string]*ast.ModelDecl, []*ast.ApiDecl) {
	modelMap := inferred.Models(result.Files)
	var apis []*ast.ApiDecl
	for _, file := range result.Files {
		for _, api := range file.APIs {
			if inferred.IsNameDerivedDeclaration(api) {
				apis = append(apis, api)
			}
		}
	}
	return modelMap, apis
}

// hasCrud checks if model has @crud directive.
func hasCrud(m *ast.ModelDecl) bool {
	return hasDirective(m.Directives, "crud")
}

// crudOperations returns the list of CRUD ops enabled for a model.
func crudOperations(m *ast.ModelDecl) []string {
	return m.CRUDOperations()
}

func writeCRUDHandlerStart(b *strings.Builder, apiName string) {
	writeStringParts(b, "func handle", str.Capitalize(apiName), "(app *App) api.HandlerFunc {\n")
	b.WriteString("\treturn func(ctx context.Context, req *api.Request) error {\n")
}

// generateHandler generates a single CRUD handler function.
func (g *GeneratorContext) generateHandler(b *strings.Builder, m *ast.ModelDecl, op string, enums map[string]bool, rels []Relation) {
	name := m.Name
	idType := idGoType(m)
	idGoName := primaryKeyGoName(m)

	apiName := ast.CRUDAPIName(name, op)
	hasRels := len(rels) > 0
	hidden := hasHiddenFields(m)

	// @withAuth marks the identity model; @auth protects arbitrary model CRUD.
	modelAuth := findDirective(m.Directives, "auth")
	needAuth := hasDirective(m.Directives, "withAuth") || modelAuth != nil

	switch op {
	case "get":
		writeCRUDHandlerStart(b, apiName)
		if needAuth {
			writeModelAuthorization(b, "\t\t", m, true)
		}
		writeParamID(b, idType, "\t\t")
		own := modelOwnershipField(m) != nil
		fmt.Fprintf(b, "\t\tcols := select%sSQLColumns(req.Select)\n", name)
		if hidden {
			fmt.Fprintf(b, "\t\tif cols == nil { cols = default%sCols }\n", name)
		}
		if own {
			fmt.Fprintf(b, "\t\tresult, err := app.%s.Where(%sWhere.%s.Eq(id)).Where(_ownConditions...).Select(cols...).First(ctx)\n", name, name, idGoName)
		} else {
			fmt.Fprintf(b, "\t\tresult, err := app.%s.Where(%sWhere.%s.Eq(id)).Select(cols...).First(ctx)\n", name, name, idGoName)
		}
		fmt.Fprintf(b, "\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n")
		fmt.Fprintf(b, "\t\tif result == nil {\n\t\t\treturn errors.NotFound.WithData(errors.ResourceError{Resource: %q, ID: errors.%s(id)})\n\t\t}\n", name, resourceIDConstructor(idType))
		if hasRels {
			fmt.Fprintf(b, "\t\tif err := resolve%sRelations(ctx, app, result, req.Select); err != nil {\n", name)
			fmt.Fprintf(b, "\t\t\treturn err\n\t\t}\n")
		}
		writeComputedResolve(b, m, "[]*"+name+"{result}", "\t\t")
		fmt.Fprintf(b, "\t\tif err := result.WriteLuxo(req.Buf, req.FieldMask); err != nil { return err }\n")
		fmt.Fprintf(b, "\t\treturn nil\n")
		fmt.Fprintf(b, "\t}\n}\n\n")

	case "list":
		writeCRUDHandlerStart(b, apiName)
		if needAuth {
			writeModelAuthorization(b, "\t\t", m, true)
		}
		fmt.Fprintf(b, "\t\tcols := select%sSQLColumns(req.Select)\n", name)
		if hidden {
			fmt.Fprintf(b, "\t\tif cols == nil { cols = default%sCols }\n", name)
		}
		fmt.Fprintf(b, "\t\tconds, err := parse%sFilters(req.Filters)\n", name)
		b.WriteString("\t\tif err != nil { return err }\n")
		fmt.Fprintf(b, "\t\tsorts, err := parse%sSorters(req.Sorters)\n", name)
		b.WriteString("\t\tif err != nil { return err }\n")
		if modelOwnershipField(m) != nil {
			b.WriteString("\t\tconds = append(conds, _ownConditions...)\n")
		}
		// Note: @soft deleted_at filter is already in Client.Where(), not added here
		fmt.Fprintf(b, "\t\tq := app.%s.Where(conds...).Select(cols...)\n", name)
		b.WriteString("\t\tif len(sorts) > 0 {\n")
		fmt.Fprintf(b, "\t\t\tq = q.OrderBy(sorts...)\n")
		fmt.Fprintf(b, "\t\t}\n")
		b.WriteString("\t\tresults, total, err := q" + paginatedQuerySuffix + "\n")
		fmt.Fprintf(b, "\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n")
		if hasRels {
			fmt.Fprintf(b, "\t\tif err := resolve%sListRelations(ctx, app, results, req.Select); err != nil {\n", name)
			fmt.Fprintf(b, "\t\t\treturn err\n\t\t}\n")
		}
		writeComputedResolve(b, m, "results", "\t\t")
		// Write paginated response — columnar encoding for lists
		fmt.Fprintf(b, "\t\tif err := WriteColumnar%s(req.Buf, results, req.FieldMask); err != nil { return err }\n", name)
		// Append pagination metadata after columnar data
		fmt.Fprintf(b, "\t\treq.Buf.B = codec.AppendSvarint(req.Buf.B, total)\n")
		fmt.Fprintf(b, "\t\treq.Buf.B = codec.AppendSvarint(req.Buf.B, int64(req.Page))\n")
		fmt.Fprintf(b, "\t\treq.Buf.B = codec.AppendSvarint(req.Buf.B, int64(req.PageSize))\n")
		fmt.Fprintf(b, "\t\treturn nil\n")
		fmt.Fprintf(b, "\t}\n}\n\n")

	case "create":
		generateCreateHandler(b, m, apiName, enums, needAuth, modelAuth)

	case "update":
		g.generateUpdateHandler(b, m, apiName, idType, enums, needAuth, modelAuth)

	case "delete":
		soft := isSoftDelete(m)
		writeCRUDHandlerStart(b, apiName)
		if needAuth {
			writeModelAuthorization(b, "\t\t", m, true)
		}
		writeParamID(b, idType, "\t\t")
		own := modelOwnershipField(m) != nil
		if own {
			method := "Delete"
			if soft {
				method = "SoftDelete"
			}
			fmt.Fprintf(b, "\t\tn, err := app.%s.Where(%sWhere.%s.Eq(id)).Where(_ownConditions...).%s(ctx)\n", name, name, idGoName, method)
		} else if soft {
			fmt.Fprintf(b, "\t\tn, err := app.%s.SoftDelete(ctx, %sWhere.%s.Eq(id))\n", name, name, idGoName)
		} else {
			fmt.Fprintf(b, "\t\tn, err := app.%s.Where(%sWhere.%s.Eq(id)).Delete(ctx)\n", name, name, idGoName)
		}
		fmt.Fprintf(b, "\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n")
		fmt.Fprintf(b, "\t\tif n == 0 {\n\t\t\treturn errors.NotFound.WithData(errors.ResourceError{Resource: %q, ID: errors.%s(id)})\n\t\t}\n", name, resourceIDConstructor(idType))
		fmt.Fprintf(b, "\t\treq.Buf.B = codec.AppendSvarint(req.Buf.B, n)\n")
		fmt.Fprintf(b, "\t\treturn nil\n")
		fmt.Fprintf(b, "\t}\n}\n\n")

	case "deleteMany":
		soft := isSoftDelete(m)
		writeCRUDHandlerStart(b, apiName)
		if needAuth {
			writeModelAuthorization(b, "\t\t", m, true)
		}
		writeParamIDs(b, idType, "\t\t")
		if modelOwnershipField(m) != nil {
			method := "Delete"
			if soft {
				method = "SoftDelete"
			}
			fmt.Fprintf(b, "\t\tn, err := app.%s.Where(%sWhere.%s.In(ids...)).Where(_ownConditions...).%s(ctx)\n", name, name, idGoName, method)
		} else if soft {
			fmt.Fprintf(b, "\t\tn, err := app.%s.SoftDelete(ctx, %sWhere.%s.In(ids...))\n", name, name, idGoName)
		} else {
			fmt.Fprintf(b, "\t\tn, err := app.%s.Where(%sWhere.%s.In(ids...)).Delete(ctx)\n", name, name, idGoName)
		}
		fmt.Fprintf(b, "\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n")
		fmt.Fprintf(b, "\t\treq.Buf.B = codec.AppendSvarint(req.Buf.B, n)\n")
		fmt.Fprintf(b, "\t\treturn nil\n")
		fmt.Fprintf(b, "\t}\n}\n\n")
	}
}

// generateCreateHandler generates a create handler that reads params and calls Create().
func generateCreateHandler(b *strings.Builder, m *ast.ModelDecl, apiName string, enums map[string]bool, needAuth bool, modelAuth *ast.Directive) {
	name := m.Name
	writeCRUDHandlerStart(b, apiName)
	if needAuth {
		writeModelAuthorization(b, "\t\t", m, false)
	}
	fields := mutationInputFields(m, enums, false)
	for _, field := range fields {
		generateMutationInputRead(b, field, "\t\t", enums, false, m.Name)
	}
	fmt.Fprintf(b, "\t\tbuilder := app.%s.Create()\n", name)
	for _, field := range fields {
		generateMutationInputApply(b, field, "Set"+str.Capitalize(field.field.Name), "\t\t", m.Name)
	}

	writeOwnershipMutationCheck(b, m, fields, false)
	fmt.Fprintf(b, "\t\tresult, err := builder.Exec(ctx)\n")
	fmt.Fprintf(b, "\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n")
	writeComputedResolve(b, m, "[]*"+name+"{result}", "\t\t")
	fmt.Fprintf(b, "\t\tif err := result.WriteLuxo(req.Buf, req.FieldMask); err != nil { return err }\n")
	fmt.Fprintf(b, "\t\treturn nil\n")
	fmt.Fprintf(b, "\t}\n")
	fmt.Fprintf(b, "}\n\n")
}

// generateUpdateHandler generates an update handler.
func (g *GeneratorContext) generateUpdateHandler(b *strings.Builder, m *ast.ModelDecl, apiName, idType string, enums map[string]bool, needAuth bool, modelAuth *ast.Directive) {
	name := m.Name
	fields := mutationInputFields(m, enums, true)
	// Reserve the common lookup and response, plus an optional read and setter per field.
	b.Grow(640 + 384*len(fields))
	writeCRUDHandlerStart(b, apiName)
	if needAuth {
		writeModelAuthorization(b, "\t\t", m, true)
	}
	writeParamID(b, idType, "\t\t")
	for _, field := range fields {
		generateMutationInputRead(b, field, "\t\t", enums, true, m.Name)
	}
	owned := modelOwnershipField(m) != nil
	if owned {
		writeStringParts(b, "\t\tresult, err := app.", name, ".Where(", name, "Where.", primaryKeyGoName(m), ".Eq(id)).Where(_ownConditions...).First(ctx)\n")
		b.WriteString("\t\tif err != nil { return err }\n")
	} else {
		// Find returns a bare NotFound for an empty lookup. Add resource data below.
		writeStringParts(b, "\t\tresult, err := app.", name, ".Find(ctx, id)\n")
		b.WriteString("\t\tif err != nil && err != errors.NotFound { return err }\n")
	}
	g.writeCRUDUpdate(b, m, fields, owned)
	// A missing lookup and a row deleted before UPDATE share the same resource error.
	b.WriteString("\t\tif result == nil {\n")
	if owned {
		b.WriteString("\t\t\tif !_authorized { return errors.Forbidden }\n")
	}
	fmt.Fprintf(b, "\t\t\treturn errors.NotFound.WithData(errors.ResourceError{Resource: %q, ID: errors.%s(id)})\n\t\t}\n", name, resourceIDConstructor(idType))
	writeComputedResolve(b, m, "[]*"+name+"{result}", "\t\t")
	b.WriteString("\t\treturn result.WriteLuxo(req.Buf, req.FieldMask)\n\t}\n}\n\n")
}

// Reuse the authorized row when there are no assignments. Exec itself adds
// the managed updatedAt value even if the caller supplied no fields.
func (g *GeneratorContext) writeCRUDUpdate(b *strings.Builder, m *ast.ModelDecl, fields []mutationInputField, owned bool) {
	autoTimestamp := automaticUpdateField(m.Fields, m.Directives) != nil
	if !autoTimestamp && len(fields) == 0 {
		return
	}
	// One optional input controls the entire write. Check its presence once,
	// before constructing the builder, including when its value is null.
	singleInput := !autoTimestamp && len(fields) == 1
	if singleInput {
		writeStringParts(b, "\t\tif result != nil && ", fields[0].field.Name, "Present {\n")
	} else {
		b.WriteString("\t\tif result != nil {\n")
	}
	fmt.Fprintf(b, "\t\t\tbuilder := new%sUpdateBuilder(app.%s.db, %q, id)\n", m.Name, m.Name, g.sqlTable(m.Name))
	encryptedInput := false
	for _, field := range fields {
		encryptedInput = encryptedInput || encryptedField(field.field)
		field.optional = !singleInput
		generateMutationInputApply(b, field, "Set"+str.Capitalize(field.field.Name), "\t\t\t", m.Name)
	}
	writeOwnershipMutationCheck(b, m, fields, true)
	indent := "\t\t\t"
	checkSets := !autoTimestamp && !singleInput
	if checkSets {
		if encryptedInput {
			b.WriteString("\t\t\tif builder._prepareErr != nil {return builder._prepareErr}\n")
		}
		writeStringParts(b, "\t\t\tif len(builder.", mutationSets(privateMutationStorage(m.Fields)), ") != 0 {\n")
		indent = "\t\t\t\t"
	}
	if owned {
		writeStringParts(b, indent, "result, err = builder.ExecWhere(ctx, _ownConditions...)\n")
	} else {
		writeStringParts(b, indent, "result, err = builder.Exec(ctx)\n")
	}
	writeStringParts(b, indent, "if err != nil { return err }\n")
	if owned {
		writeStringParts(b, indent, "if result == nil { return errors.Forbidden }\n")
	}
	if checkSets {
		b.WriteString("\t\t\t}\n")
	}
	b.WriteString("\t\t}\n")
}

// isRelationField detects if a field is a relation to another model.
// Non-built-in, non-enum types are relations. [String]/[Int] are scalar arrays, not relations.
func isRelationField(f *ast.FieldDecl, enums map[string]bool) bool {
	return f.Type != nil && !inferred.ScalarColumnType(f.Type.Name) && !enums[f.Type.Name]
}

// hasHiddenFields checks if a model has any @hidden fields.
func hasHiddenFields(m *ast.ModelDecl) bool {
	for _, f := range m.Fields {
		if hasDirective(f.Directives, "hidden") {
			return true
		}
	}
	return false
}

// generateDefaultCols generates a defaultCols variable that excludes @hidden fields.
// Used when no $select is provided — prevents querying hidden columns.
func (g *GeneratorContext) generateDefaultCols(b *strings.Builder, m *ast.ModelDecl, enums map[string]bool) {
	fmt.Fprintf(b, "// default%sCols excludes @hidden fields from SELECT *.\n", m.Name)
	fmt.Fprintf(b, "var default%sCols = []string{", m.Name)
	first := true
	for _, f := range m.Fields {
		if f.Computed != nil || isRelationField(f, enums) || hasDirective(f.Directives, "hidden") {
			continue
		}
		if !first {
			b.WriteString(", ")
		}
		fmt.Fprintf(b, "%q", g.sqlColumn(f.Name))
		first = false
	}
	b.WriteString("}\n\n")
}

func (g *GeneratorContext) generateSQLColumnSelector(b *strings.Builder, model *ast.ModelDecl, enums map[string]bool) {
	private := hasPrivateSQLFields(model)
	withRequired := g.querySQLSelectors[model.Name]
	g.writeSQLColumnSelector(b, model, enums, false, withRequired && !private)
	if private {
		g.writeSQLColumnSelector(b, model, enums, true, withRequired)
	}
}

func hasPrivateSQLFields(model *ast.ModelDecl) bool {
	if model == nil {
		return false
	}
	for _, field := range model.Fields {
		if field.Type != nil && field.Computed == nil && (hasDirective(field.Directives, "hidden") || hasDirective(field.Directives, "internal")) {
			return true
		}
	}
	return false
}

func (g *GeneratorContext) writeSQLColumnSelector(b *strings.Builder, model *ast.ModelDecl, enums map[string]bool, includePrivate bool, query ...bool) {
	withRequired := len(query) > 0 && query[0]
	primaryKey := declaredKeyName(model.Fields)
	relationLocalKeys := make(map[string]string)
	g.collectProjectionKeys(relationLocalKeys, model, enums)
	fmt.Fprintf(b, "// select%sSQLColumns maps API fields to database columns.\n", model.Name)
	if includePrivate {
		// An unnamed pointer receiver keeps this metadata helper allocation-free
		// and avoids collisions with another model's public selector.
		fmt.Fprintf(b, "func (*%s) loadSQLColumns(fields []*selection.Field", model.Name)
	} else {
		fmt.Fprintf(b, "func select%sSQLColumns(fields []*selection.Field", model.Name)
	}
	if withRequired {
		b.WriteString(", required ...string")
	}
	b.WriteString(") []string {\n")
	b.WriteString("\tif fields == nil { return nil }\n")
	if withRequired {
		b.WriteString("\tcols := make([]string, 0, len(fields)+len(required)+1)\n")
	} else {
		b.WriteString("\tcols := make([]string, 0, len(fields)+1)\n")
	}
	if primaryKey != "" {
		b.WriteString("\thasPrimaryKey := false\n")
	}
	if withRequired {
		b.WriteString("\tfor index := 0; index < len(fields)+len(required); index++ {\n\t\tvar name string\n\t\tif index < len(fields) { name = fields[index].Name } else { name = required[index-len(fields)] }\n\t\tswitch name {\n")
	} else {
		b.WriteString("\tfor _, field := range fields {\n")
		b.WriteString("\t\tswitch field.Name {\n")
	}
	for _, field := range model.Fields {
		if localKey, ok := relationLocalKeys[field.Name]; ok {
			fmt.Fprintf(b, "\t\tcase %q:\n", field.Name)
			fmt.Fprintf(b, "\t\t\tcols = selection.WithColumn(cols, %q)\n", g.sqlColumn(localKey))
			if primaryKey != "" && localKey == primaryKey {
				b.WriteString("\t\t\thasPrimaryKey = true\n")
			}
			continue
		}
		if field.Type == nil || field.Computed != nil || isRelationField(field, enums) ||
			!includePrivate && (hasDirective(field.Directives, "hidden") || hasDirective(field.Directives, "internal")) {
			continue
		}
		fmt.Fprintf(b, "\t\tcase %q:\n", field.Name)
		fmt.Fprintf(b, "\t\t\tcols = selection.WithColumn(cols, %q)\n", g.sqlColumn(field.Name))
		if field.Name == primaryKey {
			b.WriteString("\t\t\thasPrimaryKey = true\n")
		}
	}
	b.WriteString("\t\t}\n")
	b.WriteString("\t}\n")
	if primaryKey != "" {
		fmt.Fprintf(b, "\tif !hasPrimaryKey { cols = append(cols, %q) }\n", g.sqlColumn(primaryKey))
	}
	b.WriteString("\treturn cols\n")
	b.WriteString("}\n\n")
}

// Static reads and request-driven selectors must use the same keys for
// ordinary, projected and aggregate relations, including non-ID joins.
func (g *GeneratorContext) collectProjectionKeys(keys map[string]string, model *ast.ModelDecl, enums map[string]bool) {
	relations := g.analyzeRelations(model, enums)
	if len(relations) == 0 {
		return
	}
	for _, relation := range relations {
		keys[relation.FieldName] = relation.LocalKey
	}
	for _, field := range model.Fields {
		if field.Computed != nil {
			if relation, ok := computedFieldRelation(field, relations); ok {
				keys[field.Name] = relation.LocalKey
			}
		}
	}
}

func computedFieldLocalKey(model *ast.ModelDecl, field *ast.FieldDecl, enums map[string]bool) (string, bool) {
	if field.Computed == nil {
		return "", false
	}
	relation, ok := computedFieldRelation(field, analyzeRelations(model, enums))
	return relation.LocalKey, ok
}

func firstBoolSet(sets []map[string]bool) map[string]bool {
	if len(sets) == 0 {
		return nil
	}
	return sets[0]
}

// A bodyless declaration can add a policy to CRUD without providing a handler.
// Only emitted unary handlers and separately registered streams replace CRUD.
func (g *GeneratorContext) crudHandlerOverrides(unaryNames []string) map[string]bool {
	var streams []streamInfo
	if g.bindingPlan != nil {
		streams = g.bindingPlan.streams
	}
	if len(unaryNames) == 0 && len(streams) == 0 {
		return nil
	}
	overrides := make(map[string]bool, len(unaryNames)+len(streams))
	for _, name := range unaryNames {
		overrides[name] = true
	}
	for i := range streams {
		overrides[streams[i].apiName] = true
	}
	return overrides
}

// generateRegisterFuncWithInferred generates RegisterHandlers with CRUD + inferred handlers.
// Also registers API IDs and param metadata for binary protocol routing.
// Applies @rateLimit middleware; @cache is emitted after handler preflight.
func generateRegisterFuncWithInferred(b *strings.Builder, models []*ast.ModelDecl, inferredNames []string, apiDirs map[string][]*ast.Directive) {
	defaultGenerator().generateRegisterFuncWithInferred(b, models, inferredNames, apiDirs)
}

func (g *GeneratorContext) generateRegisterFuncWithInferred(b *strings.Builder, models []*ast.ModelDecl, inferredNames []string, apiDirs map[string][]*ast.Directive, enumSets ...map[string]bool) {
	g.generateRegisterHandlers(b, models, inferredNames, apiDirs, firstBoolSet(enumSets), g.crudHandlerOverrides(inferredNames), false)
}

func (g *GeneratorContext) generateRegisterHandlers(b *strings.Builder, models []*ast.ModelDecl, inferredNames []string, apiDirs map[string][]*ast.Directive, enums, overrides map[string]bool, localJSON bool) {
	b.WriteString("// RegisterHandlers registers all API handlers with the router.\n")
	b.WriteString("func RegisterHandlers(router *api.Router, app *App) error {\n")

	for _, m := range models {
		for _, op := range crudOperations(m) {
			name := ast.CRUDAPIName(m.Name, op)
			if overrides[name] {
				continue
			}
			writeHandlerRegistrationMode(b, name, apiDirs[name], true)
			g.writeAPIRegistration(b, name, enums)
		}
	}

	for _, name := range inferredNames {
		writeHandlerRegistrationMode(b, name, apiDirs[name], localJSON)
		g.writeAPIRegistration(b, name, enums)
	}

	b.WriteString("\treturn nil\n}\n")
}

// writeHandlerRegistration applies rate limiting before every handler invocation.
// Cache lookups stay inside the handler, after authorization and parameter reads.
func writeHandlerRegistration(b *strings.Builder, name string, directives []*ast.Directive) {
	writeHandlerRegistrationMode(b, name, directives, false)
}

func writeHandlerRegistrationMode(b *strings.Builder, name string, directives []*ast.Directive, localJSON bool) {
	if hasDirective(directives, "cache") {
		b.WriteString("\trouter.RequireCache(")
		writeGoString(b, name)
		b.WriteString(")\n")
	}

	writeRateLimitRegistration(b, name, findDirective(directives, "rateLimit"))

	method := "Handle"
	if localJSON {
		method = "HandleLocal"
	}
	writeStringParts(b, "\trouter.", method, "(")
	writeGoString(b, name)
	writeStringParts(b, ", handle", str.Capitalize(name), "(app))\n")
}

func rateLimitArgs(d *ast.Directive) (gatewayRateLimit, bool) {
	maxLiteral, maxOK := findCodegenDirectiveArg(d.Args, "max", 0).Value.(*ast.Literal)
	window, windowOK := directiveDuration(d, "window", 1)
	if !maxOK || maxLiteral.Kind != token.Int || !windowOK {
		return gatewayRateLimit{}, false
	}
	return gatewayRateLimit{max: decimalIntegerLiteral(maxLiteral.Value), window: window}, true
}

func writeRateLimitRegistration(b *strings.Builder, name string, d *ast.Directive) {
	if d == nil {
		return
	}
	if limit, ok := rateLimitArgs(d); ok {
		fmt.Fprintf(b, "\tif err := router.RequireRateLimit(%q, %s, %s); err != nil { return err }\n", name, limit.max, limit.window)
	}
}

func findCodegenDirectiveArg(args []*ast.NamedArg, name string, position int) *ast.NamedArg {
	for _, arg := range args {
		if arg.Name == name {
			return arg
		}
	}
	if position >= 0 && position < len(args) {
		return args[position]
	}
	return &ast.NamedArg{}
}

func directiveDuration(d *ast.Directive, name string, position int) (string, bool) {
	arg := findCodegenDirectiveArg(d.Args, name, position)
	literal, ok := arg.Value.(*ast.Literal)
	if !ok {
		return "", false
	}
	if literal.Kind == token.Int {
		return decimalIntegerLiteral(literal.Value) + " * time.Second", true
	}
	if literal.Kind != token.Duration {
		return "", false
	}
	return compileDurationLiteral(literal.Value)
}

// collectAPIDirectives collects directives for each API by name.
func collectAPIDirectives(result *semantic.Result) map[string][]*ast.Directive {
	m := make(map[string][]*ast.Directive)
	for _, file := range result.Files {
		for _, api := range file.APIs {
			if len(api.Directives) > 0 {
				m[api.Name] = api.Directives
			}
		}
	}
	return m
}

// generateBatchLoadHandlers generates svc:batchLoad:Model RPC endpoints for each model.
// These endpoints allow remote services to batch-load model data via DataLoader.
// Used in cluster mode: remote service's DataLoader calls this endpoint instead of querying DB.
func generateBatchLoadHandlers(b *strings.Builder, models []*ast.ModelDecl, enumSets ...map[string]bool) {
	defaultGenerator().generateBatchLoadHandlers(b, models, enumSets...)
}

func (g *GeneratorContext) generateBatchLoadHandlers(b *strings.Builder, models []*ast.ModelDecl, enumSets ...map[string]bool) {
	if len(models) == 0 {
		return
	}

	for _, m := range models {
		name := m.Name
		idType := modelIDTypeName(m)
		idGoType := idGoType(m)
		idColumn := g.sqlColumn(primaryKeyFieldName(m))
		paramMethod := idArrayParamMethod(idType)
		enums := firstBoolSet(enumSets)
		if g.events != nil && g.events.embeddedModels[name].owner != nil {
			load := "ReadEmbeddedBatch" + name
			fmt.Fprintf(b, "// %s reads and hydrates a batch within the App's database context.\n", load)
			fmt.Fprintf(b, "func (app *App) %s(ctx context.Context, keys []%s, selected []*selection.Field) ([]*%s, error) {\n", load, idGoType, name)
			writePrimaryBatchSelection(b, name, idGoType, idColumn, "selected", "\t")
			g.writeOwnedBatchRows(b, m, enums, "selected", "\t")
			b.WriteString("\treturn rows, nil\n}\n\n")
		}

		fmt.Fprintf(b, "// handleBatchLoad%s handles svc:batchLoad:%s — batch load by PK for remote DataLoaders.\n", name, name)
		fmt.Fprintf(b, "func handleBatchLoad%s(app *App) api.HandlerFunc {\n", name)
		fmt.Fprintf(b, "\treturn func(ctx context.Context, req *api.Request) error {\n")
		fmt.Fprintf(b, "\t\tkeys, err := req.Param%s(\"keys\")\n", paramMethod)
		fmt.Fprintf(b, "\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n")
		writePrimaryBatchSelection(b, name, idGoType, idColumn, "req.Select", "\t\t")
		g.writeOwnedBatchRows(b, m, enums, "req.Select", "\t\t")
		// Write response: binary array of models
		writeBinaryAppend(b, "\t\t", "req.Buf.B", "codec.AppendArrayHeader(req.Buf.B, len(rows))", "return err")
		fmt.Fprintf(b, "\t\tfor _, row := range rows {\n")
		fmt.Fprintf(b, "\t\t\tif err := row.WriteLuxo(req.Buf, req.FieldMask); err != nil { return err }\n")
		fmt.Fprintf(b, "\t\t}\n")
		fmt.Fprintf(b, "\t\treturn nil\n")
		fmt.Fprintf(b, "\t}\n}\n\n")
	}

	// RegisterBatchLoaders registers batch load endpoints
	b.WriteString("// RegisterBatchLoaders registers batch load RPC endpoints for all models.\n")
	b.WriteString("// Remote services call these endpoints to batch-load model data (cluster mode).\n")
	b.WriteString("func RegisterBatchLoaders(router *api.Router, app *App) error {\n")
	for _, m := range models {
		svcName := "svc:batchLoad:" + m.Name
		fmt.Fprintf(b, "\trouter.HandleInternal(%q, handleBatchLoad%s(app))\n", svcName, m.Name)
		apiID := g.apiID(svcName)
		if apiID > 0 {
			g.writeRegistryRoute(b, svcName, apiID)
			fmt.Fprintf(b, "\tif err := router.Registry.RegisterParams(%q, []api.ParamMeta{{FieldID: %d, Name: \"keys\", Type: %q, IsList: true}}); err != nil { return err }\n", svcName, g.apiParamID(svcName, "keys"), modelIDTypeName(m))
		}
	}
	b.WriteString("\treturn nil\n}\n\n")
}

func writePrimaryBatchSelection(b *strings.Builder, model, idType, idColumn, selected, indent string) {
	writeStringParts(b, indent, "fields := select", model, "SQLColumns(", selected, ")\n")
	writeStringParts(b, indent, "conds := []lux.Condition{lux.New", goTypeToCondField(idType), "(")
	writeGoString(b, idColumn)
	writeStringParts(b, ").In(keys...)}\n")
}

func (g *GeneratorContext) writeOwnedBatchRows(b *strings.Builder, model *ast.ModelDecl, enums map[string]bool, selected, indent string) {
	result := "err"
	if selected != "req.Select" {
		result = "nil, err"
	}
	g.generateSoftDeleteCondition(b, isSoftDelete(model), indent)
	writeStringParts(b, indent, "query, args := lux.BuildSelectSQL(")
	writeGoString(b, g.sqlTable(model.Name))
	writeStringParts(b, ", fields, conds, nil, 0, 0)\n")
	writeStringParts(b, indent, "rows, err := app.DB.QueryRows(ctx, scan", model.Name, ", query, args...)\n")
	writeStringParts(b, indent, "if err != nil { return ", result, " }\n")
	if selected == "req.Select" {
		writeComputedResolve(b, model, "rows", indent)
	} else if modelHasComputedAggregates(model) {
		writeStringParts(b, indent, "if err := resolve", model.Name, "ComputedFields(ctx, app, rows, ", selected, "); err != nil { return ", result, " }\n")
	}
	if len(g.analyzeRelations(model, enums)) > 0 {
		writeStringParts(b, indent, "if err := resolve", model.Name, "ListRelations(ctx, app, rows, ", selected, "); err != nil { return ", result, " }\n")
	}
}

func collectBatchLoadModels(crudModels, allModels []*ast.ModelDecl) []*ast.ModelDecl {
	return defaultGenerator().collectBatchLoadModels(crudModels, allModels)
}

func (g *GeneratorContext) collectBatchLoadModels(crudModels, allModels []*ast.ModelDecl) []*ast.ModelDecl {
	selected := make(map[string]bool, len(crudModels))
	result := make([]*ast.ModelDecl, 0, len(crudModels))
	for _, model := range crudModels {
		if declaredKeyName(model.Fields) == "" {
			continue
		}
		result = append(result, model)
		selected[model.Name] = true
	}
	if g.events == nil {
		return result
	}
	for _, model := range allModels {
		if g.events.hasRemotePrimaryKey(model.Name) && !selected[model.Name] {
			selected[model.Name] = true
			result = append(result, model)
		}
	}
	return result
}

func remoteLoadCallsForResult(result *semantic.Result) []loadCallInfo {
	return defaultGenerator().remoteLoadCallsForResult(result)
}

func (g *GeneratorContext) remoteLoadCallsForResult(result *semantic.Result) []loadCallInfo {
	if g.events == nil || len(result.Files) == 0 {
		return nil
	}
	return g.events.remoteLoadCalls[moduleNameFromFile(result.Files[0].Name)]
}

// generateRemoteNamedLoadHandlers emits internal RPC endpoints used by
// cross-module Model.load(field: value, ...) calls.
func generateRemoteNamedLoadHandlers(b *strings.Builder, result *semantic.Result, models []*ast.ModelDecl, calls []loadCallInfo, enumSets ...map[string]bool) {
	defaultGenerator().generateRemoteNamedLoadHandlers(b, result, models, calls, enumSets...)
}

func (g *GeneratorContext) generateRemoteNamedLoadHandlers(b *strings.Builder, result *semantic.Result, models []*ast.ModelDecl, calls []loadCallInfo, enumSets ...map[string]bool) {
	if len(calls) == 0 {
		return
	}
	modelByName := make(map[string]*ast.ModelDecl, len(models))
	for _, model := range models {
		modelByName[model.Name] = model
	}
	seen := make(map[string]bool)
	var generated []loadCallInfo
	for _, call := range calls {
		serviceName := loadServiceName(call)
		if seen[serviceName] || modelByName[call.modelName] == nil {
			continue
		}
		seen[serviceName] = true
		generated = append(generated, call)
		g.generateRemoteNamedLoadHandler(b, modelByName[call.modelName], call, firstBoolSet(enumSets))
	}
	if len(generated) == 0 {
		return
	}
	b.WriteString("// RegisterRemoteLoaders registers named cross-module load endpoints.\n")
	b.WriteString("func RegisterRemoteLoaders(router *api.Router, app *App) error {\n")
	for _, call := range generated {
		serviceName := loadServiceName(call)
		handlerName := "handleLoad" + loaderNameFromLoadCall(call)
		fmt.Fprintf(b, "\trouter.HandleInternal(%q, %s(app))\n", serviceName, handlerName)
		if apiID := g.apiID(serviceName); apiID > 0 {
			g.writeRegistryRoute(b, serviceName, apiID)
			fmt.Fprintf(b, "\tif err := router.Registry.RegisterParams(%q, []api.ParamMeta{\n", serviceName)
			for i, argName := range call.argNames {
				fmt.Fprintf(b, "\t\t{FieldID: %d, Name: %q, Type: %q, IsList: true},\n",
					g.apiParamID(serviceName, argName), argName, call.argTypeNames[i])
			}
			b.WriteString("\t}); err != nil { return err }\n")
		}
	}
	b.WriteString("\treturn nil\n}\n\n")
	_ = result
}

func generateRemoteNamedLoadHandler(b *strings.Builder, model *ast.ModelDecl, call loadCallInfo, enumSets ...map[string]bool) {
	defaultGenerator().generateRemoteNamedLoadHandler(b, model, call, enumSets...)
}

func (g *GeneratorContext) generateRemoteNamedLoadHandler(b *strings.Builder, model *ast.ModelDecl, call loadCallInfo, enumSets ...map[string]bool) {
	loaderName := loaderNameFromLoadCall(call)
	handlerName := "handleLoad" + loaderName
	keyType := call.argTypes[0]
	keyTypeName := ""
	if len(call.argNames) > 1 {
		keyTypeName = "load" + loaderName + "Key"
		keyType = keyTypeName
		fmt.Fprintf(b, "type %s struct {\n", keyTypeName)
		for i, argName := range call.argNames {
			fmt.Fprintf(b, "\t%s %s\n", str.Capitalize(argName), call.argTypes[i])
		}
		b.WriteString("}\n\n")
	}
	enums := firstBoolSet(enumSets)
	if g.events != nil && g.events.embeddedModels[model.Name].owner != nil {
		g.writeEmbeddedNamedLoad(b, model, call, loaderName, enums)
	}

	fmt.Fprintf(b, "// %s handles %s.\n", handlerName, loadServiceName(call))
	fmt.Fprintf(b, "func %s(app *App) api.HandlerFunc {\n", handlerName)
	b.WriteString("\treturn func(ctx context.Context, req *api.Request) error {\n")
	for i, argName := range call.argNames {
		fmt.Fprintf(b, "\t\t%sKeys, err := req.Param%s(\"%s\")\n", argName, idArrayParamMethod(call.argTypeNames[i]), argName)
		b.WriteString("\t\tif err != nil { return err }\n")
		if i > 0 {
			fmt.Fprintf(b, "\t\tif len(%sKeys) != len(%sKeys) {\n", argName, call.argNames[0])
			fmt.Fprintf(b, "\t\t\treturn errors.BadRequest.WithData(errors.ParamError{Param: %q, Error: %q})\n",
				argName, "array length must match "+call.argNames[0])
			b.WriteString("\t\t}\n")
		}
	}
	g.writeNamedBatchSelection(b, model.Name, call, "req.Select", "\t\t")
	g.writeOwnedBatchRows(b, model, enums, "req.Select", "\t\t")
	fmt.Fprintf(b, "\t\tgrouped := make(map[%s][]*%s, len(%sKeys))\n", keyType, model.Name, call.argNames[0])
	b.WriteString("\t\tfor _, row := range rows {\n")
	fmt.Fprintf(b, "\t\t\tkey := %s\n", loadKeyExpr(call, "row."))
	b.WriteString("\t\t\tgrouped[key] = append(grouped[key], row)\n")
	b.WriteString("\t\t}\n")
	writeBinaryAppend(b, "\t\t", "req.Buf.B", fmt.Sprintf("codec.AppendArrayHeader(req.Buf.B, len(%sKeys))", call.argNames[0]), "return err")
	fmt.Fprintf(b, "\t\tfor i := range %sKeys {\n", call.argNames[0])
	fmt.Fprintf(b, "\t\t\tkey := %s\n", requestLoadKeyExpr(call, keyTypeName))
	b.WriteString("\t\t\titems := grouped[key]\n")
	writeBinaryAppend(b, "\t\t\t", "req.Buf.B", "codec.AppendArrayHeader(req.Buf.B, len(items))", "return err")
	b.WriteString("\t\t\ttmp := api.GetBuf()\n")
	b.WriteString("\t\t\tfor _, item := range items {\n")
	b.WriteString("\t\t\t\ttmp.Reset()\n")
	b.WriteString("\t\t\t\ttmp.Identity = req.Buf.Identity\n")
	b.WriteString("\t\t\t\tif err := item.WriteLuxo(tmp, req.FieldMask); err != nil { api.PutBuf(tmp); return err }\n")
	b.WriteString("\t\t\t\treq.Buf.B = codec.AppendBytes(req.Buf.B, tmp.B)\n")
	b.WriteString("\t\t\t}\n")
	b.WriteString("\t\t\tapi.PutBuf(tmp)\n")
	b.WriteString("\t\t}\n")
	b.WriteString("\t\treturn nil\n")
	b.WriteString("\t}\n")
	b.WriteString("}\n\n")
}

func (g *GeneratorContext) writeEmbeddedNamedLoad(b *strings.Builder, model *ast.ModelDecl, call loadCallInfo, loaderName string, enums map[string]bool) {
	load := "ReadEmbeddedNamed" + loaderName
	fmt.Fprintf(b, "// %s reads and hydrates a named batch within the App's database context.\n", load)
	fmt.Fprintf(b, "func (app *App) %s(ctx context.Context, selected []*selection.Field", load)
	for i, argName := range call.argNames {
		fmt.Fprintf(b, ", %sKeys []%s", argName, call.argTypes[i])
	}
	private := embeddedPrivateLookup(model, call)
	if private {
		fmt.Fprintf(b, ", visit func(*%s, int) error", model.Name)
	}
	fmt.Fprintf(b, ") ([]*%s, error) {\n", model.Name)
	g.writeNamedBatchSelection(b, model.Name, call, "selected", "\t")
	g.writeOwnedBatchRows(b, model, enums, "selected", "\t")
	if private {
		writeEmbeddedNamedVisit(b, call, loaderName)
	}
	b.WriteString("\treturn rows, nil\n}\n\n")
}

// Resolve hidden grouping values to positions in the caller's original keys.
func writeEmbeddedNamedVisit(b *strings.Builder, call loadCallInfo, loaderName string) {
	keyType := call.argTypes[0]
	if len(call.argNames) > 1 {
		keyType = "load" + loaderName + "Key"
	}
	first := call.argNames[0]
	fmt.Fprintf(b, "\tkeyIndexes := make(map[%s]int, len(%sKeys))\n", keyType, first)
	fmt.Fprintf(b, "\tfor i := range %sKeys { keyIndexes[%s] = i }\n", first, requestLoadKeyExpr(call, keyType))
	b.WriteString("\tfor _, row := range rows {\n")
	fmt.Fprintf(b, "\t\tif index, ok := keyIndexes[%s]; ok {\n", loadKeyExpr(call, "row."))
	b.WriteString("\t\t\tif err := visit(row, index); err != nil { return nil, err }\n\t\t}\n\t}\n")
}

func (g *GeneratorContext) writeNamedBatchSelection(b *strings.Builder, model string, call loadCallInfo, selected, indent string) {
	fmt.Fprintf(b, "%sfields := select%sSQLColumns(%s)\n", indent, model, selected)
	for _, argName := range call.argNames {
		g.generateRequiredSQLField(b, g.sqlColumn(argName))
	}
	if len(call.argNames) == 1 {
		fmt.Fprintf(b, "%sconds := []lux.Condition{lux.New%s(%q).In(%sKeys...)}\n", indent, goTypeToCondField(call.argTypes[0]), g.sqlColumn(call.argNames[0]), call.argNames[0])
	} else {
		g.generateCompositeLoadConditions(b, indent, call, true)
	}
}

func loadKeyExpr(call loadCallInfo, prefix string) string {
	if len(call.argNames) == 1 {
		return prefix + str.Capitalize(call.argNames[0])
	}
	var b strings.Builder
	b.WriteString("load" + loaderNameFromLoadCall(call) + "Key{")
	for i, argName := range call.argNames {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%s: %s%s", str.Capitalize(argName), prefix, str.Capitalize(argName))
	}
	b.WriteByte('}')
	return b.String()
}

func requestLoadKeyExpr(call loadCallInfo, keyTypeName string) string {
	if len(call.argNames) == 1 {
		return call.argNames[0] + "Keys[i]"
	}
	var b strings.Builder
	b.WriteString(keyTypeName + "{")
	for i, argName := range call.argNames {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%s: %sKeys[i]", str.Capitalize(argName), argName)
	}
	b.WriteByte('}')
	return b.String()
}

func idArrayParamMethod(typeName string) string {
	switch typeName {
	case "String":
		return "StringArray"
	case "UUID":
		return "UUIDArray"
	default:
		return "IntArray"
	}
}

func generateSelectedSQLFields(b *strings.Builder, model *ast.ModelDecl, enumSets ...map[string]bool) {
	defaultGenerator().generateSelectedSQLFields(b, model, enumSets...)
}

func (g *GeneratorContext) generateSelectedSQLFields(b *strings.Builder, model *ast.ModelDecl, enumSets ...map[string]bool) {
	enums := firstBoolSet(enumSets)
	b.WriteString("\t\tfieldMask := codec.SelectionMaskFields(req.FieldMask)\n")
	b.WriteString("\t\tvar fields []string\n")
	b.WriteString("\t\tif len(fieldMask) > 0 {\n")
	b.WriteString("\t\t\tfields = make([]string, 0, len(fieldMask))\n")
	fmt.Fprintf(b, "\t\t\tfields = append(fields, %q)\n", g.sqlColumn(primaryKeyFieldName(model)))
	for _, field := range model.Fields {
		if localKey, ok := computedFieldLocalKey(model, field, enums); ok {
			if fieldID := g.modelFieldID(model.Name, field.Name); fieldID > 0 {
				fmt.Fprintf(b, "\t\t\tif codec.FieldMaskHas(fieldMask, %d) { fields = selection.WithColumn(fields, %q) }\n",
					fieldID, g.sqlColumn(localKey))
			}
			continue
		}
		if field.Name == primaryKeyFieldName(model) || field.Computed != nil || isRelationField(field, enums) {
			continue
		}
		fieldID := g.modelFieldID(model.Name, field.Name)
		if fieldID <= 0 {
			continue
		}
		fmt.Fprintf(b, "\t\t\tif codec.FieldMaskHas(fieldMask, %d) { fields = append(fields, %q) }\n",
			fieldID, g.sqlColumn(field.Name))
	}
	b.WriteString("\t\t}\n")
}

// writeAPIRegistration generates router.Registry.Register + RegisterParams calls.
func writeAPIRegistration(b *strings.Builder, name string) {
	defaultGenerator().writeAPIRegistration(b, name)
}

func (g *GeneratorContext) writeAPIRegistration(b *strings.Builder, name string, enumSets ...map[string]bool) {
	id := g.apiID(name)
	if id == 0 {
		return
	}
	g.writeRegistryRoute(b, name, id)
	g.writeAPIParameterRegistration(b, name, g.requestParams[name], firstBoolSet(enumSets))
}

// Reserve enough space in the stack buffer for the fixed syntax and the field ID.
// Longer identifiers keep fmt's pooled formatting buffer.
const registryIdentifierStackLimit = 40

func (g *GeneratorContext) writeAPIParameterRegistration(b *strings.Builder, name string, declarations []*ast.ParamDecl, enums map[string]bool) {
	params := g.apiParamIDs(name)
	if len(params) == 0 {
		return
	}
	type registeredParam struct {
		declaration *ast.ParamDecl
		id          int
	}
	var workspace [8]registeredParam
	registered := workspace[:0]
	if len(params) > len(workspace) {
		registered = make([]registeredParam, 0, len(params))
	}
	for _, param := range declarations {
		if id := params[param.Name]; id > 0 {
			registered = append(registered, registeredParam{declaration: param, id: id})
		}
	}
	if len(registered) == 0 {
		return
	}
	slices.SortFunc(registered, func(a, b registeredParam) int { return cmp.Compare(a.id, b.id) })
	const opening, closing = "\tif err := router.Registry.RegisterParams(", ", []api.ParamMeta{\n"
	if len(name) > registryIdentifierStackLimit {
		fmt.Fprintf(b, opening+"%q"+closing, name)
	} else {
		var scratch [128]byte
		prefix := append(scratch[:0], opening...)
		prefix = strconv.AppendQuote(prefix, name)
		b.Write(append(prefix, closing...))
	}
	for _, param := range registered {
		g.writeRegisteredParam(b, param.declaration, param.id, enums)
	}
	b.WriteString("\t}); err != nil { return err }\n")
}

func (g *GeneratorContext) writeRegistryRoute(b *strings.Builder, name string, id int) {
	if g.registrations != nil {
		method := g.registrations[name]
		method.id = id
		method.handlers++
		g.registrations[name] = method
	}
	const opening, closing = "\tif err := router.Registry.Register(", "); err != nil { return err }\n"
	if len(name) > registryIdentifierStackLimit {
		fmt.Fprintf(b, opening+"%q, %d"+closing, name, id)
		return
	}
	var scratch [128]byte
	line := append(scratch[:0], opening...)
	line = strconv.AppendQuote(line, name)
	line = append(line, ", "...)
	line = strconv.AppendInt(line, int64(id), 10)
	b.Write(append(line, closing...))
}

func (g *GeneratorContext) writeRegisteredParam(b *strings.Builder, param *ast.ParamDecl, id int, enums map[string]bool) {
	kind := g.schemaFieldKind(param.Type.Name, enums)
	wireType, typeName := kind.String(), schemaParamTypeName(kind, param.Type.Name)
	const nameField, typeField, typeNameField, idField = "\t\t{Name: ", ", Type: ", ", TypeName: ", ", FieldID: "
	if len(param.Name)+len(wireType)+len(typeName) > registryIdentifierStackLimit {
		fmt.Fprintf(b, nameField+"%q"+typeField+"%q", param.Name, wireType)
		if typeName != "" {
			fmt.Fprintf(b, typeNameField+"%q", typeName)
		}
		fmt.Fprintf(b, idField+"%d", id)
	} else {
		var scratch [128]byte
		line := append(scratch[:0], nameField...)
		line = strconv.AppendQuote(line, param.Name)
		line = append(line, typeField...)
		line = strconv.AppendQuote(line, wireType)
		if typeName != "" {
			line = append(line, typeNameField...)
			line = strconv.AppendQuote(line, typeName)
		}
		line = append(line, idField...)
		b.Write(strconv.AppendInt(line, int64(id), 10))
	}
	if param.Type.IsList {
		b.WriteString(", IsList: true")
	}
	if param.Type.Nullable {
		b.WriteString(", Nullable: true")
	}
	b.WriteString("},\n")
}

// idGoType returns the Go type of the id field.
func idGoType(m *ast.ModelDecl) string {
	if field := primaryKeyField(m); field != nil {
		return resolveGoType(field.Type)
	}
	return "int64"
}

// writeParamID generates id parameter extraction code for CRUD handlers.
func writeParamID(b *strings.Builder, idType, indent string) {
	writeRequiredParam(b, "id", "id", paramMethod(idType), indent)
}

func writeParamIDs(b *strings.Builder, idType, indent string) {
	writeRequiredParam(b, "ids", "ids", paramMethod("[]"+idType), indent)
}

// paramMethod returns the Request method name for a Go type.
// Returns "" for named types that need generated extraction.
func paramMethod(goType string) string {
	switch goType {
	case "int64":
		return "Int"
	case "float64":
		return "Float"
	case "string":
		return "String"
	case "time.Time":
		return "DateTime"
	case "bool":
		return "Bool"
	case "[]int64":
		return "IntArray"
	case "[]string":
		return "StringArray"
	case "time.Duration":
		return "Duration"
	case "uuid.UUID":
		return "UUID"
	case "decimal.Decimal":
		return "Decimal"
	case "[]byte":
		return "Bytes"
	case "json.RawMessage":
		return "RawJSON"
	case "[]float64":
		return "FloatArray"
	case "[]bool":
		return "BoolArray"
	case "[]time.Time":
		return "DateTimeArray"
	case "[]time.Duration":
		return "DurationArray"
	case "[]uuid.UUID":
		return "UUIDArray"
	case "[]decimal.Decimal":
		return "DecimalArray"
	case "[][]byte":
		return "BytesArray"
	case "[]json.RawMessage":
		return "RawJSONArray"
	default:
		return "" // named types use generated structured or enum readers
	}
}

// bodyContainsAwait checks if an API body block contains any AwaitExpr.
func bodyContainsAwait(block *ast.Block) bool {
	found := false
	ast.WalkExprs(block, func(expr ast.Expr) {
		if _, ok := expr.(*ast.AwaitExpr); ok {
			found = true
		}
	})
	return found
}

// bodyContainsTransaction checks if an API body block contains a transaction call.
// transaction { ... } is parsed as CallExpr("transaction", lambda).
func bodyContainsTransaction(block *ast.Block) bool {
	if block == nil {
		return false
	}
	found := false
	ast.WalkExprs(block, func(expression ast.Expr) {
		switch value := expression.(type) {
		case *ast.TransactionExpr:
			found = true
		case *ast.CallExpr:
			if transactionCallBody(value) != nil {
				found = true
			}
		}
	})
	return found
}

// bodyContainsTemplateString checks if an API body uses template strings.
func bodyContainsTemplateString(block *ast.Block) bool {
	if block == nil {
		return false
	}
	for _, stmt := range block.Stmts {
		if vs, ok := stmt.(*ast.ValStmt); ok {
			if _, ok := vs.Value.(*ast.TemplateString); ok {
				return true
			}
		}
		if rs, ok := stmt.(*ast.ReturnStmt); ok && rs.Value != nil {
			if _, ok := rs.Value.(*ast.TemplateString); ok {
				return true
			}
		}
	}
	return false
}

func writeCRUDAuthCheck(b *strings.Builder, indent string, modelAuth *ast.Directive) {
	if modelAuth != nil {
		writeAuthCheck(b, indent, modelAuth)
		return
	}
	writeAuthCheck(b, indent)
}

// writeAuthCheck generates the identity nil-check guard at the start of a handler.
// Used by CRUD handlers (@withAuth on model) and compiled APIs (@auth on API).
//
// Supported patterns:
//
//	@auth                          → nil check only (any authenticated user)
//	@auth(Admin)                   → role == "Admin"
//	@auth(Admin, Moderator)        → role in ["Admin", "Moderator"]
//	@auth(own: "id")               → identity.ID() == id param
//	@auth(Admin, own: "userId")    → role == "Admin" OR owns resource
//	@auth(permission: { expr })    → compile permission lambda expression
func writeAuthCheck(b *strings.Builder, indent string, directives ...*ast.Directive) {
	fmt.Fprintf(b, "%sidentity := luvia.Identity(ctx)\n", indent)
	fmt.Fprintf(b, "%sif identity == nil {\n", indent)
	fmt.Fprintf(b, "%s\treturn errors.Unauthorized\n", indent)
	fmt.Fprintf(b, "%s}\n", indent)
	fmt.Fprintf(b, "%sreq.Buf.Identity = identity\n", indent)

	if len(directives) == 0 || directives[0] == nil {
		return
	}
	writeAuthorizationCheck(b, indent, directives[0])
}

func writeAuthSubjectCheck(b *strings.Builder, indent string, d *ast.Directive) {
	if d != nil && d.AuthSubject != "" {
		fmt.Fprintf(b, "%sif identity.Subject() != %q { return errors.Unauthorized }\n", indent, d.AuthSubject)
	}
}

func writeAuthorizationCheck(b *strings.Builder, indent string, d *ast.Directive) {
	writeAuthSubjectCheck(b, indent, d)
	if !writeAuthorizationDecision(b, indent, d) {
		return
	}
	fmt.Fprintf(b, "%sif !_authorized {\n%s\treturn errors.Forbidden\n%s}\n", indent, indent, indent)
}

func writeAuthorizationDecision(b *strings.Builder, indent string, d *ast.Directive) bool {

	// Collect roles (positional args) and named args
	var roles []string
	var ownField string
	var permissionExpr string

	for _, arg := range d.Args {
		if arg.Name == "role" {
			if lit, ok := arg.Value.(*ast.Literal); ok && lit.Kind == token.String {
				roles = append(roles, lit.Value)
			}
		} else if arg.Name == "" {
			// Positional arg = allowed role name
			if ident, ok := arg.Value.(*ast.Ident); ok {
				roles = append(roles, ident.Name)
			}
		} else if arg.Name == "own" {
			// Ownership: identity.ID() must match this request param
			if lit, ok := arg.Value.(*ast.Literal); ok {
				ownField = lit.Value
			} else if ident, ok := arg.Value.(*ast.Ident); ok {
				ownField = ident.Name
			}
		} else if arg.Name == "permission" {
			permissionExpr = compilePermissionLambda(arg.Value)
		}
	}

	// No additional checks needed
	if len(roles) == 0 && ownField == "" && permissionExpr == "" {
		return false
	}

	// Generate authorization check
	// Multiple conditions are OR'd: role match OR ownership OR permission
	fmt.Fprintf(b, "%s_authorized := false\n", indent)

	// Role check: single or multiple roles
	if len(roles) == 1 {
		fmt.Fprintf(b, "%sif identity.String(\"role\") == %q { _authorized = true }\n", indent, roles[0])
	} else if len(roles) > 1 {
		fmt.Fprintf(b, "%sswitch identity.String(\"role\") {\n", indent)
		fmt.Fprintf(b, "%scase ", indent)
		for index, role := range roles {
			if index > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(b, "%q", role)
		}
		b.WriteString(":\n")
		fmt.Fprintf(b, "%s\t_authorized = true\n", indent)
		fmt.Fprintf(b, "%s}\n", indent)
	}

	// Ownership check: extract param inline for early auth
	if ownField != "" {
		fmt.Fprintf(b, "%sif !_authorized {\n", indent)
		fmt.Fprintf(b, "%s\tif _identityID, _identityValid := identity.Get(\"id\").Int64(); _identityValid {\n", indent)
		fmt.Fprintf(b, "%s\t\tif _ownID, _ownErr := req.ParamInt(%q); _ownErr == nil && _identityID == _ownID { _authorized = true }\n", indent, ownField)
		fmt.Fprintf(b, "%s\t}\n%s}\n", indent, indent)
	}

	if permissionExpr != "" {
		fmt.Fprintf(b, "%sif %s { _authorized = true }\n", indent, permissionExpr)
	}

	return true
}

// compilePermissionLambda rejects unsupported authorization instead of omitting it.
func compilePermissionLambda(expr ast.Expr) string {
	lambda, ok := expr.(*ast.LambdaExpr)
	if !ok || lambda.Body == nil || len(lambda.Body.Stmts) != 1 {
		panic(&InternalCompilerError{Detail: "invalid @auth permission: expected one condition expression"})
	}
	statement, ok := lambda.Body.Stmts[0].(*ast.ExprStmt)
	if !ok {
		panic(&InternalCompilerError{Detail: "invalid @auth permission: expected a condition expression"})
	}
	compiled := compilePermissionExpr(statement.Expr)
	if compiled == "" {
		compiled = compileTypedPermissionCondition(statement.Expr)
	}
	if compiled == "" {
		panic(&InternalCompilerError{Detail: "unsupported @auth permission expression"})
	}
	return compiled
}

// compilePermissionExpr compiles a permission lambda expression to Go code.
// Supports text literals and semantically resolved enum constants on the right.
func compilePermissionExpr(expr ast.Expr) string {
	if member, ok := expr.(*ast.MemberExpr); ok && member.GetTypeTag() == "Boolean" {
		if ident, ok := member.Object.(*ast.Ident); ok && ident.Name == "my" {
			return fmt.Sprintf("func() bool { value, valid := identity.Get(%q).Bool(); return valid && value }()", member.Field)
		}
	}
	bin, ok := expr.(*ast.BinaryExpr)
	if !ok {
		return ""
	}

	// The current permission emitter only supports text identity comparisons.
	left := ""
	if member, ok := bin.Left.(*ast.MemberExpr); ok {
		if ident, ok := member.Object.(*ast.Ident); ok && ident.Name == "my" {
			left = fmt.Sprintf("identity.Get(%q).String()", member.Field)
		}
	}
	if left == "" {
		return ""
	}

	// Never reinterpret variable names or arbitrary member names as string values.
	right := ""
	if lit, ok := bin.Right.(*ast.Literal); ok {
		if lit.Kind != token.String {
			return ""
		}
		right = fmt.Sprintf("%q", lit.Value)
	} else if member, ok := bin.Right.(*ast.MemberExpr); ok && member.EnumConstant {
		// Enum.VALUE → "VALUE"
		right = fmt.Sprintf("%q", member.Field)
	}
	if right == "" {
		return ""
	}

	validation := "valid"
	if member, ok := bin.Left.(*ast.MemberExpr); ok && member.IsEnumType() {
		validation += " && " + member.GetTypeTag() + "(value).IsValid()"
	}
	return fmt.Sprintf("func() bool { value, valid := %s; return %s && value %s %s }()", left, validation, bin.Op, right)
}

// detectAuthNeeded checks if luvia import is needed in handler.gen.go.
func detectAuthNeeded(result *semantic.Result, models []*ast.ModelDecl) bool {
	for _, m := range models {
		if hasDirective(m.Directives, "withAuth") || hasDirective(m.Directives, "auth") {
			return true
		}
	}
	for _, file := range result.Files {
		for _, api := range file.APIs {
			if hasDirective(api.Directives, "auth") {
				return true
			}
		}
		for _, fn := range file.Functions {
			if hasDirective(fn.Directives, "auth") {
				return true
			}
		}
	}
	return false
}

// scanModelsForHash checks if any CRUD model has @hash fields AND generates write operations.
// Only returns true when generated code will actually call luxocrypto.HashPassword.
func scanModelsForHash(models []*ast.ModelDecl) bool {
	for _, m := range models {
		if !hasCrud(m) {
			continue
		}
		hasHash := false
		for _, f := range m.Fields {
			if hasDirective(f.Directives, "hash") {
				hasHash = true
				break
			}
		}
		if !hasHash {
			continue
		}
		// Only need luxocrypto if CRUD includes write operations
		for _, op := range crudOperations(m) {
			if op == "create" || op == "update" || op == "createMany" || op == "updateMany" || op == "upsert" {
				return true
			}
		}
	}
	return false
}

// scanForTimeImport checks if generated handler code will emit time.* identifiers.
// Only Duration conversion statements need time.* identifiers here; DateTime
// parameters are already time.Time values returned by the typed request reader.
func scanForTimeImport(result *semantic.Result, models []*ast.ModelDecl) bool {
	for _, m := range models {
		for _, f := range m.Fields {
			if f.Type != nil && f.Type.Name == "Duration" {
				return true
			}
		}
	}
	for _, file := range result.Files {
		for _, fn := range file.Functions {
			for _, p := range fn.Params {
				if p.Type != nil && p.Type.Name == "Duration" {
					return true
				}
			}
		}
		for _, api := range file.APIs {
			for _, p := range api.Params {
				if p.Type != nil && p.Type.Name == "Duration" {
					return true
				}
			}
		}
	}
	return false
}

// scanModelsForJSON checks if any CRUD model has deleteMany with non-standard ID type.
func scanModelsForJSON(models []*ast.ModelDecl) bool {
	for _, m := range models {
		if hasCrud(m) {
			idType := idGoType(m)
			if idType != "int64" && idType != "string" {
				for _, op := range crudOperations(m) {
					if op == "deleteMany" {
						return true
					}
				}
			}
		}
	}
	return false
}

// Emit the business-value checks shared by every typed write.
func generateFieldValidation(b *strings.Builder, f *ast.FieldDecl, varName, indent string) {
	isString := f.Type != nil && f.Type.Name == "String"
	if isString {
		generateStringValidation(b, f, varName, indent)
	}
	if f.Type != nil && (f.Type.Name == "Int" || f.Type.Name == "Float") {
		generateNumericValidation(b, f, varName, indent)
	}
}

func generateStringValidation(b *strings.Builder, f *ast.FieldDecl, varName, indent string) {
	name := f.Name
	if hasDirective(f.Directives, "notBlank") {
		writeValidationCheck(b, indent, name,
			fmt.Sprintf("strings.TrimSpace(%s) == \"\"", varName), "must not be blank")
	}
	if hasDirective(f.Directives, "email") {
		writeValidationCheck(b, indent, name,
			fmt.Sprintf("!strings.Contains(%s, \"@\") || !strings.Contains(%s, \".\")", varName, varName), "invalid email format")
	}
	for _, d := range f.Directives {
		if d.Name == "minLength" && len(d.Args) > 0 {
			if lit, ok := d.Args[0].Value.(*ast.Literal); ok {
				writeValidationCheck(b, indent, name,
					fmt.Sprintf("len(%s) < %s", varName, compileNumericLiteral(lit)), "too short, min "+lit.Value)
			}
		}
		if d.Name == "maxLength" && len(d.Args) > 0 {
			if lit, ok := d.Args[0].Value.(*ast.Literal); ok {
				writeValidationCheck(b, indent, name,
					fmt.Sprintf("len(%s) > %s", varName, compileNumericLiteral(lit)), "too long, max "+lit.Value)
			}
		}
	}
}

func generateNumericValidation(b *strings.Builder, f *ast.FieldDecl, varName, indent string) {
	for _, d := range f.Directives {
		if d.Name == "range" && len(d.Args) >= 2 {
			minimum, minLabel, minOk := numericValidationBound(d.Args[0].Value)
			maximum, maxLabel, maxOk := numericValidationBound(d.Args[1].Value)
			if minOk && maxOk {
				if f.Type != nil && f.Type.Name == "Float" {
					writeValidationCheckParts(b, indent, f.Name, "out of range ["+minLabel+", "+maxLabel+"]",
						"!(", varName, ">=", minimum, "&&", varName, "<=", maximum, ")")
					continue
				}
				writeValidationCheckParts(b, indent, f.Name, "out of range ["+minLabel+", "+maxLabel+"]",
					varName, " < ", minimum, " || ", varName, " > ", maximum)
			}
		}
	}
}

// A sign is a unary AST node, not part of the literal token. Preserve its
// numeric type and group nested signs so Go cannot read them as ++ or --.
func numericValidationBound(expression ast.Expr) (value, label string, ok bool) {
	switch expression := expression.(type) {
	case *ast.Literal:
		return compileNumericLiteral(expression), expression.Value, true
	case *ast.UnaryExpr:
		if expression.Op == "+" || expression.Op == "-" {
			value, label, ok := numericValidationBound(expression.Value)
			if ok {
				return compileUnaryOperation(expression, "("+value+")"), expression.Op + label, true
			}
		}
	}
	return "", "", false
}

func writeValidationCheck(b *strings.Builder, indent, field, cond, errMsg string) {
	writeValidationCheckParts(b, indent, field, errMsg, cond)
}

// Quote once and reserve the full check without joining its condition.
func writeValidationCheckParts(b *strings.Builder, indent, field, errMsg string, conditionParts ...string) {
	const failure = "\treturn errors.BadRequest.WithData(errors.ParamError{Param: "
	var scratch [128]byte
	quoted := strconv.AppendQuote(scratch[:0], field)
	fieldEnd := len(quoted)
	quoted = strconv.AppendQuote(quoted, errMsg)
	size := 3*len(indent) + len("if ") + len(" {\n") + len(failure) +
		len(", Error: ") + len("})\n") + len("}\n") + len(quoted)
	for _, part := range conditionParts {
		size += len(part)
	}
	b.Grow(size)
	writeStringParts(b, indent, "if ")
	writeStringParts(b, conditionParts...)
	writeStringParts(b, " {\n", indent, failure)
	b.Write(quoted[:fieldEnd])
	b.WriteString(", Error: ")
	b.Write(quoted[fieldEnd:])
	writeStringParts(b, "})\n", indent, "}\n")
}

// scanModelsForValidation checks if any CRUD model has validation directives.
// Returns (hasValidation, hasPattern) — hasValidation needs strings, hasPattern needs regexp.
func scanModelsForValidation(models []*ast.ModelDecl) (bool, bool) {
	hasValidation := false
	hasPattern := false
	for _, m := range models {
		if !hasCrud(m) {
			continue
		}
		for _, f := range m.Fields {
			for _, d := range f.Directives {
				switch d.Name {
				case "notBlank", "email", "minLength", "maxLength":
					hasValidation = true
				case "pattern":
					hasPattern = true
					hasValidation = true
				}
			}
		}
	}
	return hasValidation, hasPattern
}

// fieldDirectiveFunction lowers field expressions without mutating analyzed source nodes.
// Nullable guards belong to the writer/save caller; the body sees a present value.
func fieldDirectiveFunction(field *ast.FieldDecl, directive *ast.Directive, name string) *ast.FnDecl {
	if field.Type == nil || directive.Body == nil || len(directive.Args) != 0 || len(directive.Body.Stmts) == 0 {
		panic(&InternalCompilerError{Detail: "invalid field function for " + field.Name})
	}
	typ := *field.Type
	typ.Nullable = false
	value := &ast.Ident{Name: "it"}
	value.SetTypeTag(typ.Name)
	value.SetListType(typ.IsList)
	value.SetNullable(typ.Nullable)
	statements := make([]ast.Stmt, 0, len(directive.Body.Stmts)+1)
	switch directive.Name {
	case "transform":
		statement, ok := directive.Body.Stmts[0].(*ast.ExprStmt)
		if !ok || statement.Expr == nil || len(directive.Body.Stmts) != 1 {
			panic(&InternalCompilerError{Detail: "invalid @transform expression for field " + field.Name})
		}
		statements = append(statements, &ast.ReturnStmt{Pos: statement.Pos, Value: statement.Expr})
	case "beforeSave":
		for _, statement := range directive.Body.Stmts {
			expression, operator := beforeSaveAssignment(statement)
			if expression == nil {
				panic(&InternalCompilerError{Detail: "invalid @beforeSave statement for field " + field.Name})
			}
			statements = append(statements, &ast.AssignStmt{Pos: field.Pos, Target: value, Op: operator, Value: expression})
		}
		statements = append(statements, &ast.ReturnStmt{Pos: field.Pos, Value: value})
	default:
		panic(&InternalCompilerError{Detail: "unsupported field function directive " + directive.Name})
	}
	return &ast.FnDecl{Pos: field.Pos, Name: name, Params: []*ast.ParamDecl{{Name: "it", Type: &typ}}, ReturnType: &typ, Body: &ast.Block{Pos: directive.Body.Pos, Stmts: statements}}
}

// generateBeforeSave compiles @beforeSave { body } for a field.
// `it` in the body refers to the field variable.
func generateBeforeSave(b *strings.Builder, f *ast.FieldDecl, varName, indent string) {
	for _, directive := range f.Directives {
		if directive.Name != "beforeSave" {
			continue
		}
		if directive.Body == nil || len(directive.Body.Stmts) == 0 || len(directive.Args) != 0 {
			panic(&InternalCompilerError{Detail: "invalid @beforeSave body for field " + f.Name})
		}
		for _, statement := range directive.Body.Stmts {
			expression, operator := beforeSaveAssignment(statement)
			if expression == nil {
				panic(&InternalCompilerError{Detail: "invalid @beforeSave statement for field " + f.Name})
			}
			code := compileFieldExpr(expression, varName)
			if code == "" {
				panic(&InternalCompilerError{Detail: "unsupported @beforeSave expression for field " + f.Name})
			}
			if f.Type != nil && f.Type.Name == "DateTime" && isDurationExpr(expression) && (operator == "+=" || operator == "-=") {
				code = compileDateOffset(varName, code, strings.TrimSuffix(operator, "="))
				operator = "="
			}
			fmt.Fprintf(b, "%s%s %s %s\n", indent, varName, operator, code)
		}
	}
}

func beforeSaveAssignment(statement ast.Stmt) (ast.Expr, string) {
	switch value := statement.(type) {
	case *ast.ExprStmt:
		return value.Expr, "="
	case *ast.AssignStmt:
		target, ok := value.Target.(*ast.Ident)
		if !ok || target.Name != "it" {
			return nil, ""
		}
		switch value.Op {
		case "=", "+=", "-=", "*=", "/=", "%=":
			return value.Value, value.Op
		}
	}
	return nil, ""
}

// compileFieldExpr compiles a field-level expression where `it` refers to the field variable.
func compileFieldExpr(expr ast.Expr, itVar string) string {
	switch e := expr.(type) {
	case *ast.BinaryExpr:
		return compileFieldBinary(e, itVar)
	case *ast.UnaryExpr:
		return compileFieldUnary(e, itVar)
	case *ast.CallExpr:
		if member, ok := e.Func.(*ast.MemberExpr); ok {
			return compileFieldMethod(e, member, itVar)
		}
		// Free function call: slugify(it) → slugify(varName)
		if ident, ok := e.Func.(*ast.Ident); ok {
			args := make([]string, 0, len(e.Args))
			for _, a := range e.Args {
				compiled := compileFieldExpr(a.Value, itVar)
				if compiled == "" {
					return ""
				}
				args = append(args, compiled)
			}
			return fmt.Sprintf("%s(%s)", ident.Name, strings.Join(args, ", "))
		}
	case *ast.MemberExpr:
		if e.Object != nil && e.Object.GetTypeTag() == "String" && !e.Object.IsListType() {
			switch e.Field {
			case "length", "size", "isEmpty":
				return compileFieldMethod(&ast.CallExpr{Func: e}, e, itVar)
			}
		}
		if ident, ok := e.Object.(*ast.Ident); ok && e.EnumConstant {
			return ident.Name + e.Field
		}
		if ident, ok := e.Object.(*ast.Ident); ok && ident.Name == "it" {
			return itVar + "." + str.Capitalize(e.Field)
		}
	case *ast.Ident:
		if e.Name == "it" {
			return itVar
		}
		return e.Name
	case *ast.Literal:
		if e.Kind == token.Duration {
			code, _ := compileDurationLiteral(e.Value)
			return code
		}
		if e.Kind == token.Int || e.Kind == token.Float || e.Kind == token.True || e.Kind == token.False {
			return compileNumericLiteral(e)
		}
		return fmt.Sprintf("%q", e.Value)
	}
	return ""
}

// Failed children must invalidate the whole generated call.
// Normal analysis binds the supported fixed argument slots before field-method lowering.
// Retain invalid-slot handling for inconsistent named-argument metadata.
func compileFieldMethod(call *ast.CallExpr, member *ast.MemberExpr, itVar string) string {
	if name, ok := member.Object.(*ast.Ident); ok && name.Name == "json" && name.GetTypeTag() == "" {
		if _, supported := builtin.JSONMethod(member.Field); supported {
			return compileFieldJSONCall(call, member.Field, itVar)
		}
	}
	positions, valid := fieldStringArgumentOrder(call, member.Field)
	if !valid {
		return ""
	}
	failed := false
	compile := func(expression ast.Expr) string {
		value := compileFieldExpr(expression, itVar)
		if value == "" {
			failed = true
		}
		return value
	}
	object := func() string { return compile(member.Object) }
	argument := func(index int) string {
		index = positions[index]
		if index < 0 || index >= len(call.Args) || call.Args[index] == nil {
			failed = true
			return ""
		}
		return compile(call.Args[index].Value)
	}
	result := compileStringTransform(member.Field, object, argument, len(call.Args))
	if result == "" {
		result = compileStringQuery(member.Field, object, argument, len(call.Args))
	}
	if result == "" {
		result = compileStringConvert(member.Field, object)
	}
	if failed {
		return ""
	}
	return result
}

func fieldStringArgumentOrder(call *ast.CallExpr, method string) ([2]int, bool) {
	signature, known := builtin.StringMethod(method)
	if !known {
		return [2]int{0, 1}, true
	}
	for _, argument := range call.Args {
		if argument == nil {
			return [2]int{}, false
		}
	}
	positions, issue := signature.Bind(call.Args)
	return positions, issue.Kind == ""
}

func compileFieldUnary(expr *ast.UnaryExpr, itVar string) string {
	value := compileFieldExpr(expr.Value, itVar)
	if value != "" && (expr.Op == "!" || expr.Op == "-" || expr.Op == "+") {
		return compileUnaryOperation(expr, "("+value+")")
	}
	return ""
}

func compileFieldBinary(expr *ast.BinaryExpr, itVar string) string {
	switch expr.Op {
	case "+", "-", "*", "/", "%", "==", "!=", "<", "<=", ">", ">=", "&&", "||":
		left := compileFieldExpr(expr.Left, itVar)
		right := compileFieldExpr(expr.Right, itVar)
		if left == "" || right == "" {
			return ""
		}
		left = groupBinaryOperand(expr.Left, left)
		right = groupBinaryOperand(expr.Right, right)
		if expr.Left.GetTypeTag() == "DateTime" && isDurationExpr(expr.Right) && (expr.Op == "+" || expr.Op == "-") {
			return compileDateOffset(left, right, expr.Op)
		}
		if expression, ok := compileFloatArithmetic(expr, left, right); ok {
			return expression
		}
		return left + " " + expr.Op + " " + right
	default:
		return ""
	}
}

type computedAggregate struct {
	field     *ast.FieldDecl
	directive string
	targetCol string
	fieldID   int
}

type computedAggregateGroup struct {
	relation Relation
	target   *ast.ModelDecl
	fields   []computedAggregate
}

func modelHasComputedAggregates(model *ast.ModelDecl) bool {
	if model == nil {
		return false
	}
	for _, field := range model.Fields {
		if field.Computed == nil {
			continue
		}
		for _, directive := range field.Computed.Directives {
			switch directive.Name {
			case "count", "sum", "avg", "min", "max":
				return true
			}
		}
	}
	return false
}

func writeComputedResolve(b *strings.Builder, model *ast.ModelDecl, itemsExpr, indent string) {
	if !modelHasComputedAggregates(model) {
		return
	}
	fmt.Fprintf(b, "%sif err := resolve%sComputed(ctx, app, %s, req.FieldMask); err != nil { return err }\n",
		indent, model.Name, itemsExpr)
}

func generateComputedResolvers(b *strings.Builder, models []*ast.ModelDecl, modelMap map[string]*ast.ModelDecl, enums map[string]bool) {
	defaultGenerator().generateComputedResolvers(b, models, modelMap, enums)
}

func (g *GeneratorContext) generateComputedResolvers(b *strings.Builder, models []*ast.ModelDecl, modelMap map[string]*ast.ModelDecl, enums map[string]bool) {
	for _, model := range models {
		groups := g.collectComputedAggregateGroups(model, modelMap, enums)
		if len(groups) == 0 {
			continue
		}
		g.addComputedBindingSymbol(model.Name)
		generateComputedResolver(b, model, groups)
		generateComputedFieldResolver(b, model, groups)
		for _, group := range groups {
			g.generateComputedGroupResolver(b, model, group)
		}
	}
}

func generateComputedFieldResolver(b *strings.Builder, model *ast.ModelDecl, groups []computedAggregateGroup) {
	fmt.Fprintf(b, "func resolve%sComputedFields(ctx context.Context, app *App, items []*%s, fields []*selection.Field) error {\n", model.Name, model.Name)
	b.WriteString("\tif len(items) == 0 { return nil }\n")
	fmt.Fprintf(b, "\tif len(fields) == 0 { return resolve%sComputed(ctx, app, items, nil) }\n", model.Name)
	for _, group := range groups {
		fmt.Fprintf(b, "\tvar wanted%s [%d]bool\n", str.Capitalize(group.relation.FieldName), len(group.fields))
	}
	b.WriteString("\tfor _, field := range fields {\n\t\tswitch field.Name {\n")
	for _, group := range groups {
		for index, aggregate := range group.fields {
			fmt.Fprintf(b, "\t\tcase %q: wanted%s[%d] = true\n", aggregate.field.Name, str.Capitalize(group.relation.FieldName), index)
		}
	}
	b.WriteString("\t\t}\n\t}\n")
	for _, group := range groups {
		writeComputedGroupCall(b, model, group)
	}
	b.WriteString("\treturn nil\n}\n\n")
}

func collectComputedAggregateGroups(model *ast.ModelDecl, modelMap map[string]*ast.ModelDecl, enums map[string]bool) []computedAggregateGroup {
	return defaultGenerator().collectComputedAggregateGroups(model, modelMap, enums)
}

func (g *GeneratorContext) collectComputedAggregateGroups(model *ast.ModelDecl, modelMap map[string]*ast.ModelDecl, enums map[string]bool) []computedAggregateGroup {
	relations := make(map[string]Relation)
	for _, relation := range g.analyzeRelations(model, enums) {
		if relation.IsList {
			relations[relation.FieldName] = relation
		}
	}
	var groups []computedAggregateGroup
	groupIndexes := make(map[string]int)
	for _, field := range model.Fields {
		aggregate, relationName, ok := g.parseComputedAggregate(model.Name, field)
		relation, exists := relations[relationName]
		if !ok || !exists || modelMap[relation.TargetName] == nil {
			continue
		}
		index, exists := groupIndexes[relationName]
		if !exists {
			index = len(groups)
			groupIndexes[relationName] = index
			groups = append(groups, computedAggregateGroup{relation: relation, target: modelMap[relation.TargetName]})
		}
		groups[index].fields = append(groups[index].fields, aggregate)
	}
	return groups
}

func parseComputedAggregate(modelName string, field *ast.FieldDecl) (computedAggregate, string, bool) {
	return defaultGenerator().parseComputedAggregate(modelName, field)
}

func (g *GeneratorContext) parseComputedAggregate(modelName string, field *ast.FieldDecl) (computedAggregate, string, bool) {
	if field.Computed == nil || field.Type == nil {
		return computedAggregate{}, "", false
	}
	fieldID := g.modelFieldID(modelName, field.Name)
	if fieldID == 0 {
		return computedAggregate{}, "", false
	}
	for _, directive := range field.Computed.Directives {
		if len(directive.Args) != 1 {
			continue
		}
		relation, target, ok := computedAggregateTarget(directive.Name, directive.Args[0].Value)
		if ok {
			return computedAggregate{field: field, directive: directive.Name, targetCol: target, fieldID: fieldID}, relation, true
		}
	}
	return computedAggregate{}, "", false
}

func computedAggregateTarget(name string, expr ast.Expr) (relation, target string, ok bool) {
	if name == "count" {
		ident, valid := expr.(*ast.Ident)
		if !valid {
			return "", "", false
		}
		return ident.Name, "", true
	}
	if name != "sum" && name != "avg" && name != "min" && name != "max" {
		return "", "", false
	}
	member, valid := expr.(*ast.MemberExpr)
	if !valid {
		return "", "", false
	}
	ident, valid := member.Object.(*ast.Ident)
	if !valid {
		return "", "", false
	}
	return ident.Name, str.ToSnakeCase(member.Field), true
}

func generateComputedResolver(b *strings.Builder, model *ast.ModelDecl, groups []computedAggregateGroup) {
	fmt.Fprintf(b, "func resolve%sComputed(ctx context.Context, app *App, items []*%s, selectionMask []byte) error {\n", model.Name, model.Name)
	b.WriteString("\tif len(items) == 0 { return nil }\n")
	b.WriteString("\tfieldMask := codec.SelectionMaskFields(selectionMask)\n")
	for _, group := range groups {
		fmt.Fprintf(b, "\twanted%s := [%d]bool{", str.Capitalize(group.relation.FieldName), len(group.fields))
		for _, field := range group.fields {
			fmt.Fprintf(b, "codec.FieldMaskHas(fieldMask, %d), ", field.fieldID)
		}
		b.WriteString("}\n")
		writeComputedGroupCall(b, model, group)
	}
	b.WriteString("\treturn nil\n}\n\n")
}

func writeComputedGroupCall(b *strings.Builder, model *ast.ModelDecl, group computedAggregateGroup) {
	relation := str.Capitalize(group.relation.FieldName)
	wanted := "wanted" + relation
	b.WriteString("\tif ")
	writeComputedSelectionCondition(b, wanted, len(group.fields), " || ")
	fmt.Fprintf(b, " {\n\t\tif err := resolve%s%sComputed(ctx, app, items, %s); err != nil { return err }\n\t}\n", model.Name, relation, wanted)
}

func writeComputedSelectionCondition(b *strings.Builder, name string, count int, operator string) {
	for index := range count {
		if index > 0 {
			b.WriteString(operator)
		}
		fmt.Fprintf(b, "%s[%d]", name, index)
	}
}

func (g *GeneratorContext) generateComputedGroupResolver(b *strings.Builder, model *ast.ModelDecl, group computedAggregateGroup) {
	valueType := str.LowerFirst(model.Name) + str.Capitalize(group.relation.FieldName) + "ComputedValue"
	fmt.Fprintf(b, "type %s struct {\n", valueType)
	for _, aggregate := range group.fields {
		fmt.Fprintf(b, "\t%s %s\n", str.Capitalize(aggregate.field.Name), resolveGoType(aggregate.field.Type))
	}
	b.WriteString("}\n\n")
	fmt.Fprintf(b, "func resolve%s%sComputed(ctx context.Context, app *App, items []*%s, wanted [%d]bool) error {\n",
		model.Name, str.Capitalize(group.relation.FieldName), model.Name, len(group.fields))
	skip := "item == nil"
	if g.aggregateSnapshots[model.Name] {
		skip += " || item.luxoAggregateSnapshot"
	}
	generateComputedKeys(b, group.relation, skip)
	g.generateComputedQuery(b, group)
	generateComputedAssignments(b, group, valueType, skip)
	b.WriteString("\treturn nil\n")
	b.WriteString("}\n\n")
}

func generateComputedKeys(b *strings.Builder, relation Relation, skip string) {
	goKey := str.Capitalize(relation.LocalKey)
	fmt.Fprintf(b, "\tkeys := make([]%s, 0, len(items))\n", relation.KeyGoType)
	b.WriteString("\tfor _, item := range items {\n")
	fmt.Fprintf(b, "\t\tif %s { continue }\n", skip)
	fmt.Fprintf(b, "\t\tkeys = append(keys, item.%s)\n", goKey)
	b.WriteString("\t}\n")
	b.WriteString("\tif len(keys) == 0 { return nil }\n")
}

func (g *GeneratorContext) generateComputedQuery(b *strings.Builder, group computedAggregateGroup) {
	key := g.sqlColumn(group.relation.RemoteKey)
	prefix := "SELECT " + key
	suffix := g.computedQuerySuffix(group, key)
	columns := make([]string, len(group.fields)+2)
	columns[0], columns[len(columns)-1] = prefix, suffix
	for index, aggregate := range group.fields {
		columns[index+1] = ", " + g.computedAggregateSQLExpr(aggregate)
	}
	fmt.Fprintf(b, "\tquery := `%s`\n", strings.Join(columns, ""))
	if len(group.fields) > 1 {
		generatePartialComputedQuery(b, group, columns)
	}
	b.WriteString("\trows, err := pg.QueryRaw(ctx, app.DB, query, keys)\n")
	b.WriteString("\tif err != nil { return err }\n")
	b.WriteString("\tdefer rows.Close()\n")
}

func generatePartialComputedQuery(b *strings.Builder, group computedAggregateGroup, columns []string) {
	b.WriteString("\tif !(")
	writeComputedSelectionCondition(b, "wanted", len(group.fields), " && ")
	fmt.Fprintf(b, ") {\n\t\tcolumns := [...]string{%q, ", columns[0])
	// Keep fixed scan destinations while skipping unselected aggregate expressions.
	for _, aggregate := range group.fields {
		fmt.Fprintf(b, "%q, ", ", 0::"+computedAggregateSQLType(aggregate))
	}
	fmt.Fprintf(b, "%q}\n", columns[len(columns)-1])
	for index := range group.fields {
		fmt.Fprintf(b, "\t\tif wanted[%d] { columns[%d] = %q }\n", index, index+1, columns[index+1])
	}
	b.WriteString("\t\tquery = strings.Join(columns[:], \"\")\n\t}\n")
}

func (g *GeneratorContext) computedQuerySuffix(group computedAggregateGroup, key string) string {
	var b strings.Builder
	fmt.Fprintf(&b, ` FROM %s WHERE %s = ANY($1)`, g.sqlTable(group.target.Name), key)
	if isSoftDelete(group.target) {
		b.WriteString(` AND "deleted_at" IS NULL`)
	}
	b.WriteString(" GROUP BY ")
	b.WriteString(key)
	return b.String()
}

func computedAggregateSQLType(aggregate computedAggregate) string {
	switch aggregate.field.Type.Name {
	case "Float":
		return "double precision"
	case "Decimal":
		return "numeric"
	default:
		return "bigint"
	}
}

func (g *GeneratorContext) computedAggregateSQLExpr(aggregate computedAggregate) string {
	if aggregate.directive == "count" {
		return "COUNT(*)::bigint"
	}
	return fmt.Sprintf(`COALESCE(%s(%s), 0)::%s`, strings.ToUpper(aggregate.directive), g.sqlIdentifier(aggregate.targetCol), computedAggregateSQLType(aggregate))
}

func generateComputedAssignments(b *strings.Builder, group computedAggregateGroup, valueType, skip string) {
	fmt.Fprintf(b, "\tvalues := make(map[%s]%s, len(items))\n", group.relation.KeyGoType, valueType)
	b.WriteString("\tfor rows.Next() {\n")
	fmt.Fprintf(b, "\t\tvar key %s\n", group.relation.KeyGoType)
	fmt.Fprintf(b, "\t\tvar value %s\n", valueType)
	b.WriteString("\t\tif err := rows.Scan(&key")
	for _, aggregate := range group.fields {
		fmt.Fprintf(b, ", &value.%s", str.Capitalize(aggregate.field.Name))
	}
	b.WriteString("); err != nil { return err }\n")
	b.WriteString("\t\tvalues[key] = value\n")
	b.WriteString("\t}\n")
	b.WriteString("\tif err := rows.Err(); err != nil { return err }\n")
	// The last related row may have been deleted since a business read.
	// A missing group resets the requested aggregates, including on a reused item.
	fmt.Fprintf(b, "\tfor _, item := range items {\n\t\tif %s { continue }\n\t\tvalue := values[item.%s]\n", skip, str.Capitalize(group.relation.LocalKey))
	for index, aggregate := range group.fields {
		fmt.Fprintf(b, "\t\tif wanted[%d] { item.%s = value.%s }\n",
			index, str.Capitalize(aggregate.field.Name), str.Capitalize(aggregate.field.Name))
	}
	b.WriteString("\t}\n")
}

// scanBodyForBuiltins walks AST to find crypto.*, now(), duration property usage.
func scanBodyForBuiltins(block *ast.Block, f *handlerFeatures, currentModule ...string) {
	defaultGenerator().scanBodyForBuiltins(block, f, currentModule...)
}

func (g *GeneratorContext) scanBodyForBuiltins(block *ast.Block, f *handlerFeatures, currentModule ...string) {
	if block == nil {
		return
	}
	// Scan expressions
	ast.WalkExprs(block, func(e ast.Expr) {
		switch v := e.(type) {
		case *ast.MemberExpr:
			f.hasLog = f.hasLog || builtin.IsDebugProperty(v)
			if ident, ok := v.Object.(*ast.Ident); ok && ident.Name == "crypto" {
				f.hasCrypto = true
			}
			switch v.Field {
			case "days", "hours", "minutes", "seconds", "milliseconds":
				f.hasTimeFunc = true
			}
		case *ast.CallExpr:
			if ident, ok := v.Func.(*ast.Ident); ok && ident.Name == "now" {
				f.hasTimeFunc = true
			}
		}
	})
	// Scan statements for emit (recursive into nested blocks)
	curMod := ""
	if len(currentModule) > 0 {
		curMod = currentModule[0]
	}
	g.scanStmtsForEmit(block.Stmts, f, curMod)
}

// scanStmtsForEmit recursively walks statements to find EmitStmt in nested blocks.
func scanStmtsForEmit(stmts []ast.Stmt, f *handlerFeatures, curMod string) {
	defaultGenerator().scanStmtsForEmit(stmts, f, curMod)
}

func (g *GeneratorContext) scanStmtsForEmit(stmts []ast.Stmt, f *handlerFeatures, curMod string) {
	for _, stmt := range stmts {
		switch s := stmt.(type) {
		case *ast.EmitStmt:
			f.hasEmit = true
			if g.events != nil {
				evModule := g.events.EventModule[s.EventName]
				if evModule != "" && evModule != curMod {
					if f.crossEventImports == nil {
						f.crossEventImports = make(map[string]string)
					}
					f.crossEventImports[evModule] = evModule + "_luxo"
				}
			}
		case *ast.IfStmt:
			if s.Then != nil {
				g.scanStmtsForEmit(s.Then.Stmts, f, curMod)
			}
		case *ast.ForStmt:
			if s.Body != nil {
				g.scanStmtsForEmit(s.Body.Stmts, f, curMod)
			}
		case *ast.ExprStmt:
			// Transaction/Async/Await expressions contain nested blocks
			switch expr := s.Expr.(type) {
			case *ast.TransactionExpr:
				if expr.Body != nil {
					g.scanStmtsForEmit(expr.Body.Stmts, f, curMod)
				}
			case *ast.AsyncExpr:
				if expr.Body != nil {
					g.scanStmtsForEmit(expr.Body.Stmts, f, curMod)
				}
			case *ast.AwaitExpr:
				if expr.Body != nil {
					g.scanStmtsForEmit(expr.Body.Stmts, f, curMod)
				}
			}
		}
	}
}

func modelFieldByName(model *ast.ModelDecl, name string) *ast.FieldDecl {
	if model == nil {
		return nil
	}
	for _, field := range model.Fields {
		if field.Name == name {
			return field
		}
	}
	return nil
}

func (g *GeneratorContext) generateRequiredSQLField(b *strings.Builder, column string) {
	b.WriteString("\t\tif fields != nil {\n")
	b.WriteString("\t\t\thasRequiredField := false\n")
	fmt.Fprintf(b, "\t\t\tfor _, field := range fields { if field == %q { hasRequiredField = true; break } }\n", column)
	fmt.Fprintf(b, "\t\t\tif !hasRequiredField { fields = append(fields, %q) }\n", column)
	b.WriteString("\t\t}\n")
}

func (g *GeneratorContext) generateSoftDeleteCondition(b *strings.Builder, soft bool, indent string) {
	if soft {
		fmt.Fprintf(b, "%sconds = append(conds, lux.NewTimeField(%q).IsNull())\n", indent, g.sqlColumn("deletedAt"))
	}
}
