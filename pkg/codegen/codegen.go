package codegen

import (
	"fmt"
	"go/format"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
)

// GenerateResult holds all generated Go source files.
type GenerateResult struct {
	Files      map[string][]byte // filename → Go source
	rpcMethods map[string]compiledRPCMethod
}

// DBDriver represents the database backend for codegen.
type DBDriver string

const (
	DriverPG     DBDriver = "pg"
	DriverMySQL  DBDriver = "mysql"
	DriverSQLite DBDriver = "sqlite"
	DriverMongo  DBDriver = "mongo"
)

// DriverImport returns the Go import path for the database driver package.
func (d DBDriver) DriverImport() string {
	switch d {
	case DriverMySQL:
		return "github.com/light-speak/luxo/pkg/lux/mysql"
	case DriverSQLite:
		return "github.com/light-speak/luxo/pkg/lux/sqlite"
	case DriverMongo:
		return "github.com/light-speak/luxo/pkg/lux/mongo"
	default:
		return "github.com/light-speak/luxo/pkg/lux/pg"
	}
}

// DriverPkg returns the short package name for the driver.
func (d DBDriver) DriverPkg() string {
	switch d {
	case DriverMySQL:
		return "mysql"
	case DriverSQLite:
		return "sqlite"
	case DriverMongo:
		return "mongo"
	default:
		return "pg"
	}
}

// Generate produces Go source files from semantic analysis result.
// EventContext holds cross-module event information for codegen.
// Built once from all modules, passed to each module's Generate call.
type EventContext struct {
	// EventModule maps event name → defining module name
	EventModule map[string]string
	// Events stores declarations needed when another module binds a stream.
	Events map[string]*ast.EventDecl
	// ModelModule maps model name → owning module name for cross-module RPC routing.
	ModelModule map[string]string
	// TypeModule and EnumModule track non-model wire type ownership.
	TypeModule map[string]string
	EnumModule map[string]string
	// Enums supplies canonical definitions independently of business packages.
	Enums map[string]*ast.EnumDecl
	// SharedEnumPackage is the explicit project-level canonical package path.
	SharedEnumPackage string
	// ModelIDType maps model name → Luxo type name of its id field.
	ModelIDType map[string]string
	// ModelIDField maps model name → schema-declared primary-key field name.
	ModelIDField map[string]string
	// ModelFields records fields declared by each model's owning module. Extend
	// projections reuse these fields; only absent names are federation additions.
	ModelFields map[string]map[string]bool
	// remoteLoadCalls maps the owning module to named load patterns used by
	// another module. The owner uses these to generate internal RPC endpoints.
	remoteLoadCalls map[string][]loadCallInfo
	// Presence requests a cross-module primary-key endpoint. Most models need no field rules.
	remoteModels map[string]projectionFields
	// Embedded model projections and private types exposed to the combined entry.
	embeddedModels map[string]embeddedProjection
	// ModulePath is the Go module import path prefix (e.g., "github.com/luxo-studio/service")
	ModulePath string
}

// BuildEventContext scans all files to build the event → module mapping.
func BuildEventContext(allFiles []*ast.File, modulePath string) *EventContext {
	return buildEventContext(allFiles, modulePath, countProjectDeclarations(allFiles), true)
}

func buildEventContext(allFiles []*ast.File, modulePath string, counts projectDeclarationCounts, fullModelIndex bool) *EventContext {
	ctx := &EventContext{
		EventModule: contextIndex[string](counts.events, fullModelIndex),
		Events:      contextIndex[*ast.EventDecl](counts.events, fullModelIndex),
		ModelModule: contextIndex[string](counts.models, fullModelIndex),
		TypeModule:  contextIndex[string](counts.types+counts.sealed, fullModelIndex),
		EnumModule:  contextIndex[string](counts.enums, fullModelIndex),
		Enums:       contextIndex[*ast.EnumDecl](counts.enums, fullModelIndex),
		ModulePath:  modulePath,
	}
	if fullModelIndex {
		ctx.ModelIDType = make(map[string]string, counts.models)
		ctx.ModelIDField = make(map[string]string, counts.models)
		ctx.ModelFields = make(map[string]map[string]bool, counts.models)
	}
	for _, file := range allFiles {
		modName := moduleNameFromFile(file.Name)
		for _, model := range file.Models {
			ctx.ModelModule[model.Name] = modName
			ctx.indexModelKey(model, fullModelIndex)
			if fullModelIndex {
				ctx.ModelFields[model.Name] = declaredModelFields(model)
			}
		}
		for _, ev := range file.Events {
			ctx.EventModule[ev.Name] = modName
			ctx.Events[ev.Name] = ev
		}
		for _, declaration := range file.Types {
			ctx.TypeModule[declaration.Name] = modName
		}
		for _, declaration := range file.Sealeds {
			ctx.TypeModule[declaration.Name] = modName
		}
		for _, enum := range file.Enums {
			ctx.EnumModule[enum.Name] = modName
			ctx.Enums[enum.Name] = enum
		}
	}
	for _, file := range allFiles {
		sourceModule := moduleNameFromFile(file.Name)
		for _, ext := range file.Extends {
			if owner := ctx.ModelModule[ext.Name]; owner != "" && owner != sourceModule {
				ctx.markRemotePrimaryKey(ext.Name)
			}
		}
	}
	if !fullModelIndex && len(ctx.remoteModels) > 0 {
		ctx.ModelFields = make(map[string]map[string]bool, len(ctx.remoteModels))
		for _, file := range allFiles {
			for _, model := range file.Models {
				if ctx.hasRemotePrimaryKey(model.Name) {
					ctx.ModelFields[model.Name] = declaredModelFields(model)
				}
			}
		}
	}
	ctx.recordEmbeddedLoadOwners(allFiles)
	ctx.recordProjectedFieldPolicies(allFiles)
	ctx.recordEmbeddedTypeExports(allFiles)
	seenLoads := make(map[string]bool)
	for _, call := range collectLoadCalls(&semantic.Result{Files: allFiles}) {
		owner := ctx.ModelModule[call.modelName]
		if owner == "" || owner == call.sourceModule {
			continue
		}
		if len(call.argNames) == 0 {
			ctx.markRemotePrimaryKey(call.modelName)
			continue
		}
		key := loadServiceName(call)
		if seenLoads[key] {
			continue
		}
		seenLoads[key] = true
		if ctx.remoteLoadCalls == nil {
			ctx.remoteLoadCalls = make(map[string][]loadCallInfo)
		}
		ctx.remoteLoadCalls[owner] = append(ctx.remoteLoadCalls[owner], call)
	}
	ctx.recordEmbeddedPrivateFields(allFiles)
	return ctx
}

func (ctx *EventContext) recordEmbeddedLoadOwners(files []*ast.File) {
	for _, file := range files {
		module := moduleNameFromFile(file.Name)
		for _, extension := range file.Extends {
			if ctx.ModelModule[extension.Name] == module || !ctx.embedsModelRelations(extension) {
				continue
			}
			if ctx.embeddedModels == nil {
				ctx.embeddedModels = make(map[string]embeddedProjection)
			}
			ctx.embeddedModels[extension.Name] = embeddedProjection{}
		}
	}
}

func (ctx *EventContext) embedsModelRelations(extension *ast.ExtendDecl) bool {
	for _, field := range extension.Fields {
		if field.Type != nil && ctx.ModelModule[field.Type.Name] != "" && ctx.ModelFields[extension.Name][field.Name] {
			return true
		}
	}
	return false
}

func contextIndex[V any](count int, keepEmpty bool) map[string]V {
	if count == 0 && !keepEmpty {
		return nil
	}
	return make(map[string]V, count)
}

func (ctx *EventContext) markRemotePrimaryKey(model string) {
	if ctx.remoteModels == nil {
		ctx.remoteModels = make(map[string]projectionFields)
	}
	if !ctx.hasRemotePrimaryKey(model) {
		ctx.remoteModels[model] = nil
	}
}

func (ctx *EventContext) hasRemotePrimaryKey(model string) bool {
	_, ok := ctx.remoteModels[model]
	return ok
}

func (ctx *EventContext) indexModelKey(model *ast.ModelDecl, fullModelIndex bool) {
	name, typ := "id", "Int"
	if field := primaryKeyField(model); field != nil {
		name, typ = field.Name, field.Type.Name
	}
	if fullModelIndex || name != "id" {
		if ctx.ModelIDField == nil {
			ctx.ModelIDField = make(map[string]string)
		}
		ctx.ModelIDField[model.Name] = name
	}
	if fullModelIndex || typ != "Int" {
		if ctx.ModelIDType == nil {
			ctx.ModelIDType = make(map[string]string)
		}
		ctx.ModelIDType[model.Name] = typ
	}
}

func declaredModelFields(model *ast.ModelDecl) map[string]bool {
	fields := make(map[string]bool, len(model.Fields))
	for _, field := range model.Fields {
		fields[field.Name] = true
	}
	return fields
}

func modelIDTypeName(model *ast.ModelDecl) string {
	if field := primaryKeyField(model); field != nil {
		return field.Type.Name
	}
	return "Int"
}

// Generate emits a complete compilation using caller-supplied stable wire IDs.
// Missing identifiers are errors; this entry point never invents temporary IDs.
func Generate(result *semantic.Result, packageName string, config GeneratorConfig, softModels ...map[string]bool) (*GenerateResult, error) {
	generator, err := NewGenerator(config)
	if err != nil {
		return nil, err
	}
	var soft map[string]bool
	if len(softModels) > 0 {
		soft = softModels[0]
	}
	return generator.Generate(result, packageName, soft)
}

func (g *GeneratorContext) Generate(result *semantic.Result, packageName string, softModels map[string]bool) (generated *GenerateResult, err error) {
	defer recoverCompilerFailure(&generated, &err)
	if err := validateSemanticResult(result); err != nil {
		return nil, err
	}
	// Compilation plans belong to this call, never to the reusable configuration.
	compilation := *g
	g = &compilation
	g, result, err = g.prepareValueCompilation(result)
	if err != nil {
		return nil, err
	}
	copy := *result
	copy.Files = mergeModuleExtensions(inferred.ExpandedFiles(result.Files))
	result = g.withEnumDependencies(&copy)
	if err := g.preparePaginationPlans(result); err != nil {
		return nil, err
	}
	if err := validateRequestContracts(result); err != nil {
		return nil, err
	}
	enums := g.allEnums(collectEnums(result))
	// Use the same inferred catalog for contract validation and handler emission.
	models, inferredAPIs := collectInferredAPIs(result)
	if err := validateExecutableInferredQueries(result, inferredAPIs, models); err != nil {
		return nil, err
	}
	if err := validateGeneratedCRUDContracts(result.Files, models, enums); err != nil {
		return nil, err
	}
	g = g.withWireDeclarations(result)
	registration := g.planSchemaRegistration(result, enums, models)
	if err := g.validateAPIIDs(registration.apis); err != nil {
		return nil, err
	}
	if err := g.validateFieldIdentifiers(result, enums); err != nil {
		return nil, err
	}
	generated, err = g.generateSources(result, packageName, enums, softModels, models, inferredAPIs, registration)
	if err != nil {
		return nil, err
	}
	if err := prepareGeneratedSources(generated.Files, g.needsUnicodeGoExports(result), true); err != nil {
		return nil, err
	}
	return generated, nil
}

func validateSemanticResult(result *semantic.Result) error {
	if result == nil {
		return fmt.Errorf("code generation requires a semantic result")
	}
	if len(result.Errors) > 0 {
		return fmt.Errorf("code generation requires successful semantic analysis: %s", result.Errors[0].Message)
	}
	return nil
}

// generateSources emits raw sources after contract validation. The public entry
// point checks and formats the complete output before returning it.
func (g *GeneratorContext) generateSources(result *semantic.Result, packageName string, enums map[string]bool, softModels map[string]bool, models map[string]*ast.ModelDecl, inferredAPIs []*ast.ApiDecl, registration schemaRegistration) (*GenerateResult, error) {
	if err := g.prepareInstanceSaves(result, enums); err != nil {
		return nil, err
	}
	g.functionNames = g.planFunctionBindings(result, enums)
	g.asyncSnapshots = nil
	g.emissionOwner = g
	g.prepareBindingSymbols(result, enums, softModels)
	if err := g.prepareSealeds(result); err != nil {
		return nil, err
	}
	globals, err := g.generateGlobalValues(result, packageName, enums)
	if err != nil {
		return nil, err
	}
	gr := &GenerateResult{Files: make(map[string][]byte)}
	if aliases := g.generateValueAliases(result, packageName); aliases != nil {
		gr.Files["value_alias.gen.go"] = aliases
	}
	if values := g.generateCompiledEventValues(result, packageName, enums); values != nil {
		gr.Files["value_event.gen.go"] = values
	}
	if globals != nil {
		gr.Files["global.gen.go"] = globals
	}
	if sealedSource := g.generateSealedFile(result, packageName, enums); sealedSource != nil {
		gr.Files["sealed.gen.go"] = sealedSource
	}

	if dbSrc := g.generateDBFile(result, packageName, enums); dbSrc != nil {
		gr.Files["db.gen.go"] = dbSrc
	}
	embeddedSuffix := g.embeddedBindingSuffix(result, enums)
	loaders := g.emitDataLoaders(result, packageName, enums, softModels, embeddedSuffix)
	if loaders.source != nil {
		gr.Files["dataloader.gen.go"] = loaders.source
	}
	// Keep declarations and the registrations emitted below in one table
	// local to this compilation. A schema entry alone is not a handler.
	schemaSrc := g.emitSchemaFile(result, packageName, enums, registration, gr)
	g.registrations = gr.rpcMethods
	handlerSrc, err := g.generateHandlers(result, packageName, enums, registration.apis, models, inferredAPIs)
	if err != nil {
		return nil, err
	}
	if handlerSrc != nil {
		gr.Files["handler.gen.go"] = handlerSrc
	}
	// Only allocate the remaining output files once the handlers compile.
	// Schema declarations above are needed earlier, but their mutable copy isn't.
	gr.Files["model.gen.go"] = g.generateModelFile(result, packageName, enums)
	if schemaSrc != "" {
		gr.Files["schema.gen.go"] = joinGeneratedSource(schemaSrc)
	}
	if appSrc := generateAppFile(result, packageName, loaders, g.databaseDriver()); appSrc != nil {
		gr.Files["app.gen.go"] = appSrc
	}
	if nativeSrc := GenerateNativeFile(result, packageName); nativeSrc != nil {
		gr.Files["native.gen.go"] = nativeSrc
	}

	// event.gen.go — typed event structs + emit functions + listener registration
	if eventSrc := g.generateEventFile(result, packageName); eventSrc != nil {
		gr.Files["event.gen.go"] = eventSrc
	}
	if streamSrc := g.generateStreamFile(result, packageName); streamSrc != nil {
		gr.Files["stream.gen.go"] = streamSrc
	}

	// error.gen.go — typed error constructors
	if errorSrc := g.generateErrorFile(result, packageName); errorSrc != nil {
		gr.Files["error.gen.go"] = errorSrc
	}

	// writejson.gen.go — per-model WriteLuxo + ReadLuxo + WriteColumnar for binary serialization
	if wjSrc := g.generateWriteJSONFileWithBindings(result, packageName, enums, embeddedSuffix); wjSrc != nil {
		gr.Files["writejson.gen.go"] = wjSrc
	}

	if asyncSrc := g.generateAsyncSnapshots(packageName); asyncSrc != nil {
		gr.Files["async.gen.go"] = asyncSrc
	}
	if debugSrc := g.generateDebugFile(packageName); debugSrc != nil {
		gr.Files["debug.gen.go"] = debugSrc
	}
	if saved := g.generateInstanceSaveFile(result, packageName); saved != nil {
		gr.Files["save.gen.go"] = saved
	}

	if batch := g.generateCreateManyFile(packageName, enums); batch != nil {
		gr.Files["create_many.gen.go"] = batch
	}

	return gr, nil
}

func (g *GeneratorContext) allEnums(local map[string]bool) map[string]bool {
	if g.events == nil || len(g.events.EnumModule) == 0 {
		return local
	}
	result := make(map[string]bool, len(local)+len(g.events.EnumModule))
	for name := range local {
		result[name] = true
	}
	for name := range g.events.EnumModule {
		result[name] = true
	}
	return result
}

// formatGeneratedChecked formats at the public boundary and rejects invalid Go.
func formatGeneratedChecked(src []byte) ([]byte, error) {
	formatted, err := format.Source(src)
	if err != nil {
		return nil, err
	}
	return formatted, nil
}

// generateModelFile produces the model.gen.go file containing enums and structs.
func generateModelFile(result *semantic.Result, packageName string, enums map[string]bool) []byte {
	return defaultGenerator().generateModelFile(result, packageName, enums)
}

func (g *GeneratorContext) generateModelFile(result *semantic.Result, packageName string, enums map[string]bool) []byte {
	result = g.withoutValueAliases(result)
	var b strings.Builder
	var size int64
	for _, file := range result.Files {
		for _, model := range file.Models {
			size += 128 + 64*int64(len(model.Fields))
		}
		for _, typ := range file.Types {
			size += 64 + 48*int64(len(typ.Fields))
		}
	}
	b.Grow(initialSourceSize(size))
	writeHeader(&b, packageName, "model.gen.go")
	g.writeImports(&b, result.Files)
	bodyStart := b.Len()
	sharedSymbols := g.sharedEnumAliasSymbols(result.Files)

	// enums first (structs may reference them)
	for _, file := range result.Files {
		for _, e := range file.Enums {
			if g.usesSharedEnums() {
				generateEnumAlias(&b, e, sharedSymbols)
			} else {
				generateEnum(&b, e)
			}
			g.writeEmbeddedTypeExport(&b, e.Name)
			b.WriteByte('\n')
		}
	}

	modelNames := make(map[string]bool)
	for _, file := range result.Files {
		for _, m := range file.Models {
			modelNames[m.Name] = true
		}
	}

	// extend stubs — generate minimal structs for external types (deduplicated)
	extendDone := make(map[string]bool)
	for _, file := range result.Files {
		for _, ext := range file.Extends {
			if modelNames[ext.Name] || extendDone[ext.Name] {
				continue
			}
			extendDone[ext.Name] = true
			stub := g.extendStubModel(ext)
			g.writeExtendStub(&b, stub, enums)
			g.writeEmbeddedPrivateFieldMethods(&b, file.Name, stub, enums)
			g.writeEmbeddedTypeExport(&b, ext.Name)
			b.WriteByte('\n')
		}
	}

	packages := g.generateModelStructs(&b, result, enums)

	// type structs (non-DB plain data types like AuthPayload, ProjectOverview)
	for _, file := range result.Files {
		for _, t := range file.Types {
			g.generateTypeStruct(&b, t, enums)
			if g.valueTypes != nil && g.valueTypes.publicTypes[t.Name] != "" {
				fmt.Fprintf(&b, "type %s = %s\n", g.valueTypes.publicTypes[t.Name], t.Name)
			}
			b.WriteByte('\n')
		}
	}

	return modelFileSource(b.String(), bodyStart, packages)
}

func (g *GeneratorContext) generateModelStructs(b *strings.Builder, result *semantic.Result, enums map[string]bool) generatedImports {
	var authWriter *errorDataGenerator
	for _, file := range result.Files {
		for _, model := range file.Models {
			if authWriter == nil && hasDirective(model.Directives, "withAuth") {
				authWriter = newErrorDataGenerator(result, g)
				authWriter.objectPrefix = "Auth"
			}
			g.generateModel(b, model, enums, authWriter)
			g.writeEmbeddedTypeExport(b, model.Name)
			g.writeEmbeddedPrivateFieldMethods(b, file.Name, model, enums)
			b.WriteByte('\n')
		}
	}
	if authWriter != nil {
		authWriter.writeObjects(b)
		return authWriter.imports
	}
	return 0
}

func modelFileSource(source string, bodyStart int, packages generatedImports) []byte {
	if !packages.has("lux") {
		return []byte(source)
	}
	const runtimeImport = "import \"github.com/light-speak/luxo/pkg/lux\"\n\n"
	return joinGeneratedSource(source[:bodyStart], runtimeImport, source[bodyStart:])
}

// Bound speculative reservations independently of the size of the input.
// Larger files grow on demand. The limit never truncates generated source.
func initialSourceSize(estimate int64) int {
	return int(min(estimate, 1<<20))
}

// Assemble the sections once. Leave a little space for gofmt to insert
// whitespace without reallocating a whole file for a few extra bytes.
func joinGeneratedSource(parts ...string) []byte {
	size := 0
	for _, part := range parts {
		size += len(part)
	}
	output := make([]byte, 0, size+initialSourceSize(int64(size/16)))
	for _, part := range parts {
		output = append(output, part...)
	}
	return output
}

func writeGoString(b *strings.Builder, value string) {
	var scratch [128]byte
	b.Write(strconv.AppendQuote(scratch[:0], value))
}

func writeHeader(b *strings.Builder, packageName, sourceFile string) {
	const prefix, middle, end = "// Code generated by luxo. DO NOT EDIT.\n// Source: ", "\n\npackage ", "\n\n"
	b.Grow(len(prefix) + len(sourceFile) + len(middle) + len(packageName) + len(end))
	writeStringParts(b, prefix, sourceFile, middle, packageName, end)
}

// modelImportNeeds tracks which imports model.gen.go requires.
type modelImportNeeds struct {
	codec   bool
	time    bool
	json    bool
	uuid    bool
	decimal bool
	hash    bool
	auth    bool
}

// scanModelFieldImports checks a single field for import needs in model.gen.go.
func scanModelFieldImports(f *ast.FieldDecl, needs *modelImportNeeds) {
	if f.Type == nil {
		return
	}
	switch f.Type.Name {
	case "DateTime", "Duration":
		needs.time = true
	case "UUID":
		needs.uuid = true
	case "Decimal":
		needs.decimal = true
	case "JSON":
		needs.json = true
	}
}

// writeImports writes import block for model.gen.go.
func writeImports(b *strings.Builder, files []*ast.File) {
	defaultGenerator().writeImports(b, files)
}

func (g *GeneratorContext) writeImports(b *strings.Builder, files []*ast.File) {
	needs := g.modelImports(files)
	writeModelImports(b, needs)
	if g.usesSharedEnums() {
		for _, file := range files {
			if len(file.Enums) > 0 {
				fmt.Fprintf(b, "import luxotypes %q\n\n", g.events.SharedEnumPackage)
				break
			}
		}
	}
}

func (g *GeneratorContext) modelImports(files []*ast.File) modelImportNeeds {
	var needs modelImportNeeds
	for _, file := range files {
		needs.codec = needs.codec || len(file.Enums) > 0 && !g.usesSharedEnums()
		for _, m := range file.Models {
			if isSoftDelete(m) && !hasDeletedAtField(m.Fields) {
				needs.time = true
			}
			for _, f := range m.Fields {
				scanModelFieldImports(f, &needs)
				if hasDirective(f.Directives, "hash") {
					needs.hash = true
				}
			}
			if hasDirective(m.Directives, "withAuth") {
				needs.auth = true
				needs.time = true
			}
		}
		// type declarations may also need imports (DateTime, UUID, Decimal)
		for _, t := range file.Types {
			for _, f := range t.Fields {
				scanModelFieldImports(f, &needs)
			}
		}
		for _, ext := range file.Extends {
			for _, f := range ext.Fields {
				scanModelFieldImports(f, &needs)
				if hasDirective(f.Directives, "hash") {
					needs.hash = true
				}
			}
			switch g.externalModelIDTypeName(ext.Name) {
			case "UUID":
				needs.uuid = true
			}
		}
	}
	return needs
}

func writeModelImports(b *strings.Builder, needs modelImportNeeds) {
	if !needs.time && !needs.json && !needs.uuid && !needs.decimal && !needs.hash && !needs.auth && !needs.codec {
		return
	}

	b.WriteString("import (\n")
	// stdlib group
	if needs.time {
		b.WriteString("\t\"time\"\n")
	}
	if needs.json {
		b.WriteString("\t\"encoding/json\"\n")
	}
	// third-party group
	if needs.codec {
		b.WriteString("\n\t\"github.com/light-speak/luxo/pkg/lux/codec\"\n")
	}
	if needs.uuid {
		b.WriteString("\n\t\"github.com/google/uuid\"\n")
	}
	if needs.decimal {
		b.WriteString("\t\"github.com/shopspring/decimal\"\n")
	}
	if needs.hash {
		b.WriteString("\n\tluxocrypto \"github.com/light-speak/luxo/pkg/lux/crypto\"\n")
	}
	if needs.auth {
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/auth\"\n")
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/errors\"\n")
	}
	b.WriteString(")\n\n")
}

// generateDBFile produces the db.gen.go file containing query builders.
// Type-only modules do not need an application instance.
func (g *GeneratorContext) generateDBFile(result *semantic.Result, packageName string, enums map[string]bool) []byte {
	var size int64
	for _, file := range result.Files {
		// An owned model also emits mutation builders. A projection only
		// needs a scanner, a read client and the query facade.
		size += 2048 * int64(len(file.Extends))
		for _, model := range file.Models {
			size += 4096 + 512*int64(len(model.Fields))
		}
	}
	if size == 0 {
		return nil
	}

	var b strings.Builder
	b.Grow(initialSourceSize(size))
	writeHeader(&b, packageName, "db.gen.go")
	preparation := g.generateSaveFunctions(result, enums)
	g.writeDBImports(&b, result.Files, enums, preparation)
	b.WriteString(preparation)

	// Collect model names to skip generating scanners for models that already exist
	modelNames := make(map[string]bool)
	for _, file := range result.Files {
		for _, m := range file.Models {
			modelNames[m.Name] = true
		}
	}

	g.generateExtendScanners(&b, result.Files, modelNames, enums)

	for _, file := range result.Files {
		for _, m := range file.Models {
			g.generateQueryBuilder(&b, m, enums)
			b.WriteByte('\n')
		}
	}

	return []byte(b.String())
}

// dbImportNeeds tracks which imports db.gen.go requires.
type dbImportNeeds struct {
	time           bool
	json           bool
	uuid           bool
	decimal        bool
	defaultReserve bool
}

// scanDBModelImports checks model-level directives for import needs.
func scanDBModelImports(m *ast.ModelDecl, needs *dbImportNeeds) {
	if isSoftDelete(m) {
		needs.time = true // SoftDelete uses time.Now()
	}
}

// scanDBFieldImports checks a single field for import needs in db.gen.go.
func scanDBFieldImports(f *ast.FieldDecl, needs *dbImportNeeds) {
	if f.Computed != nil || f.Type == nil {
		return
	}
	// Auto-fill needs
	if f.Type.Name == "DateTime" && (f.Name == "createdAt" || f.Name == "updatedAt") {
		needs.time = true
	}
	if hasDirective(f.Directives, "auto") && f.Type.Name == "UUID" {
		needs.uuid = true
	}
	// CreateInput struct field types
	if (hasDirective(f.Directives, "internal") || isAutoManaged(f)) && !hasDirective(f.Directives, "beforeSave") {
		return
	}
	switch f.Type.Name {
	case "DateTime", "Duration":
		needs.time = true
	case "UUID":
		needs.uuid = true
	case "Decimal":
		needs.decimal = true
	case "JSON":
		needs.json = true
	}
}

// appNeedsGeneration collects models and detects declarations requiring an App.
// Types and enums alone do not require runtime bindings.
func appNeedsGeneration(result *semantic.Result) (models []string, modelSet map[string]bool, needed bool) {
	modelSet = make(map[string]bool)
	for _, file := range result.Files {
		for _, m := range file.Models {
			models = append(models, m.Name)
			modelSet[m.Name] = true
		}
	}
	if len(models) > 0 {
		return models, modelSet, true
	}
	for _, file := range result.Files {
		if len(file.APIs)+len(file.Functions)+len(file.Events)+len(file.Listeners)+len(file.Extends)+len(file.Middlewares) > 0 {
			return models, modelSet, true
		}
	}
	return models, modelSet, false
}

func appNeedsEvents(result *semantic.Result) bool {
	for _, file := range result.Files {
		if len(file.Events) > 0 || len(file.Listeners) > 0 || fileEmitsEvents(file) {
			return true
		}
	}
	return false
}

// stmtsContainEmit recursively checks whether any EmitStmt exists in nested blocks.
func stmtsContainEmit(stmts []ast.Stmt) bool {
	for _, stmt := range stmts {
		switch s := stmt.(type) {
		case *ast.EmitStmt:
			return true
		case *ast.IfStmt:
			if s.Then != nil && stmtsContainEmit(s.Then.Stmts) {
				return true
			}
		case *ast.ForStmt:
			if s.Body != nil && stmtsContainEmit(s.Body.Stmts) {
				return true
			}
		case *ast.ExprStmt:
			switch expr := s.Expr.(type) {
			case *ast.TransactionExpr:
				if expr.Body != nil && stmtsContainEmit(expr.Body.Stmts) {
					return true
				}
			case *ast.AsyncExpr:
				if expr.Body != nil && stmtsContainEmit(expr.Body.Stmts) {
					return true
				}
			case *ast.AwaitExpr:
				if expr.Body != nil && stmtsContainEmit(expr.Body.Stmts) {
					return true
				}
			}
		}
	}
	return false
}

const (
	generatedAppTypeName      = "App"
	generatedAppNewName       = "New"
	generatedAppNewFromDBName = "NewFromDB"
)

func generateAppFile(result *semantic.Result, packageName string, loaders generatedLoaders, driver DBDriver) []byte {
	models, _, needed := appNeedsGeneration(result)
	if !needed {
		return nil
	}

	hasLoaders := loaders.source != nil

	hasEvents := appNeedsEvents(result)
	if len(models) == 0 && !hasLoaders && !appUsesDatabase(result) {
		return generateStatelessAppFile(packageName, hasEvents)
	}
	hasNativeAPIs := len(collectNativeAPIs(result)) > 0 || resultHasNativeStreams(result)

	var b strings.Builder
	writeHeader(&b, packageName, "app.gen.go")
	encrypted := filesUseFieldEncryption(result.Files)

	b.WriteString("import (\n")
	b.WriteString("\t\"context\"\n")
	b.WriteString("\t\"fmt\"\n")
	b.WriteString("\n\t\"github.com/light-speak/luxo/pkg/lux\"\n")
	if hasEvents {
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/event\"\n")
	}
	b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/queue\"\n")
	if encrypted {
		b.WriteString("\tluxocrypto \"github.com/light-speak/luxo/pkg/lux/crypto\"\n")
	}
	fmt.Fprintf(&b, "\tpg %q\n", driver.DriverImport())
	b.WriteString(")\n\n")

	// App struct
	b.WriteString("// App is the entry point for all database operations.\n")
	b.WriteString("type " + generatedAppTypeName + " struct {\n")
	b.WriteString("\tDB *pg.DB\n")
	if hasEvents {
		b.WriteString("\tEventBus event.Bus\n")
	}
	b.WriteString("\tQueue queue.Queue\n")
	if hasNativeAPIs {
		b.WriteString("\tResolver NativeResolver\n")
	}
	if resultHasNativeEvents(result) {
		b.WriteString("\tEventHandlers NativeEventHandlers\n")
	}
	for _, name := range models {
		fmt.Fprintf(&b, "\t%s *%sClient\n", name, name)
	}
	// Extend models are accessed via DataLoader only — no Client field.
	if hasLoaders {
		b.WriteString("\tloaders Loaders\n")
	}
	b.WriteString("}\n\n")

	// New function — uses lux.DBConfigFromEnv() for all DATABASE_* config
	b.WriteString("// New creates an App by reading DATABASE_* config from the environment.\n")
	b.WriteString("// Call env.Load(\".env\") before New() if using a .env file.\n")
	b.WriteString("func " + generatedAppNewName + "(ctx context.Context) (*App, error) {\n")
	if encrypted {
		b.WriteString("\tif err:=luxocrypto.CheckFieldEncryption();err!=nil { return nil,err }\n")
	}
	b.WriteString("\tcfg := lux.DBConfigFromEnv()\n")
	b.WriteString("\tdb, err := pg.NewDBWithConfig(ctx, cfg.ConnectionString(), cfg)\n")
	b.WriteString("\tif err != nil {\n")
	b.WriteString("\t\treturn nil, fmt.Errorf(\"luxo: connect to database: %w\", err)\n")
	b.WriteString("\t}\n")
	b.WriteString("\treturn NewFromDB(db), nil\n")
	b.WriteString("}\n\n")

	// NewFromDB function
	b.WriteString("// NewFromDB creates an App from an existing *pg.DB.\n")
	b.WriteString("func " + generatedAppNewFromDBName + "(db *pg.DB) *App {\n")
	b.WriteString("\treturn &App{\n")
	b.WriteString("\t\tDB: db,\n")
	for _, name := range models {
		fmt.Fprintf(&b, "\t\t%s: &%sClient{db: db},\n", name, name)
	}
	b.WriteString("\t}\n")
	b.WriteString("}\n\n")

	// Close function
	b.WriteString("// Close closes the database connection.\n")
	b.WriteString("func (a *App) Close() {\n")
	b.WriteString("\ta.DB.Close()\n")
	b.WriteString("}\n\n")

	writeAppTransaction(&b, models, loaders)
	if loaders.embeddedOwner {
		b.WriteString("// BindEmbeddedLoadDB binds the owning module to an embedded caller's database.\n")
		b.WriteString("func (a *App) BindEmbeddedLoadDB(db *pg.DB) (*App, error) {\n\tif a.DB == db { return a, nil }\n")
		writeAppLoaderBindingCheck(&b, "\t", "nil, ")
		writeAppDatabaseBinding(&b, models, "db", "\t")
		writeAppLoaderRebinding(&b, loaders, "\t", "nil, ")
		b.WriteString("\treturn &txApp, nil\n}\n\n")
	}

	return []byte(b.String())
}

func writeAppTransaction(b *strings.Builder, models []string, loaders generatedLoaders) {
	b.WriteString("// Tx binds generated model clients to a transaction and preserves injected dependencies.\n")
	b.WriteString("// If fn returns nil, the transaction commits; otherwise it rolls back.\n")
	b.WriteString("// External dependencies do not automatically participate in the database transaction.\n")
	b.WriteString("func (a *App) Tx(ctx context.Context, fn func(tx *App) error) error {\n")
	if loaders.source != nil {
		writeAppLoaderBindingCheck(b, "\t", "")
	}
	b.WriteString("\treturn a.DB.Tx(ctx, func(txDB *pg.DB) error {\n")
	writeAppDatabaseBinding(b, models, "txDB", "\t\t")
	if loaders.source != nil {
		writeAppLoaderRebinding(b, loaders, "\t\t", "")
	}
	b.WriteString("\t\treturn fn(&txApp)\n")
	b.WriteString("\t})\n")
	b.WriteString("}\n")
}

func writeAppDatabaseBinding(b *strings.Builder, models []string, database, indent string) {
	writeStringParts(b, indent, "txApp := *a\n", indent, "txApp.DB = ", database, "\n")
	for _, name := range models {
		writeStringParts(b, indent, "txApp.", name, " = &", name, "Client{db: ", database, "}\n")
	}
}

func writeAppLoaderBindingCheck(b *strings.Builder, indent, errorPrefix string) {
	writeStringParts(b, indent, "if a.loaders.transactionFactoryRequired() {\n", indent, "\treturn ", errorPrefix, "fmt.Errorf(\"luxo: custom DataLoader requires an explicit transaction factory\")\n", indent, "}\n")
}

func writeAppLoaderRebinding(b *strings.Builder, loaders generatedLoaders, indent, errorPrefix string) {
	writeStringParts(b, indent, "if a.loaders.rebind != nil {\n")
	if loaders.computed {
		writeStringParts(b, indent, "\ttxApp.SetLoaders(a.loaders.rebind(&txApp))\n")
	} else {
		writeStringParts(b, indent, "\ttxApp.loaders = a.loaders.rebind(&txApp)\n")
	}
	writeStringParts(b, indent, "\tif txApp.loaders.rebind == nil { txApp.loaders = txApp.loaders.WithTransactionFactory(a.loaders.rebind) }\n")
	writeStringParts(b, indent, "\tif txApp.loaders.transactionFactoryRequired() { return ", errorPrefix, "fmt.Errorf(\"luxo: transaction factory returned modified DataLoader bindings\") }\n")
	writeStringParts(b, indent, "}\n")
}

// writeDBImports writes import block for db.gen.go.
func writeDBImports(b *strings.Builder, files []*ast.File) {
	defaultGenerator().writeDBImports(b, files, nil)
}

func (g *GeneratorContext) writeDBImports(b *strings.Builder, files []*ast.File, enums map[string]bool, preparations ...string) {
	var needs dbImportNeeds
	var packages generatedImports
	needsEnum := false
	hasModels := false
	for _, file := range files {
		hasModels = hasModels || len(file.Models) > 0
		for _, m := range file.Models {
			scanDBModelImports(m, &needs)
			needs.defaultReserve = needs.defaultReserve || len(preparedCreateDefaults(m.Fields, m.Directives)) > 1
			for _, f := range m.Fields {
				scanDBFieldImports(f, &needs)
				needsEnum = needsEnum || storedEnumField(f, enums)
			}
		}
		for _, ext := range file.Extends {
			packages |= g.projectionFields(ext.Name).scannerImports(ext.Fields, enums)
		}
	}

	if len(preparations) > 0 {
		packages |= generatedPackages(preparations[0])
	}
	needs.time = needs.time || packages.has("time")
	needs.json = needs.json || packages.has("json")
	needs.uuid = needs.uuid || packages.has("uuid")
	needs.decimal = needs.decimal || packages.has("decimal")
	b.WriteString("import (\n")
	writeSaveFunctionImports(b, packages)
	if needs.defaultReserve {
		b.WriteString("\t\"math/bits\"\n")
		if !packages.has("slices") {
			b.WriteString("\t\"slices\"\n")
		}
	}

	if hasModels {
		b.WriteString("\t\"context\"\n")
	}
	if needs.json {
		b.WriteString("\t\"encoding/json\"\n")
	}
	if needs.time {
		b.WriteString("\t\"time\"\n")
	}
	if hasModels {
		b.WriteString("\n\t\"github.com/light-speak/luxo/pkg/lux\"\n")
	}
	fmt.Fprintf(b, "\tpg %q\n", g.databaseDriver().DriverImport())
	if needsEnum || packages.has("codec") {
		b.WriteString("\t\"github.com/light-speak/luxo/pkg/lux/codec\"\n")
	}
	if needs.uuid {
		b.WriteString("\n\t\"github.com/google/uuid\"\n")
	}
	if needs.decimal {
		b.WriteString("\t\"github.com/shopspring/decimal\"\n")
	}
	b.WriteString(")\n\n")
}

// generateExtendScanners generates scanners for extend models (Id + data fields only).
// Used by embedded mode DataLoader to scan DB rows for cross-module models.
func (g *GeneratorContext) generateExtendScanners(b *strings.Builder, files []*ast.File, modelNames, enums map[string]bool) {
	seen := make(map[string]bool)
	for _, file := range files {
		for _, ext := range file.Extends {
			if modelNames[ext.Name] || seen[ext.Name] {
				continue
			}
			seen[ext.Name] = true
			idFieldName := g.externalModelIDFieldName(ext.Name)
			fields := []*ast.FieldDecl{{Name: idFieldName, Type: &ast.TypeRef{Name: g.externalModelIDTypeName(ext.Name)}, Directives: []*ast.Directive{{Name: "id"}}}}
			for _, f := range ext.Fields {
				if f.Name == idFieldName || f.Computed != nil || f.Type == nil {
					continue
				}
				if isRelationType(f.Type.Name) && !enums[f.Type.Name] {
					continue
				}
				fields = append(fields, f)
			}
			g.generateScanner(b, &ast.ModelDecl{Name: ext.Name, Fields: fields}, enums)
			b.WriteByte('\n')
		}
	}
}

// isRelationType returns true for model/enum type names (not primitive types).
func isRelationType(name string) bool {
	if name == "" || name[0] < 'A' || name[0] > 'Z' {
		return false
	}
	switch name {
	case "Int", "Float", "String", "Boolean", "DateTime", "Duration", "UUID", "Decimal", "Bytes", "JSON":
		return false
	}
	return true
}
