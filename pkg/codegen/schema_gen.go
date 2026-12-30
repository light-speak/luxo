package codegen

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/rpc/contract"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/semantic"
)

// generateSchemaFile produces schema.gen.go containing RegisterSchema
// that registers model and API metadata with the Luvia schema registry.
// This enables schema-driven Binary↔JSON conversion at the Luvia layer.
type schemaAPIInfo struct {
	crud string

	name            string
	moduleName      string
	params          []*ast.ParamDecl
	optionalParams  map[string]bool
	returnType      *ast.TypeRef
	paginated       bool
	defaultPageSize int
	stream          bool
	internal        bool
	directives      []*ast.Directive
	description     string
	query           *schema.QueryCapabilities
}

const generatedSchemaRegisterName = "RegisterSchema"

func generateSchemaFile(result *semantic.Result, packageName string, enums map[string]bool) []byte {
	return defaultGenerator().generateSchemaFile(result, packageName, enums)
}

func (g *GeneratorContext) generateSchemaFile(result *semantic.Result, packageName string, enums map[string]bool) []byte {
	g = g.withWireDeclarations(result)
	plan := g.planSchemaRegistration(result, enums, g.schemaModels(result.Files))
	source := g.emitSchemaFile(result, packageName, enums, plan, nil)
	if source == "" {
		return nil
	}
	return joinGeneratedSource(source)
}

// One compilation validates and emits the same routes, including inferred
// parameters, overridden CRUD handlers and cross-module resolvers.
type schemaRegistration struct {
	apis   []schemaAPIInfo
	owners map[string]string
	fields map[string]map[string]bool
}

func (g *GeneratorContext) planSchemaRegistration(result *semantic.Result, enums map[string]bool, models map[string]*ast.ModelDecl) schemaRegistration {
	owners, fields := g.schemaModelOwnership(result)
	apis := g.schemaRoutes(result, enums, owners, fields, models)
	return schemaRegistration{apis: apis, owners: owners, fields: fields}
}

func (g *GeneratorContext) emitSchemaFile(result *semantic.Result, packageName string, enums map[string]bool, plan schemaRegistration, out *GenerateResult) string {
	var models []*ast.ModelDecl
	modelOwner, modelFields, apis := plan.owners, plan.fields, plan.apis
	for _, file := range result.Files {
		models = append(models, file.Models...)
	}

	// Collect extend stubs + build per-model extend field→module map
	// extendFieldModules[modelName][fieldName] = sourceModule
	extendFieldModules := make(map[string]map[string]string)
	modelNames := make(map[string]bool)
	for _, m := range models {
		modelNames[m.Name] = true
	}
	var stubs []*ast.ModelDecl
	stubByName := make(map[string]*ast.ModelDecl)
	for _, file := range result.Files {
		modName := moduleNameFromFile(file.Name)
		for _, ext := range file.Extends {
			// Record extend field → module mapping (only cross-module)
			owner := modelOwner[ext.Name]
			if modName != owner {
				if extendFieldModules[ext.Name] == nil {
					extendFieldModules[ext.Name] = make(map[string]string)
				}
				for _, f := range ext.Fields {
					if !modelFields[ext.Name][f.Name] {
						extendFieldModules[ext.Name][f.Name] = modName
					}
				}
			}
			stubs = appendSchemaStub(stubs, stubByName, modelNames, ext)
		}
	}

	declarationCount := 0
	for _, file := range result.Files {
		declarationCount += len(file.Types) + len(file.Enums) + len(file.Sealeds)
	}
	if len(models) == 0 && len(stubs) == 0 && len(apis) == 0 && declarationCount == 0 {
		return ""
	}

	var b strings.Builder
	// Allow room for the fixed registration prelude and the per-method IDs
	// and signatures before emitting variable-size descriptions and fields.
	b.Grow(initialSourceSize(384 + 320*int64(len(apis)) + 256*int64(len(models)+len(stubs)+declarationCount)))
	writeHeader(&b, packageName, "schema.gen.go")
	b.WriteString("import \"github.com/light-speak/luxo/pkg/lux/schema\"\n\n")

	b.WriteString("// RegisterSchema registers all model and API metadata with the schema registry.\n")
	b.WriteString("// Used by Luvia for schema-driven Binary↔JSON conversion.\n")
	b.WriteString("func " + generatedSchemaRegisterName + "(s *schema.Schema) error {\n")

	// Register models
	allModels := append(models, stubs...)
	for i, m := range allModels {
		extension := i >= len(models)
		if extension {
			m.Fields = g.schemaExtensionFields(m)
		}
		g.writeModelRegistration(&b, m, modelOwner[m.Name], enums, extendFieldModules[m.Name], modelOwner, extension)
	}

	// Register APIs
	var types rpcTypes
	if len(apis) > 0 {
		types = g.rpcTypes(result, allModels, enums)
		if out != nil {
			out.rpcMethods = make(map[string]compiledRPCMethod, len(apis))
		}
	}
	var method rpcShape
	for _, api := range apis {
		signature := method.signature(g, api, types)
		if out != nil {
			route := schema.API{Name: api.name, Internal: api.internal, Stream: api.stream}
			if api.stream {
				route.Directives = schemaDirectiveNames(api.directives)
			}
			out.rpcMethods[api.name] = compiledRPCMethod{id: g.apiID(api.name), name: api.name, module: api.moduleName, signature: signature, forwarded: contract.Forwarded(&route)}
		}
		g.writeAPIRegistrationSchema(&b, api, enums, signature)
	}
	writeExecutionCacheRegistration(&b, result)

	// Register type declarations (non-DB types like AuthPayload)
	for _, file := range result.Files {
		moduleName := moduleNameFromFile(file.Name)
		for _, t := range file.Types {
			g.writeTypeRegistration(&b, t, moduleName, enums)
		}
		for _, enumDecl := range file.Enums {
			writeEnumRegistration(&b, enumDecl, moduleName)
		}
		for _, declaration := range file.Sealeds {
			g.writeSealedRegistration(&b, declaration, moduleName, enums)
		}
	}
	b.WriteString("\ts.InferTypeUsage()\n")

	b.WriteString("\treturn nil\n}\n")

	return b.String()
}

func appendSchemaStub(stubs []*ast.ModelDecl, byName map[string]*ast.ModelDecl, names map[string]bool, ext *ast.ExtendDecl) []*ast.ModelDecl {
	if !names[ext.Name] {
		stub := &ast.ModelDecl{Name: ext.Name, Fields: append([]*ast.FieldDecl(nil), ext.Fields...)}
		stubs = append(stubs, stub)
		byName[ext.Name], names[ext.Name] = stub, true
	} else if stub := byName[ext.Name]; stub != nil {
		for _, field := range ext.Fields {
			if modelFieldByName(stub, field.Name) == nil {
				stub.Fields = append(stub.Fields, field)
			}
		}
	}
	return stubs
}

// The generated Go projection retains the owner's primary key even when the
// consumer declares no fields. Register only an unconditionally public key.
func (g *GeneratorContext) schemaExtensionFields(model *ast.ModelDecl) []*ast.FieldDecl {
	key := g.externalModelIDFieldName(model.Name)
	if modelDeclHasField(model, key) || !g.ownerModelHasField(model.Name, key) || g.projectionFields(model.Name)[key] != (projectionPolicy{}) {
		return model.Fields
	}
	return g.extendStubModel(&ast.ExtendDecl{Name: model.Name, Fields: model.Fields}).Fields
}

// collectSchemaAPIs collects all API metadata (CRUD + compiled + service + batchLoad + resolve).
func (g *GeneratorContext) collectSchemaAPIs(result *semantic.Result, enums map[string]bool) []schemaAPIInfo {
	var owners map[string]string
	var fields map[string]map[string]bool
	// Only federation resolvers consult ownership when collecting routes.
	if g.wirePlan == nil && hasExtensions(result) {
		owners, fields = g.schemaModelOwnership(result)
	}
	return g.schemaRoutes(result, enums, owners, fields, g.schemaModels(result.Files))
}

func (g *GeneratorContext) schemaModels(files []*ast.File) map[string]*ast.ModelDecl {
	if g.wirePlan != nil {
		return nil
	}
	return inferred.ModelsForAPIs(files)
}

func (g *GeneratorContext) schemaRoutes(result *semantic.Result, enums map[string]bool, owners map[string]string, fields map[string]map[string]bool, models map[string]*ast.ModelDecl) []schemaAPIInfo {
	if g.wirePlan != nil {
		return g.wirePlan.routes(result.Files)
	}
	return g.collectSchemaAPIsWithModels(result, enums, owners, fields, models)
}

type schemaCRUDGroup struct {
	model *ast.ModelDecl
	ops   []string
}

// Count the handlers that survive explicit declarations and keep their order.
// A primary-key batch resolver remains even when every CRUD handler is replaced.
func schemaAPIBudget(result *semantic.Result, groups []schemaCRUDGroup) (int, []schemaCRUDGroup) {
	count := 0
	for _, file := range result.Files {
		count += len(file.APIs)
	}
	var explicit map[string]bool
	if count > 0 && hasCRUDModel(result.Files) {
		explicit = explicitAPINames(result, count)
	}
	for _, file := range result.Files {
		for _, model := range file.Models {
			if !hasCrud(model) {
				continue
			}
			ops := crudOperations(model)
			active := ops[:0]
			for _, op := range ops {
				if explicit == nil || !explicit[ast.CRUDAPIName(model.Name, op)] {
					active = append(active, op)
				}
			}
			groups = append(groups, schemaCRUDGroup{model, active})
			count += len(active)
			if declaredKeyName(model.Fields) != "" {
				count++
			}
		}
	}
	return count, groups
}

func (g *GeneratorContext) collectSchemaAPIsWithModels(result *semantic.Result, enums map[string]bool, modelOwner map[string]string, modelFields map[string]map[string]bool, modelMap map[string]*ast.ModelDecl) []schemaAPIInfo {
	var local [8]schemaCRUDGroup
	apiCount, groups := schemaAPIBudget(result, local[:0])
	apis := make([]schemaAPIInfo, 0, apiCount)
	seenResolvers := make(map[[2]string]bool)
	for _, file := range result.Files {
		modName := moduleNameFromFile(file.Name)
		for _, m := range file.Models {
			crud := len(groups) != 0 && groups[0].model == m
			if crud {
				for _, op := range groups[0].ops {
					apis = append(apis, buildCrudAPIInfo(m, op, modName, enums))
				}
				groups = groups[1:]
			}
			if crud && declaredKeyName(m.Fields) != "" || g.events != nil && g.events.hasRemotePrimaryKey(m.Name) {
				apis = append(apis, schemaAPIInfo{
					name: "svc:batchLoad:" + m.Name, moduleName: modName, internal: true,
					params: []*ast.ParamDecl{{
						Name: "keys", Type: &ast.TypeRef{Name: modelIDTypeName(m), IsList: true},
						Doc: "Primary keys to resolve in one batch.",
					}},
					returnType:  &ast.TypeRef{Name: m.Name, IsList: true},
					description: fmt.Sprintf("Batch-load %s records for cross-service field resolution.", m.Name),
				})
			}
		}
		apis = appendDeclaredSchemaAPIs(apis, file, modName, modelMap, enums)
		for _, ext := range file.Extends {
			if modelOwner[ext.Name] == modName {
				continue
			}
			for _, f := range ext.Fields {
				if f.Type == nil || modelFields[ext.Name][f.Name] || !isRelationField(f, enums) {
					continue
				}
				fk := g.inferFederationForeignKey(&ast.ModelDecl{Name: ext.Name}, f)
				name := "svc:resolve:" + f.Type.Name + ":" + fk
				key := [2]string{modName, name}
				if seenResolvers[key] {
					continue
				}
				seenResolvers[key] = true
				apis = append(apis, schemaAPIInfo{
					name: name, moduleName: modName, internal: true,
					params: []*ast.ParamDecl{{
						Name: "keys", Type: &ast.TypeRef{Name: g.externalModelIDTypeName(ext.Name), IsList: true},
						Doc: "Foreign keys to resolve in one batch.",
					}, {Name: "shape", Type: &ast.TypeRef{Name: "Int"}, Doc: "Canonical result shape: bit 0 is list, bit 1 nullable."}},
					returnType:  &ast.TypeRef{Name: f.Type.Name, IsList: true},
					description: fmt.Sprintf("Resolve %s.%s across services.", ext.Name, f.Name),
				})
			}
		}
	}
	if len(result.Files) > 0 && g.events != nil {
		moduleName := moduleNameFromFile(result.Files[0].Name)
		for _, call := range g.events.remoteLoadCalls[moduleName] {
			params := make([]*ast.ParamDecl, len(call.argNames))
			for i, argName := range call.argNames {
				params[i] = &ast.ParamDecl{Name: argName, Type: &ast.TypeRef{Name: call.argTypeNames[i], IsList: true}, Doc: "Join keys to resolve in one batch."}
			}
			apis = append(apis, schemaAPIInfo{
				name: loadServiceName(call), moduleName: moduleName, internal: true,
				params: params, returnType: &ast.TypeRef{Name: call.modelName, IsList: true},
				description: fmt.Sprintf("Load %s records from the owning service.", call.modelName),
			})
		}
	}
	return apis
}

func appendDeclaredSchemaAPIs(apis []schemaAPIInfo, file *ast.File, module string, models map[string]*ast.ModelDecl, enums map[string]bool) []schemaAPIInfo {
	for _, api := range file.APIs {
		contract := *api
		_, listModel := inferred.DeriveContract(&contract, models)
		paginated := hasDirective(contract.Directives, "paginate")
		info := schemaAPIInfo{
			name: contract.Name, moduleName: module,
			params: contract.EffectiveParams(), returnType: contract.ReturnType,
			paginated: paginated, defaultPageSize: paginationDefaultPageSize(&contract, paginated),
			stream: hasDirective(contract.Directives, "stream"), directives: contract.Directives, description: contract.Doc,
		}
		if paginated && listModel != nil {
			info.query = modelQueryCapabilities(listModel, enums)
		}
		apis = append(apis, info)
	}
	for _, fn := range file.Functions {
		if hasDirective(fn.Directives, "service") {
			apis = append(apis, schemaAPIInfo{
				name: "svc:" + fn.Name, moduleName: module, internal: true,
				params: fn.Params, returnType: unwrapResultType(fn.ReturnType),
				directives: fn.Directives, description: fn.Doc,
			})
		}
	}
	return apis
}

// buildCrudAPIInfo constructs schemaAPIInfo for a single CRUD operation.
func buildCrudAPIInfo(model *ast.ModelDecl, op, modName string, enums map[string]bool) schemaAPIInfo {
	modelName := model.Name
	apiName := ast.CRUDAPIName(modelName, op)
	ai := schemaAPIInfo{name: apiName, moduleName: modName, description: crudAPIDescription(modelName, op), crud: op}
	switch op {
	case "get":
		ai.returnType = &ast.TypeRef{Name: modelName}
		ai.params = []*ast.ParamDecl{crudKeyParam(model)}
	case "list":
		ai.query = modelQueryCapabilities(model, enums)
		ai.returnType = &ast.TypeRef{Name: modelName, IsList: true}
		ai.paginated = true
		ai.defaultPageSize = ast.DefaultPaginationPageSize
		ai.params = []*ast.ParamDecl{
			{Name: "page", Type: &ast.TypeRef{Name: "Int"}, Doc: "One-based page number."},
			{Name: "pageSize", Type: &ast.TypeRef{Name: "Int"}, Doc: "Maximum records returned per page."},
		}
		ai.optionalParams = map[string]bool{"page": true, "pageSize": true}
	case "create":
		ai.returnType = &ast.TypeRef{Name: modelName}
		ai.params, ai.optionalParams = crudParamDecls(model, enums, false)
	case "update":
		ai.returnType = &ast.TypeRef{Name: modelName}
		ai.params, ai.optionalParams = crudParamDecls(model, enums, true)
	case "delete":
		ai.returnType = &ast.TypeRef{Name: "Int"}
		ai.params = []*ast.ParamDecl{crudKeyParam(model)}
	case "deleteMany":
		ai.returnType = &ast.TypeRef{Name: "Int"}
		ai.params = []*ast.ParamDecl{{
			Name: "ids", Type: &ast.TypeRef{Name: modelIDTypeName(model), IsList: true},
			Doc: "Primary keys of the " + modelName + " records to delete.",
		}}
	}
	return ai
}

func crudKeyParam(model *ast.ModelDecl) *ast.ParamDecl {
	return &ast.ParamDecl{
		Name: "id", Type: &ast.TypeRef{Name: modelIDTypeName(model)},
		Doc: "Primary key of the " + model.Name + " record.",
	}
}

func crudAPIDescription(modelName, operation string) string {
	switch operation {
	case "get":
		return "Fetch one " + modelName + " record by primary key."
	case "list":
		return "List " + modelName + " records with pagination."
	case "create":
		return "Create one " + modelName + " record."
	case "update":
		return "Update one " + modelName + " record by primary key."
	case "delete":
		return "Delete one " + modelName + " record by primary key."
	default:
		return "Delete multiple " + modelName + " records by primary key."
	}
}

func crudParamDecls(model *ast.ModelDecl, enums map[string]bool, update bool) ([]*ast.ParamDecl, map[string]bool) {
	var optional map[string]bool
	capacity := len(model.Fields)
	if update {
		capacity++
	}
	params := make([]*ast.ParamDecl, 0, capacity)
	if update {
		params = append(params, crudKeyParam(model))
	}
	for _, field := range model.Fields {
		if !isCRUDInputField(field, model, enums, update) {
			continue
		}
		p := &ast.ParamDecl{Name: field.Name, Type: field.Type, Doc: field.Doc}
		if inferred.OptionalCRUDInput(field, update) {
			if optional == nil {
				optional = make(map[string]bool)
			}
			optional[field.Name] = true
			// Only prepared defaults are materialized by the service. Other
			// omitted values stay unset on insert and untouched on update.
			if !update && preparedMutationField(field) {
				p.Default = field.Default
			}
		}
		params = append(params, p)
	}
	return params, optional
}

// writeModelRegistration registers an owned declaration or an extension.
// extendModules maps fieldName → source module for extend fields.
func (g *GeneratorContext) writeModelRegistration(b *strings.Builder, m *ast.ModelDecl, moduleName string, enums map[string]bool, extendModules, modelOwner map[string]string, extension bool) {
	name := m.Name
	var policies projectionFields
	var primaryKey string
	if extension {
		b.WriteString("\tif err := s.RegisterModelExtension(&schema.Model{\n")
		policies = g.projectionFields(name)
		primaryKey = g.externalModelIDFieldName(name)
	} else {
		b.WriteString("\tif err := s.RegisterModel(&schema.Model{\n")
		primaryKey = declaredKeyName(m.Fields)
	}
	fmt.Fprintf(b, "\t\tName: %q,\n", name)
	if moduleName != "" {
		fmt.Fprintf(b, "\t\tModule: %q,\n", moduleName)
	}
	writeSchemaDescription(b, "\t\t", m.Doc)
	writeSchemaDirectives(b, "\t\t", m.Directives)
	modelRelations := g.analyzeRelations(m, enums)
	g.writeComputedSources(b, m, modelRelations, moduleName)
	g.writeViaPaths(b, m, modelRelations)
	fmt.Fprintf(b, "\t\tFields: []schema.Field{\n")
	relations := relationMap(modelRelations)

	for _, f := range m.Fields {
		fieldID := g.readableObjectFieldID(name, f)
		if fieldID == 0 || (policies != nil && policies[f.Name].hideFromSchema) {
			continue
		}

		relation, isRelation := relations[f.Name]
		optional := g.inputFieldPresence(m, f, enums) == inputFieldOptional

		// Scalar fields: write type info for Binary↔JSON
		if !isRelation {
			fieldType := g.schemaFieldKindName(f.Type.Name, enums)
			writeSchemaFieldHeader(b, fieldID, f.Name, fieldType, f.Type.Name)
			writeSchemaFieldShape(b, f.Type)
			if f.Computed != nil {
				b.WriteString(", Computed: true")
			}
			if f.Name == primaryKey {
				b.WriteString(", PrimaryKey: true")
			}
			if optional {
				b.WriteString(", HasDefault: true")
			}
			writeInlineFieldMetadata(b, f)
			b.WriteString("},\n")
			continue
		}

		// Relation fields: include for federation (Module + ForeignKey)
		fieldType := "FieldModel"
		module := extendModules[f.Name]
		fk := ""
		if module != "" {
			ownerKey := g.externalModelIDFieldName(name)
			fk = federationForeignKey(name, ownerKey, f)
			bindFederationRelation(&relation, ownerKey, fk)
		}
		fmt.Fprintf(b, "\t\t\t{ID: %d, Name: %q, Type: schema.%s, TypeName: %q, Nullable: %v, IsList: %v, Relation: true, Module: %q, ForeignKey: %q, RelationKind: schema.%s, LocalKey: %q, RemoteKey: %q, TargetModule: %q",
			fieldID, f.Name, fieldType, f.Type.Name, f.Type.Nullable, f.Type.IsList, module, fk, schemaRelationKindName(relation.Type), relation.LocalKey, relation.RemoteKey, g.relationTargetModule(relation.TargetName, modelOwner))
		if optional {
			b.WriteString(", HasDefault: true")
		}
		writeInlineFieldMetadata(b, f)
		b.WriteString("},\n")
	}

	fmt.Fprintf(b, "\t\t},\n")
	fmt.Fprintf(b, "\t}); err != nil { return err }\n")
}

// Runtime introspection and file export must describe the same public fields
// as the generated readers, including nested objects and private defaults.
func (g *GeneratorContext) typeFieldMetadata(name string, field *ast.FieldDecl, enums map[string]bool) (id int, relation bool) {
	id = g.readableObjectFieldID(name, field)
	return id, id != 0 && isRelationField(field, enums) && g.sealedDeclaration(field.Type.Name) == nil
}

// writeTypeRegistration generates schema.RegisterType for a type declaration.
func (g *GeneratorContext) writeTypeRegistration(b *strings.Builder, t *ast.TypeDecl, moduleName string, enums map[string]bool) {
	fmt.Fprintf(b, "\tif err := s.RegisterType(&schema.TypeDecl{\n")
	fmt.Fprintf(b, "\t\tName: %q,\n", t.Name)
	fmt.Fprintf(b, "\t\tModule: %q,\n", moduleName)
	writeSchemaDescription(b, "\t\t", t.Doc)
	fmt.Fprintf(b, "\t\tFields: []schema.Field{\n")

	for _, f := range t.Fields {
		fieldID, relation := g.typeFieldMetadata(t.Name, f, enums)
		if fieldID == 0 {
			continue
		}
		fieldType := g.schemaFieldKindName(f.Type.Name, enums)
		if relation {
			// Nested type/model reference — the converter dispatches blob
			// decoding on Type==FieldModel; FieldString would misread the
			// blob as a scalar string array.
			fieldType = "FieldModel"
		}
		writeSchemaFieldHeader(b, fieldID, f.Name, fieldType, f.Type.Name)
		writeSchemaFieldShape(b, f.Type)
		if hasObjectDefault(f) {
			b.WriteString(", HasDefault: true")
		}
		if relation {
			b.WriteString(", Relation: true")
		}
		writeInlineFieldMetadata(b, f)
		b.WriteString("},\n")
	}

	fmt.Fprintf(b, "\t\t},\n")
	fmt.Fprintf(b, "\t}); err != nil { return err }\n")
}

func writeSchemaFieldHeader(b *strings.Builder, id int, name, kind, typeName string) {
	writeStringParts(b, "\t\t\t{ID: ", strconv.Itoa(id), ", Name: ")
	writeGoString(b, name)
	writeStringParts(b, ", Type: schema.", kind, ", TypeName: ")
	writeGoString(b, typeName)
}

// Zero-valued flags are implicit in the generated field literal.
func writeSchemaFieldShape(b *strings.Builder, typ *ast.TypeRef) {
	if typ.Nullable {
		b.WriteString(", Nullable: true")
	}
	if typ.IsList {
		b.WriteString(", IsList: true")
	}
}

func writeEnumRegistration(b *strings.Builder, enumDecl *ast.EnumDecl, moduleName string) {
	fmt.Fprintf(b, "\ts.RegisterEnum(&schema.Enum{Name: %q, Module: %q, Description: %q, Values: []string{", enumDecl.Name, moduleName, enumDecl.Doc)
	for index, value := range enumDecl.Values {
		if index > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(b, "%q", value)
	}
	b.WriteString("}})\n")
}

// Prefer the declaration owner over a module inferred from the type name.
// One module can contain a complete graph of differently named models.
func (g *GeneratorContext) relationTargetModule(name string, owners map[string]string) string {
	if module := owners[name]; module != "" {
		return module
	}
	return g.remoteModelModule(name)
}

func relationMap(relations []Relation) map[string]Relation {
	result := make(map[string]Relation, len(relations))
	for _, relation := range relations {
		result[relation.FieldName] = relation
	}
	return result
}

func schemaRelationKindName(kind RelationType) string {
	switch kind {
	case BelongsTo:
		return "RelationBelongsTo"
	case HasMany:
		return "RelationHasMany"
	case Via:
		return "RelationVia"
	default:
		return "RelationHasOne"
	}
}

func schemaRelationKind(kind RelationType) schema.RelationKind {
	switch kind {
	case BelongsTo:
		return schema.RelationBelongsTo
	case HasMany:
		return schema.RelationHasMany
	case Via:
		return schema.RelationVia
	default:
		return schema.RelationHasOne
	}
}

func schemaDirectiveNames(directives []*ast.Directive) []string {
	if len(directives) == 0 {
		return nil
	}
	names := make([]string, len(directives))
	for index, directive := range directives {
		names[index] = directive.Name
	}
	return names
}

func writeSchemaDescription(b *strings.Builder, indent, description string) {
	if description != "" {
		fmt.Fprintf(b, "%sDescription: %q,\n", indent, description)
	}
}

func writeSchemaDirectives(b *strings.Builder, indent string, directives []*ast.Directive) {
	if len(directives) == 0 {
		return
	}
	fmt.Fprintf(b, "%sDirectives: []string{", indent)
	for index, directive := range directives {
		if index > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(b, "%q", directive.Name)
	}
	b.WriteString("},\n")
}

func writeInlineFieldMetadata(b *strings.Builder, field *ast.FieldDecl) {
	if field.Doc != "" {
		fmt.Fprintf(b, ", Description: %q", field.Doc)
	}
	if len(field.Directives) == 0 {
		return
	}
	b.WriteString(", Directives: []string{")
	for index, directive := range field.Directives {
		if index > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(b, "%q", directive.Name)
	}
	b.WriteString("}")
}

// writeAPIRegistrationSchema generates schema.RegisterAPI for one API.
func (g *GeneratorContext) writeAPIRegistrationSchema(b *strings.Builder, api schemaAPIInfo, enums map[string]bool, signature string) {
	apiID := g.apiID(api.name)
	writeStringParts(b, "\tif err := s.RegisterAPI(&schema.API{\n\t\tID: ", strconv.Itoa(apiID), ", Name: ")
	writeGoString(b, api.name)
	b.WriteString(", Module: ")
	writeGoString(b, api.moduleName)
	b.WriteString(",\n")
	if api.internal {
		b.WriteString("\t\tInternal: true,\n")
	}
	b.WriteString("\t\tRPCSignature: ")
	var quoted [2 + 4*32]byte
	b.Write(strconv.AppendQuoteToASCII(quoted[:0], signature))
	b.WriteString(",\n")
	writeSchemaDescription(b, "\t\t", api.description)
	writeSchemaDirectives(b, "\t\t", api.directives)
	writeQueryCapabilities(b, api.query)
	if api.returnType != nil {
		b.WriteString("\t\tReturnType: ")
		writeGoString(b, api.returnType.Name)
		b.WriteByte(',')
		if api.returnType.IsList {
			b.WriteString(" ReturnList: true,")
		}
		if api.returnType.Nullable {
			b.WriteString(" ReturnNullable: true,")
		}
		b.WriteByte('\n')
	}
	if api.paginated {
		fmt.Fprintf(b, "\t\tPaginated: true,\n")
		fmt.Fprintf(b, "\t\tDefaultPageSize: %d,\n", api.defaultPageSize)
	}
	if api.stream {
		fmt.Fprintf(b, "\t\tStream: true,\n")
	}
	writeAPIDeprecationSchema(b, api.directives)
	if len(api.params) > 0 {
		fmt.Fprintf(b, "\t\tParams: []schema.Param{\n")
		for _, p := range api.params {
			g.writeAPIParamSchema(b, api.name, p, enums, api.optionalParams[p.Name])
		}
		fmt.Fprintf(b, "\t\t},\n")
	}
	fmt.Fprintf(b, "\t}); err != nil { return err }\n")
}

func writeAPIDeprecationSchema(b *strings.Builder, directives []*ast.Directive) {
	deprecated, reason := schemaAPIDeprecation(directives)
	if !deprecated {
		return
	}
	b.WriteString("\t\tDeprecated: true,\n")
	if reason != nil {
		fmt.Fprintf(b, "\t\tDeprecatedReason: %q,\n", reason.Value)
	}
}

func schemaAPIDeprecation(directives []*ast.Directive) (bool, *ast.Literal) {
	directive := findDirective(directives, "deprecated")
	if directive == nil || len(directive.Args) == 0 {
		return directive != nil, nil
	}
	reason, _ := directive.Args[0].Value.(*ast.Literal)
	return true, reason
}

func (g *GeneratorContext) writeAPIParamSchema(b *strings.Builder, name string, p *ast.ParamDecl, enums map[string]bool, optional bool) {
	paramID := g.apiParamID(name, p.Name)
	pType := "FieldString"
	typeName := "String"
	isList := false
	nullable := false
	if p.Type != nil {
		typeName = p.Type.Name
		pType = g.schemaFieldKindName(typeName, enums)
		isList = p.Type.IsList
		nullable = p.Type.Nullable
	}
	writeSchemaFieldHeader(b, paramID, p.Name, pType, typeName)
	if isList {
		b.WriteString(", IsList: true")
	}
	if nullable {
		b.WriteString(", Nullable: true")
	}
	if p.Default != nil || optional {
		b.WriteString(", HasDefault: true")
	}
	if description := schemaParamDescription(p); description != "" {
		fmt.Fprintf(b, ", Description: %q", description)
	}
	b.WriteString("},\n")
}

func schemaParamDescription(param *ast.ParamDecl) string {
	if param.Doc != "" {
		return param.Doc
	}
	switch param.Name {
	case "page":
		return "One-based page number."
	case "pageSize":
		return "Maximum records returned per page."
	default:
		return ""
	}
}

func luxoParamToSchemaType(typeName string, enums map[string]bool) string {
	return luxoTypeToSchemaType(typeName, enums)
}

// luxoTypeToSchemaType maps Luxo type name to schema.FieldType constant name.
func luxoTypeToSchemaType(typeName string, enums map[string]bool) string {
	if enums != nil && enums[typeName] {
		return "FieldEnum"
	}
	switch typeName {
	case "Int":
		return "FieldInt"
	case "Float":
		return "FieldFloat"
	case "String":
		return "FieldString"
	case "Boolean":
		return "FieldBool"
	case "DateTime":
		return "FieldDateTime"
	case "Duration":
		return "FieldDuration"
	case "Bytes":
		return "FieldBytes"
	case "UUID":
		return "FieldUUID"
	case "Decimal":
		return "FieldDecimal"
	case "JSON":
		return "FieldJSON"
	default:
		return "FieldModel"
	}
}

// BuildSchemaJSON builds the runtime Schema and serializes to JSON.
// Used by `luxo gen` to export luxo.schema.json for SDK tooling.
func BuildSchemaJSON(result *semantic.Result, enums map[string]bool, config GeneratorConfig) ([]byte, error) {
	generator, err := NewGenerator(config)
	if err != nil {
		return nil, err
	}
	return generator.BuildSchemaJSON(result, enums)
}

func (g *GeneratorContext) BuildSchemaJSON(result *semantic.Result, enums map[string]bool) ([]byte, error) {
	doc, err := g.BuildSchema(result, enums)
	if err != nil {
		return nil, err
	}
	return doc.ToJSON()
}

// BuildSchema derives the same typed contract used by the SDK export. Local
// tools can inspect it without first encoding and then parsing a JSON document.
func (g *GeneratorContext) BuildSchema(result *semantic.Result, enums map[string]bool) (*schema.Schema, error) {
	if err := validateSemanticResult(result); err != nil {
		return nil, err
	}
	var err error
	g, result, err = g.prepareValueCompilation(result)
	if err != nil {
		return nil, err
	}
	copy := *result
	copy.Files = mergeModuleExtensions(inferred.ExpandedFiles(result.Files))
	expandedResult := &copy
	g = g.withModelReferences(expandedResult)
	if err := g.prepareSealeds(expandedResult); err != nil {
		return nil, err
	}
	declaredEnums := collectEnums(expandedResult)
	for name, enabled := range enums {
		if enabled {
			declaredEnums[name] = true
		}
	}
	enums = g.allEnums(declaredEnums)
	if err := g.prepareInstanceSaves(expandedResult, enums); err != nil {
		return nil, err
	}
	apis := g.collectSchemaAPIs(expandedResult, enums)
	if err := g.validateAPIIDs(apis); err != nil {
		return nil, err
	}
	if err := g.validateFieldIdentifiers(expandedResult, enums); err != nil {
		return nil, err
	}
	s := schema.New()
	if err := g.buildSchemaModels(s, expandedResult, enums); err != nil {
		return nil, err
	}
	if err := g.buildSchemaAPIs(s, apis, enums); err != nil {
		return nil, err
	}
	buildSchemaEnums(s, expandedResult)
	if err := g.buildSchemaTypes(s, expandedResult, enums); err != nil {
		return nil, err
	}
	if err := g.buildSchemaSealeds(s, expandedResult, enums); err != nil {
		return nil, err
	}
	s.InferTypeUsage()
	return s, nil
}

func (g *GeneratorContext) buildSchemaModels(s *schema.Schema, result *semantic.Result, enums map[string]bool) error {
	modelModule := make(map[string]string)
	modelDecls := make(map[string]*ast.ModelDecl)
	for _, file := range result.Files {
		modName := moduleNameFromFile(file.Name)
		for _, m := range file.Models {
			modelModule[m.Name] = modName
			modelDecls[m.Name] = m
		}
	}
	for _, file := range result.Files {
		for _, m := range file.Models {
			if err := s.RegisterModel(g.schemaModelFromDecl(m, modelModule, enums)); err != nil {
				return err
			}
		}
	}

	for _, file := range result.Files {
		modName := moduleNameFromFile(file.Name)
		for _, ext := range file.Extends {
			stub := &schema.Model{Name: ext.Name, Module: g.relationTargetModule(ext.Name, modelModule)}
			owner := modelDecls[ext.Name]
			policies := g.projectionFields(ext.Name)
			primaryKey := g.externalModelIDFieldName(ext.Name)
			extendModel := &ast.ModelDecl{Name: ext.Name, Fields: ext.Fields}
			if owner == nil {
				extendModel.Fields = g.schemaExtensionFields(extendModel)
			}
			relations := relationMap(g.analyzeRelations(extendModel, enums))
			for _, f := range extendModel.Fields {
				if (owner != nil && modelDeclHasField(owner, f.Name)) || policies[f.Name].hideFromSchema {
					continue
				}
				relation, relationFound := relations[f.Name]
				extension := !g.ownerModelHasField(ext.Name, f.Name)
				fk := ""
				if extension && relationFound {
					fk = federationForeignKey(ext.Name, primaryKey, f)
					if stub.Module != modName {
						bindFederationRelation(&relation, primaryKey, fk)
					}
				}
				field, ok := g.schemaFieldFromDecl(extendModel, f, primaryKey, enums, relation, relationFound, modelModule)
				if !ok {
					continue
				}
				if extension {
					field.Module = modName
					field.ForeignKey = fk
				}
				stub.Fields = append(stub.Fields, field)
			}
			if err := s.RegisterModel(stub); err != nil {
				return err
			}
		}
	}
	return nil
}

func (g *GeneratorContext) schemaModelFromDecl(model *ast.ModelDecl, owners map[string]string, enums map[string]bool) *schema.Model {
	module := owners[model.Name]
	result := &schema.Model{Name: model.Name, Module: module, Description: model.Doc, Directives: schemaDirectiveNames(model.Directives)}
	primaryKey := declaredKeyName(model.Fields)
	modelRelations := g.analyzeRelations(model, enums)
	result.ComputedSources = g.computedModelSources(model, modelRelations, module)
	result.ViaPaths = g.viaPaths(model, modelRelations)
	relations := relationMap(modelRelations)
	for _, field := range model.Fields {
		relation, relationFound := relations[field.Name]
		converted, ok := g.schemaFieldFromDecl(model, field, primaryKey, enums, relation, relationFound, owners)
		if ok {
			result.Fields = append(result.Fields, converted)
		}
	}
	return result
}

func (g *GeneratorContext) schemaFieldFromDecl(model *ast.ModelDecl, field *ast.FieldDecl, primaryKey string, enums map[string]bool, relation Relation, relationFound bool, owners map[string]string) (schema.Field, bool) {
	if field.Type == nil || hasDirective(field.Directives, "hidden") || hasDirective(field.Directives, "internal") {
		return schema.Field{}, false
	}
	result := schema.Field{
		ID:          g.modelFieldID(model.Name, field.Name),
		Name:        field.Name,
		Type:        g.schemaFieldKind(field.Type.Name, enums),
		TypeName:    field.Type.Name,
		Nullable:    field.Type.Nullable,
		IsList:      field.Type.IsList,
		Relation:    relationFound,
		Computed:    field.Computed != nil,
		HasDefault:  g.inputFieldPresence(model, field, enums) == inputFieldOptional,
		PrimaryKey:  field.Name == primaryKey,
		Description: field.Doc,
		Directives:  schemaDirectiveNames(field.Directives),
	}
	if relationFound {
		result.RelationKind = schemaRelationKind(relation.Type)
		result.LocalKey = relation.LocalKey
		result.RemoteKey = relation.RemoteKey
		result.TargetModule = g.relationTargetModule(relation.TargetName, owners)
	}
	return result, true
}

func modelDeclHasField(model *ast.ModelDecl, name string) bool {
	for _, field := range model.Fields {
		if field.Name == name {
			return true
		}
	}
	return false
}

// inferForeignKey determines the FK field name for a relation field.
// For hasMany: remoteKey = lowerFirst(modelName) + "Id" (e.g., User → "userId")
// For belongsTo: localKey = lowerFirst(targetName) + "Id" (e.g., Post → "postId")
func inferForeignKey(m *ast.ModelDecl, f *ast.FieldDecl, enums map[string]bool) string {
	return defaultGenerator().inferForeignKey(m, f, enums)
}

func (g *GeneratorContext) inferForeignKey(m *ast.ModelDecl, f *ast.FieldDecl, enums map[string]bool) string {
	// Check explicit @by directive
	byDir := findDirective(f.Directives, "by")
	if _, target := byDir.ByFields(); target != nil {
		return target.Name
	}
	// Auto-infer: hasMany/hasOne use "{modelName}{PrimaryKey}".
	if f.Type != nil && f.Type.IsList {
		return g.relationForeignKeyName(m)
	}
	return "id"
}

func (g *GeneratorContext) inferFederationForeignKey(model *ast.ModelDecl, field *ast.FieldDecl) string {
	return federationForeignKey(model.Name, g.externalModelIDFieldName(model.Name), field)
}

// A projection can omit the owner's key or include an unrelated field named
// id. A federation resolver always looks up the owner key on the remote row.
func bindFederationRelation(relation *Relation, ownerKey, foreignKey string) {
	relation.LocalKey = ownerKey
	relation.RemoteKey = foreignKey
	relation.Type = HasOne
	if relation.IsList {
		relation.Type = HasMany
	}
}

func federationForeignKey(owner, key string, field *ast.FieldDecl) string {
	by := findDirective(field.Directives, "by")
	if _, target := by.ByFields(); target != nil {
		return target.Name
	}
	return inferred.ForeignKeyName(owner, key)
}

func (g *GeneratorContext) relationForeignKeyName(model *ast.ModelDecl) string {
	keyName := g.externalModelIDFieldName(model.Name)
	if field := primaryKeyField(model); field != nil {
		keyName = field.Name
	}
	return inferred.ForeignKeyName(model.Name, keyName)
}

func (g *GeneratorContext) buildSchemaAPIs(s *schema.Schema, apis []schemaAPIInfo, enums map[string]bool) error {
	for _, info := range apis {
		if info.internal {
			continue
		}
		deprecated, reason := schemaAPIDeprecation(info.directives)
		a := &schema.API{
			ID: g.apiID(info.name), Name: info.name, Module: info.moduleName,
			Description: info.description, Directives: schemaDirectiveNames(info.directives),
			Paginated: info.paginated, DefaultPageSize: info.defaultPageSize,
			Stream: info.stream, Query: info.query, Deprecated: deprecated,
		}
		if reason != nil {
			a.DeprecatedReason = reason.Value
		}
		if t := info.returnType; t != nil {
			a.ReturnType = t.Name
			a.ReturnList = t.IsList
			a.ReturnNullable = t.Nullable
		}
		if len(info.params) != 0 {
			a.Params = make([]schema.Param, 0, len(info.params))
		}
		for _, p := range info.params {
			a.Params = append(a.Params, schema.Param{
				ID: g.apiParamID(info.name, p.Name), Name: p.Name, Type: g.schemaFieldKind(p.Type.Name, enums),
				TypeName: p.Type.Name, IsList: p.Type.IsList, Nullable: p.Type.Nullable,
				HasDefault: p.Default != nil || info.optionalParams[p.Name], Description: schemaParamDescription(p),
			})
		}
		if err := s.RegisterAPI(a); err != nil {
			return err
		}
	}
	return nil
}

func paginationDefaultPageSize(api *ast.ApiDecl, paginated bool) int {
	if !paginated {
		return 0
	}
	return api.DefaultPageSize()
}

func buildSchemaEnums(s *schema.Schema, result *semantic.Result) {
	for _, file := range result.Files {
		for _, e := range file.Enums {
			values := e.Values
			if values == nil {
				values = []string{}
			}
			s.RegisterEnum(&schema.Enum{Name: e.Name, Module: moduleNameFromFile(file.Name), Values: values, Description: e.Doc})
		}
	}
}

func (g *GeneratorContext) buildSchemaTypes(s *schema.Schema, result *semantic.Result, enums map[string]bool) error {
	for _, file := range result.Files {
		for _, t := range file.Types {
			st := &schema.TypeDecl{Name: t.Name, Module: moduleNameFromFile(file.Name), Description: t.Doc}
			for _, f := range t.Fields {
				id, relation := g.typeFieldMetadata(t.Name, f, enums)
				if id == 0 {
					continue
				}
				st.Fields = append(st.Fields, schema.Field{
					ID: id, Name: f.Name, Relation: relation,
					Type: g.schemaFieldKind(f.Type.Name, enums), TypeName: f.Type.Name,
					Nullable: f.Type.Nullable, IsList: f.Type.IsList, HasDefault: hasObjectDefault(f),
					Description: f.Doc, Directives: schemaDirectiveNames(f.Directives),
				})
			}
			if err := s.RegisterType(st); err != nil {
				return err
			}
		}
	}
	return nil
}

func luxoTypeToSchemaFieldType(typeName string, enums map[string]bool) schema.FieldType {
	if enums != nil && enums[typeName] {
		return schema.FieldEnum
	}
	switch typeName {
	case "Int":
		return schema.FieldInt
	case "Float":
		return schema.FieldFloat
	case "String":
		return schema.FieldString
	case "Boolean":
		return schema.FieldBool
	case "DateTime":
		return schema.FieldDateTime
	case "Duration":
		return schema.FieldDuration
	case "Bytes":
		return schema.FieldBytes
	case "UUID":
		return schema.FieldUUID
	case "Decimal":
		return schema.FieldDecimal
	case "JSON":
		return schema.FieldJSON
	default:
		return schema.FieldModel
	}
}
