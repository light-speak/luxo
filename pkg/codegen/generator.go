package codegen

import (
	"fmt"
	"maps"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux"
	pgdialect "github.com/light-speak/luxo/pkg/lux/dialect/pg"
	"github.com/light-speak/luxo/pkg/semantic"
)

func (g *GeneratorContext) prepareValueCompilation(result *semantic.Result) (*GeneratorContext, *semantic.Result, error) {
	if !result.RequiresTypeCompilation() {
		return g, result, nil
	}
	view, err := semantic.CompilationView(result)
	if err != nil {
		return nil, nil, err
	}
	origins := view.ConcreteTypeOrigins()
	if len(origins) == 0 && len(view.CompiledSealedDeclarations()) == 0 {
		return g, view, nil
	}
	copy := *g
	declarations := view.CompiledValueDeclarations()
	copy.events = compiledEventContext(g.events, view, declarations)
	copy.valueTypes = newCompiledValuePlan(view, copy.events, declarations)
	copy.ids.ModelFields = maps.Clone(g.ids.ModelFields)
	if copy.ids.ModelFields == nil {
		copy.ids.ModelFields = make(map[string]map[string]int, len(origins))
	}
	for name, origin := range origins {
		if copy.ids.ModelFields[name] != nil {
			continue
		}
		if fields := g.ids.ModelFields[origin]; fields != nil {
			copy.ids.ModelFields[name] = fields
			continue
		}
		if fields := builtinValueFieldIDs(origin); fields != nil {
			copy.ids.ModelFields[name] = fields
		}
	}
	return &copy, view, nil
}

func builtinValueFieldIDs(name string) map[string]int {
	switch name {
	case "Page":
		return map[string]int{"items": 1, "total": 2, "page": 3, "pageSize": 4}
	case "Cursor":
		return map[string]int{"items": 1, "nextCursor": 2, "hasMore": 3}
	default:
		return nil
	}
}

// StableIDs contains the wire identifiers assigned by luxo.lock.
// A GeneratorContext takes an immutable snapshot of these maps at construction time.
type StableIDs = wire.IDs

// GeneratorConfig configures one isolated compilation.
type GeneratorConfig struct {
	Driver DBDriver
	IDs    StableIDs
	Events *EventContext
}

// Targets are immutable and shared by all module and binding contexts.
type generatorTarget struct {
	sqlDialect lux.Dialect
	layout     *ServiceLayout
}

var postgresTarget = generatorTarget{sqlDialect: pgdialect.Dialect{}}

// GeneratorContext owns every piece of state used by one compilation.
// Separate generators can safely run concurrently without locks.
type GeneratorContext struct {
	wirePlan           *WirePlan
	registrations      map[string]compiledRPCMethod
	codecDepthNames    map[string]bool
	singleObjectDepth  bool
	target             *generatorTarget
	ids                StableIDs
	events             *EventContext
	requestParams      map[string][]*ast.ParamDecl
	modelDeclarations  map[string]*ast.ModelDecl
	typeDeclarations   map[string]*ast.TypeDecl
	objectDefaults     map[string][]*ast.FieldDecl
	fieldTransforms    map[*ast.FieldDecl]string
	functionNames      localBindings
	enumSymbols        enumSymbols
	bindingPlan        *bindingSymbolPlan
	bindingSource      *semantic.Result
	scopeFunctions     map[string]bool
	queryWritebacks    *loadWritebacks
	scopeExpansion     *queryScopeExpansion
	querySQLSelectors  map[string]bool
	paginationPlans    map[*ast.ApiDecl]*inferred.PaginationPlan
	genericExprTypes   map[ast.Expr]*ast.TypeRef
	valueTypes         *compiledValuePlan
	asyncSnapshots     *asyncSnapshotGenerator
	emissionOwner      *GeneratorContext
	debugLogs          *debugLogGenerator
	globalValues       map[string]generatedGlobalValue
	sealed             *sealedPlan
	instanceSaves      map[string]*instanceSavePlan
	aggregateSnapshots map[string]bool
	batchCreateModels  map[string]*batchCreatePlan
	awaitHandler       *awaitHandlerPlan
}

// Nested binding contexts still emit async and debug helpers for the
// original compilation. Standalone template helpers have no such owner.
func (g *GeneratorContext) emissionSource() *semantic.Result {
	if g == nil || g.emissionOwner == nil {
		return nil
	}
	return g.emissionOwner.bindingSource
}

// Generator is kept as a source-compatible alias for GeneratorContext.
type Generator = GeneratorContext

func defaultGenerator() *GeneratorContext {
	return &GeneratorContext{target: &postgresTarget}
}

// NewGenerator creates an isolated generator for one compilation.
func NewGenerator(config GeneratorConfig) (*GeneratorContext, error) {
	driver := config.Driver
	if driver == "" {
		driver = DriverPG
	}
	if err := validateDriver(driver); err != nil {
		return nil, err
	}
	if err := validateStableIDs(config.IDs); err != nil {
		return nil, err
	}
	return &GeneratorContext{
		target: &postgresTarget,
		ids:    cloneStableIDs(config.IDs),
		events: cloneEventContext(config.Events),
	}, nil
}

func (g *GeneratorContext) outputTarget() *generatorTarget {
	if g == nil || g.target == nil {
		return &postgresTarget
	}
	return g.target
}

// ServiceDirectory returns the package directory used for the module's generated Go imports.
func (g *GeneratorContext) ServiceDirectory(module string) string {
	return g.outputTarget().layout.Directory(module)
}

// WithServiceLayout returns a generator using the supplied Go package layout.
func (g *GeneratorContext) WithServiceLayout(layout *ServiceLayout) *GeneratorContext {
	target := g.outputTarget()
	if target.layout == layout {
		return g
	}
	configured := *g
	configured.target = &generatorTarget{sqlDialect: target.sqlDialect, layout: layout}
	return &configured
}

// Keep generated imports and call sites bound to the same SQL dialect.
func (g *GeneratorContext) databaseDriver() DBDriver {
	return DBDriver(g.outputTarget().sqlDialect.Name())
}

func validateDriver(driver DBDriver) error {
	switch driver {
	case DriverPG:
		return nil
	case DriverMySQL, DriverSQLite, DriverMongo:
		return fmt.Errorf("database driver %q is not implemented; use %q", driver, DriverPG)
	default:
		return fmt.Errorf("unknown database driver %q", driver)
	}
}

func cloneStableIDs(ids StableIDs) StableIDs {
	return StableIDs{
		EventFields: cloneNestedIntMap(ids.EventFields),
		ModelFields: cloneNestedIntMap(ids.ModelFields),
		APIs:        cloneIntMap(ids.APIs),
		APIParams:   cloneNestedIntMap(ids.APIParams),
	}
}

func cloneIntMap(source map[string]int) map[string]int {
	if source == nil {
		return nil
	}
	result := make(map[string]int, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

func cloneNestedIntMap(source map[string]map[string]int) map[string]map[string]int {
	if source == nil {
		return nil
	}
	result := make(map[string]map[string]int, len(source))
	for key, values := range source {
		result[key] = cloneIntMap(values)
	}
	return result
}

func cloneEventContext(source *EventContext) *EventContext {
	if source == nil {
		return nil
	}
	result := &EventContext{
		EventModule:       cloneStringMap(source.EventModule),
		Events:            cloneEventMap(source.Events),
		ModelModule:       cloneStringMap(source.ModelModule),
		TypeModule:        cloneStringMap(source.TypeModule),
		EnumModule:        cloneStringMap(source.EnumModule),
		Enums:             cloneEnumMap(source.Enums),
		SharedEnumPackage: source.SharedEnumPackage,
		ModelIDType:       cloneStringMap(source.ModelIDType),
		ModelIDField:      cloneStringMap(source.ModelIDField),
		ModelFields:       cloneBoolSetMap(source.ModelFields),
		remoteLoadCalls:   cloneLoadCalls(source.remoteLoadCalls),
		remotePKModels:    cloneBoolMap(source.remotePKModels),
		ModulePath:        source.ModulePath,
	}
	// The private policy catalog is immutable after BuildEventContext returns.
	result.modelFieldPolicies = source.modelFieldPolicies
	return result
}

func cloneEnumMap(source map[string]*ast.EnumDecl) map[string]*ast.EnumDecl {
	if source == nil {
		return nil
	}
	result := make(map[string]*ast.EnumDecl, len(source))
	for name, declaration := range source {
		if declaration == nil {
			continue
		}
		copy := *declaration
		copy.Values = append([]string(nil), declaration.Values...)
		result[name] = &copy
	}
	return result
}

func cloneStringMap(source map[string]string) map[string]string {
	if source == nil {
		return nil
	}
	result := make(map[string]string, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

func cloneEventMap(source map[string]*ast.EventDecl) map[string]*ast.EventDecl {
	if source == nil {
		return nil
	}
	result := make(map[string]*ast.EventDecl, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

func cloneBoolMap(source map[string]bool) map[string]bool {
	if source == nil {
		return nil
	}
	result := make(map[string]bool, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

func cloneBoolSetMap(source map[string]map[string]bool) map[string]map[string]bool {
	if source == nil {
		return nil
	}
	result := make(map[string]map[string]bool, len(source))
	for key, values := range source {
		result[key] = cloneBoolMap(values)
	}
	return result
}

func cloneLoadCalls(source map[string][]loadCallInfo) map[string][]loadCallInfo {
	if source == nil {
		return nil
	}
	result := make(map[string][]loadCallInfo, len(source))
	for key, values := range source {
		cloned := make([]loadCallInfo, len(values))
		for i, value := range values {
			cloned[i] = value
			cloned[i].argNames = append([]string(nil), value.argNames...)
			cloned[i].argTypes = append([]string(nil), value.argTypes...)
			cloned[i].argTypeNames = append([]string(nil), value.argTypeNames...)
		}
		result[key] = cloned
	}
	return result
}

func (g *GeneratorContext) apiID(name string) int {
	return g.ids.APIs[name]
}

func (g *GeneratorContext) apiParamIDs(name string) map[string]int {
	return g.ids.APIParams[name]
}

func (g *GeneratorContext) apiParamID(apiName, paramName string) int {
	return g.ids.APIParams[apiName][paramName]
}

func (g *GeneratorContext) modelFieldID(modelName, fieldName string) int {
	return g.ids.ModelFields[modelName][fieldName]
}

func (g *GeneratorContext) eventFieldID(eventName, paramName string) int {
	return g.ids.EventFields[eventName][paramName]
}

func (g *GeneratorContext) ownerModelHasField(modelName, fieldName string) bool {
	return g.events != nil && g.events.ModelFields[modelName][fieldName]
}

func (g *GeneratorContext) externalModelIDFieldName(modelName string) string {
	if model := g.modelDeclarations[modelName]; model != nil {
		return inferred.PrimaryKeyName(model)
	}
	if g.events != nil {
		if fieldName := g.events.ModelIDField[modelName]; fieldName != "" {
			return fieldName
		}
	}
	return "id"
}

func (g *GeneratorContext) externalModelIDTypeName(modelName string) string {
	if model := g.modelDeclarations[modelName]; model != nil {
		if key := inferred.PrimaryKeyField(model); key != nil {
			return key.Type.Name
		}
		return "Int"
	}
	if g.events != nil {
		if typeName := g.events.ModelIDType[modelName]; typeName != "" {
			return typeName
		}
	}
	return "Int"
}
