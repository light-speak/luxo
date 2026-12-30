package codegen

import (
	"fmt"
	"slices"
	"strconv"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux"
	"github.com/light-speak/luxo/pkg/semantic"
)

// WirePlan is the effective project surface before numbering. The CLI reuses
// the per-service declarations for handlers, registrations and client schemas.
type WirePlan struct {
	Catalog wire.Catalog

	firstRoutes []schemaAPIInfo
	modules     map[string][]schemaAPIInfo
	events      *EventContext
}

type projectDeclarationCounts struct {
	apis, models, types, sealed, variants, events, enums int
}

func countProjectDeclarations(files []*ast.File) (counts projectDeclarationCounts) {
	for _, file := range files {
		counts.apis += len(file.APIs)
		counts.models += len(file.Models)
		counts.types += len(file.Types)
		counts.sealed += len(file.Sealeds)
		counts.events += len(file.Events)
		counts.enums += len(file.Enums)
		for _, declaration := range file.Sealeds {
			counts.variants += len(declaration.Variants)
		}
	}
	return counts
}

func newWireCatalog(counts projectDeclarationCounts) wire.Catalog {
	catalog := wire.Catalog{
		APIs:   make(map[string]*wire.Method, counts.apis),
		Models: make(map[string]*wire.Object, counts.models),
	}
	if count := counts.types + counts.sealed + counts.variants; count > 0 {
		catalog.Types = make(map[string]*wire.Object, count)
	}
	if counts.events > 0 {
		catalog.Events = make(map[string]*wire.Object, counts.events)
	}
	if counts.enums > 0 {
		catalog.Enums = make(map[string][]string, counts.enums)
	}
	return catalog
}

// CompileWire consumes the analyzed compilation view, never source text or
// generated Go. Compile extensions against their owner before assigning IDs.
func CompileWire(files []*ast.File) (*WirePlan, error) {
	files = mergeModuleExtensions(inferred.ExpandedFiles(files))
	view := &semantic.Result{Files: files}
	counts := countProjectDeclarations(files)
	// Index field ownership for projected models and store non-conventional keys.
	var events *EventContext
	if counts.models+counts.types+counts.sealed+counts.events+counts.enums > 0 {
		events = buildEventContext(files, "", counts, false)
	}
	g := GeneratorContext{events: events, objectDefaults: collectObjectDefaults(files)}
	g.bindModelReferences(view)
	enums := collectEnums(view)
	plan := &WirePlan{events: events, Catalog: newWireCatalog(counts)}
	for _, file := range files {
		module := moduleNameFromFile(file.Name)
		if err := g.collectWireObjects(&plan.Catalog, file, module, enums); err != nil {
			return nil, err
		}
	}
	for _, file := range files {
		if err := g.collectWireExtensions(&plan.Catalog, file, enums); err != nil {
			return nil, err
		}
	}
	if err := plan.collectWireModules(&g, files, enums); err != nil {
		return nil, err
	}
	return plan, nil
}

func (plan *WirePlan) collectWireModules(g *GeneratorContext, files []*ast.File, enums map[string]bool) error {
	if len(files) == 0 {
		return nil
	}
	first := moduleNameFromFile(files[0].Name)
	for _, file := range files[1:] {
		if moduleNameFromFile(file.Name) != first {
			return plan.collectMultipleWireModules(g, files, enums)
		}
	}
	// A single service owns every declared model after extensions are validated.
	return plan.collectWireModule(g, files, enums, g.modelDeclarations)
}

func (plan *WirePlan) collectMultipleWireModules(g *GeneratorContext, files []*ast.File, enums map[string]bool) error {
	groups := make(map[string][]*ast.File)
	var order []string
	for _, file := range files {
		module := moduleNameFromFile(file.Name)
		if _, ok := groups[module]; !ok {
			order = append(order, module)
		}
		groups[module] = append(groups[module], file)
	}
	for _, module := range order {
		serviceFiles := groups[module]
		// Inferred APIs in separate services see their own models and projections.
		if err := plan.collectWireModule(g, serviceFiles, enums, inferred.ModelsForAPIs(serviceFiles)); err != nil {
			return err
		}
	}
	return nil
}

func (plan *WirePlan) modelOwnership() (map[string]string, map[string]map[string]bool) {
	if plan.events == nil {
		return nil, nil
	}
	return plan.events.ModelModule, plan.events.ModelFields
}

func (plan *WirePlan) collectWireModule(g *GeneratorContext, files []*ast.File, enums map[string]bool, models map[string]*ast.ModelDecl) error {
	if err := validateGeneratedCRUDContracts(files, models, enums); err != nil {
		return err
	}
	owners, fields := plan.modelOwnership()
	apis := g.collectSchemaAPIsWithModels(&semantic.Result{Files: files}, enums, owners, fields, models)
	for _, api := range apis {
		if _, exists := plan.Catalog.APIs[api.name]; exists {
			return fmt.Errorf("duplicate wire method %s", api.name)
		}
		method, err := api.wireMethod()
		if err != nil {
			return err
		}
		plan.Catalog.APIs[api.name] = method
	}
	if len(apis) == 0 {
		return nil
	}
	if plan.firstRoutes == nil {
		plan.firstRoutes = apis
		return nil
	}
	if plan.modules == nil {
		plan.modules = make(map[string][]schemaAPIInfo)
	}
	plan.modules[apis[0].moduleName] = apis
	return nil
}

func (api schemaAPIInfo) wireMethod() (*wire.Method, error) {
	m := &wire.Method{Service: api.moduleName, Access: "public", Mode: "unary", Result: wire.TypeName(api.returnType), Params: make(map[string]wire.Field, len(api.params))}
	if api.internal {
		m.Access = "internal"
	}
	if api.paginated {
		m.Mode = "page"
	}
	if api.stream {
		m.Mode = "stream"
		if hasDirective(api.directives, "native") {
			m.Mode = "nativeStream"
		}
	}
	var options wire.FieldOptionsBuffer
	for i, p := range api.params {
		if _, ok := m.Params[p.Name]; ok {
			return nil, fmt.Errorf("duplicate wire parameter %s.%s", api.name, p.Name)
		}
		missing, err := api.wireMissing(p)
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", api.name, p.Name, err)
		}
		m.Params[p.Name] = wire.Field{Type: wire.TypeName(p.Type), FieldOptions: options.Copy(wire.FieldOptions{Missing: missing}, len(api.params)-i)}
	}
	if q := api.query; q != nil {
		if len(q.Filters) > 0 {
			m.Filters = make(map[string][]string, len(q.Filters))
		}
		for _, f := range q.Filters {
			m.Filters[f.Field] = sortedWireValues(f.Operators)
		}
		m.Sorters = sortedWireValues(q.Sorters)
	}
	return m, nil
}

func (api schemaAPIInfo) wireMissing(p *ast.ParamDecl) (wire.Missing, error) {
	switch {
	case api.paginated && p.Name == "page":
		return wire.IntegerDefault(1), nil
	case api.paginated && p.Name == "pageSize":
		return wire.IntegerDefault(api.defaultPageSize), nil
	case api.crud == "update" && api.optionalParams[p.Name]:
		return wire.Missing{Policy: wire.Preserve}, nil
	case p.Default != nil:
		return wireDefault(p.Type, p.Default)
	case api.crud == "create" && api.optionalParams[p.Name]:
		return wire.Missing{Policy: wire.Database}, nil
	case api.optionalParams[p.Name]:
		return wire.Missing{Policy: wire.UseNull}, nil
	default:
		return wire.Missing{}, nil
	}
}

func wireDefault(ref *ast.TypeRef, expr ast.Expr) (wire.Missing, error) {
	value, err := columnDefault(&ast.FieldDecl{Type: ref, Default: expr})
	if err != nil {
		return wire.Missing{}, err
	}
	var text string
	switch value.Kind {
	case lux.DefaultNull, lux.DefaultJSONNull:
		text = "null"
	case lux.DefaultString:
		text = strconv.Quote(value.Text)
	case lux.DefaultInt, lux.DefaultDuration:
		text = strconv.FormatInt(value.Int, 10)
	case lux.DefaultFloat:
		text = strconv.FormatFloat(value.Float, 'g', -1, 64)
	case lux.DefaultBoolean:
		text = strconv.FormatBool(value.Bool)
	}
	return wire.Missing{Default: text}, nil
}
func sortedWireValues(values []string) []string {
	result := slices.Clone(values)
	slices.Sort(result)
	return result
}

// Public and internal routes are checked against the actual compiled modules,
// including implicit loaders that never appear in a client schema.
func (plan *WirePlan) CheckModules(modules map[string]*GenerateResult, ids StableIDs) error {
	count := 0
	for service, generated := range modules {
		if generated == nil {
			return fmt.Errorf("missing compiled output for service %s", service)
		}
		for name, emitted := range generated.rpcMethods {
			declared := plan.Catalog.APIs[name]
			if declared == nil || emitted.name != name || emitted.module != service || declared.Service != service || emitted.id <= 0 || emitted.id != ids.APIs[name] {
				return fmt.Errorf("generated route %s.%s disagrees with luxo.lock", service, name)
			}
			if emitted.handlers != 1 {
				return fmt.Errorf("%s.%s has %d handler registrations, expected one; check the API body, @native or inferred operation", service, name, emitted.handlers)
			}
			count++
		}
	}
	if count != len(plan.Catalog.APIs) || count != len(ids.APIs) {
		return fmt.Errorf("compiled %d routes, expected %d declared and %d locked", count, len(plan.Catalog.APIs), len(ids.APIs))
	}
	return nil
}

func (g *GeneratorContext) collectWireObjects(c *wire.Catalog, file *ast.File, module string, enums map[string]bool) error {
	for _, decl := range file.Enums {
		if _, exists := c.Enums[decl.Name]; exists {
			return fmt.Errorf("duplicate wire enum %s", decl.Name)
		}
		c.Enums[decl.Name] = sortedWireValues(decl.Values)
	}
	for _, model := range file.Models {
		if c.Models[model.Name] != nil {
			return fmt.Errorf("duplicate wire model %s", model.Name)
		}
		obj := &wire.Object{Service: module, Fields: make(map[string]wire.Field, len(model.Fields))}
		if err := g.addWireFields(obj, model, model.Fields, "", enums); err != nil {
			return err
		}
		c.Models[model.Name] = obj
	}
	for _, typ := range file.Types {
		if c.Types[typ.Name] != nil {
			return fmt.Errorf("duplicate wire type %s", typ.Name)
		}
		obj := &wire.Object{Service: module, Fields: make(map[string]wire.Field, len(typ.Fields))}
		if err := g.addWireFields(obj, &ast.ModelDecl{Name: typ.Name}, typ.Fields, "", enums); err != nil {
			return err
		}
		c.Types[typ.Name] = obj
	}
	for _, decl := range file.Sealeds {
		if err := addWireSealed(c.Types, module, decl); err != nil {
			return err
		}
	}
	for _, e := range file.Events {
		if c.Events[e.Name] != nil {
			return fmt.Errorf("duplicate wire event %s", e.Name)
		}
		o, err := wireParams(module, "", e.Params)
		if err != nil {
			return fmt.Errorf("%s: %w", e.Name, err)
		}
		c.Events[e.Name] = o
	}
	return nil
}

func addWireSealed(types map[string]*wire.Object, module string, decl *ast.SealedDecl) error {
	if types[decl.Name] != nil {
		return fmt.Errorf("duplicate wire type %s", decl.Name)
	}
	variants := make(map[string]wire.Field, len(decl.Variants))
	for _, v := range decl.Variants {
		name := decl.Name + "." + v.Name
		if types[name] != nil {
			return fmt.Errorf("duplicate sealed variant %s", name)
		}
		variants[v.Name] = wire.Field{Type: name}
		o, err := wireParams(module, "sealedVariant", v.Fields)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		types[name] = o
	}
	types[decl.Name] = &wire.Object{Service: module, Kind: "sealed", Fields: variants}
	return nil
}

func wireParams(module, kind string, params []*ast.ParamDecl) (*wire.Object, error) {
	o := &wire.Object{Service: module, Kind: kind, Fields: make(map[string]wire.Field, len(params))}
	var options wire.FieldOptionsBuffer
	for i, p := range params {
		if _, ok := o.Fields[p.Name]; ok {
			return nil, fmt.Errorf("duplicate payload parameter %s", p.Name)
		}
		field := wire.Field{Type: wire.TypeName(p.Type)}
		if p.Default != nil {
			missing, err := wireDefault(p.Type, p.Default)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", p.Name, err)
			}
			field.FieldOptions = options.Copy(wire.FieldOptions{Missing: missing}, len(params)-i)
		}
		o.Fields[p.Name] = field
	}
	return o, nil
}

func (g *GeneratorContext) collectWireExtensions(c *wire.Catalog, file *ast.File, enums map[string]bool) error {
	module := moduleNameFromFile(file.Name)
	for _, extension := range file.Extends {
		obj := c.Models[extension.Name]
		if obj == nil {
			return fmt.Errorf("extension %s has no owning model", extension.Name)
		}
		model := g.modelDeclarations[extension.Name]
		if obj.Service == module {
			if err := validateLocalExtension(model, extension); err != nil {
				return err
			}
			continue
		}
		if err := g.addWireFields(obj, model, extension.Fields, module, enums); err != nil {
			return err
		}
	}
	return nil
}

func (g *GeneratorContext) addWireFields(o *wire.Object, model *ast.ModelDecl, fields []*ast.FieldDecl, source string, enums map[string]bool) error {
	var options wire.FieldOptionsBuffer
	isModel := g.isModelReference(model.Name)
	for i, f := range fields {
		if f.Type == nil {
			continue
		}
		if existing, ok := o.Fields[f.Name]; ok {
			// An imported projection can repeat an owned field. It cannot replace
			// its definition or claim another extension's slot.
			if source != "" && existing.Source() == "" && existing.Type == wire.TypeName(f.Type) {
				continue
			}
			return fmt.Errorf("conflicting wire field %s.%s", model.Name, f.Name)
		}
		// Field roles and missing-value policies both depend on this classification.
		relation := isModel && isRelationField(f, enums)
		field := wire.FieldOptions{Source: source}
		switch {
		case hasDirective(f.Directives, "hidden"):
			field.Access = wire.Hidden
		case hasDirective(f.Directives, "internal"):
			field.Access = wire.Internal
		case hasDirective(f.Directives, "visible"):
			field.Access = wire.Conditional
		}
		switch {
		case hasDirective(f.Directives, "id"):
			field.Role = wire.Key
		case f.Computed != nil:
			field.Role = wire.Computed
		case relation:
			field.Role = wire.Relation
		}
		defaulted := hasObjectDefault(f)
		switch {
		case defaulted && g.defaultInputMode(model) == inputFieldDefaulted:
			missing, err := wireDefault(f.Type, f.Default)
			if err != nil {
				return fmt.Errorf("%s.%s: %w", model.Name, f.Name, err)
			}
			field.Missing = missing
		case defaulted || relation || (isModel && unloadedColumn(model, f)):
			field.Missing.Policy = wire.Unloaded
		}
		o.Fields[f.Name] = wire.Field{Type: wire.TypeName(f.Type), FieldOptions: options.Copy(field, len(fields)-i)}
	}
	return nil
}

// NewGenerator binds the project's route declarations to one numbered snapshot.
func (plan *WirePlan) NewGenerator(ids StableIDs, driver DBDriver, modulePath string) (*GeneratorContext, error) {
	var events EventContext
	if plan.events != nil {
		events = *plan.events
	}
	if modulePath != "" {
		events.ModulePath = modulePath + "/service"
		events.SharedEnumPackage = modulePath + "/internal/luxotypes"
	}
	g, err := NewGenerator(GeneratorConfig{Driver: driver, IDs: ids, Events: &events})
	if err != nil {
		return nil, err
	}
	g.wirePlan = plan
	return g, nil
}

func (plan *WirePlan) routes(files []*ast.File) []schemaAPIInfo {
	if len(files) == 0 {
		return nil
	}
	first := moduleNameFromFile(files[0].Name)
	all := plan.moduleRoutes(first)
	var seen map[string]bool
	for _, file := range files[1:] {
		module := moduleNameFromFile(file.Name)
		routes := plan.moduleRoutes(module)
		if module == first || seen[module] || len(routes) == 0 {
			continue
		}
		if seen == nil {
			seen = make(map[string]bool)
			combined := make([]schemaAPIInfo, len(all), max(len(all), len(plan.Catalog.APIs)))
			copy(combined, all)
			all = combined
		}
		seen[module] = true
		all = append(all, routes...)
	}
	return all
}

func (plan *WirePlan) moduleRoutes(module string) []schemaAPIInfo {
	if len(plan.firstRoutes) > 0 && module == plan.firstRoutes[0].moduleName {
		return plan.firstRoutes
	}
	return plan.modules[module]
}
