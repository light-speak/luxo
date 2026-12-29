package behavior

import (
	"slices"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
)

// Build consumes the checked tree, including the types on expressions. The
// effective wire catalog determines which generated entry points really exist.
func Build(result *semantic.Result, catalog wire.Catalog) *Graph {
	files := inferred.MergeModuleExtensions(inferred.ExpandedFiles(result.Files), moduleName)
	b := builder{
		Graph: &Graph{nodes: make(map[string]*Node)}, catalog: catalog, result: result, types: result.Types,
		models: inferred.Models(files), functions: map[string]string{}, events: map[string]string{},
		handlers: map[string]*ast.ApiDecl{}, owners: map[string]string{}, globals: map[string]string{}, files: files,
	}
	for _, file := range files {
		b.declare(file)
	}
	b.bindQueries(files)
	for _, file := range files {
		b.inspect(file)
	}
	b.projections()
	return b.Graph
}

type builder struct {
	*Graph
	catalog                            wire.Catalog
	result                             *semantic.Result
	models                             map[string]*ast.ModelDecl
	types                              map[string]*semantic.ResolvedType
	files                              []*ast.File
	functions, events, owners, globals map[string]string
	functionViews                      map[string]*moduleFunctions
	functionDefaults                   map[string][]*ast.ParamDecl
	handlers                           map[string]*ast.ApiDecl
	queries                            map[*ast.ApiDecl]queryBinding
	extensions                         map[projectionSource]*ast.ExtendDecl
	projectionRoots                    map[projectionContext]struct{}
	responseTypes                      map[string]*ast.TypeDecl
	sealedResponses                    map[string]sealedResponse
	indexedCompiledTypes               bool
	hasSoft                            bool
	hasAggregates                      bool
}

func moduleName(path string) string { return semantic.FileToModule(path).Name }

func directive(ds []*ast.Directive, name string) *ast.Directive {
	for _, d := range ds {
		if d.Name == name {
			return d
		}
	}
	return nil
}

func (b *builder) declare(f *ast.File) {
	module := moduleName(f.Name)
	prefix := module + "/"
	for _, model := range f.Models {
		b.owners[model.Name] = module
		b.hasSoft = b.hasSoft || directive(model.Directives, "soft") != nil
		b.hasAggregates = b.hasAggregates || slices.ContainsFunc(model.Fields, func(field *ast.FieldDecl) bool {
			return field.Computed != nil
		})
	}
	b.indexResponseTypes(f)
	b.indexSealedResponses(f.Sealeds)
	for _, extend := range f.Extends {
		if b.extensions == nil {
			b.extensions = make(map[projectionSource]*ast.ExtendDecl)
		}
		b.extensions[projectionSource{module, extend.Name}] = extend
	}
	for _, fn := range f.Functions {
		kind := "fn:"
		if directive(fn.Directives, "service") != nil {
			kind = "service:"
		}
		id := kind + prefix + fn.Name
		b.functions[prefix+fn.Name] = id
		if kind == "fn:" {
			b.indexFunctionDefaults(id, fn.Params)
		}
	}
	for _, decl := range f.Errors {
		b.declareError(decl)
	}
	for _, api := range f.APIs {
		b.handlers[api.Name] = api
	}
	for _, e := range f.Events {
		n := b.add("event:"+prefix+e.Name, e.Pos)
		b.events[e.Name] = n.ID
	}
	for _, g := range f.Globals {
		b.globals[prefix+g.Name] = "global:" + prefix + g.Name
	}
}

func (b *builder) indexResponseTypes(file *ast.File) {
	if len(file.Types) != 0 && b.responseTypes == nil {
		b.responseTypes = make(map[string]*ast.TypeDecl)
	}
	for _, decl := range file.Types {
		b.responseTypes[decl.Name] = decl
	}
}

func (b *builder) responseType(name string) *ast.TypeDecl {
	decl := b.responseTypes[name]
	if decl != nil || b.indexedCompiledTypes || !b.result.RequiresTypeCompilation() {
		return decl
	}
	b.indexedCompiledTypes = true
	// Keep the graph on the checked source AST. Only the value type
	// declarations have to match the concrete types in the wire catalog.
	if view, err := semantic.CompilationView(b.result); err == nil {
		for _, file := range view.Files {
			b.indexResponseTypes(file)
		}
	}
	return b.responseTypes[name]
}

func (b *builder) inspect(f *ast.File) {
	module := moduleName(f.Name)
	prefix := module + "/"
	for _, model := range f.Models {
		b.model(model)
	}
	for _, extend := range f.Extends {
		model := b.models[extend.Name]
		fields := b.catalog.Models[extend.Name].Fields
		for _, field := range extend.Fields {
			if fields[field.Name].Source() == module {
				b.modelField(model, field)
			}
		}
	}
	for _, g := range f.Globals {
		n := b.add(b.globals[prefix+g.Name], g.Pos)
		b.walk(n, module).statement(g)
	}
	for _, fn := range f.Functions {
		n := b.add(b.functions[prefix+fn.Name], fn.Pos)
		n.Entry = strings.HasPrefix(n.ID, "service:")
		w := b.walk(n, module)
		w.bindParams(fn.Params)
		if n.Entry {
			w.requestDefaults(fn.Params)
		}
		w.body(fn.Directives, fn.Body)
		w.analyzedRelationLoads(fn.Body, fn.ReturnType, n.Entry, fn.Params...)
		if n.Entry {
			b.projection(n, b.catalog.APIs["svc:"+fn.Name], nil, fn.Pos)
		}
	}
	for _, api := range f.APIs {
		b.api(module, api)
	}
	for _, on := range f.Listeners {
		b.listener(module, on)
	}
}

func (b *builder) listener(module string, on *ast.OnDecl) {
	base := "listener:" + module + "/on:" + on.EventName
	id := base
	for i := 2; b.nodes[id] != nil; i++ {
		id = base + "#" + strconv.Itoa(i)
	}
	n := b.add(id, on.Pos)
	event := b.nodes[b.events[on.EventName]]
	event.add("dispatch", id, strings.Join(on.Params, ", "), on.Pos)
	if on.Broadcast {
		n.add("broadcast", "", "", on.Pos)
	}
	if on.Native {
		n.add("unknown", "", "native listener", on.Pos)
		return
	}
	w := b.walk(n, module)
	w.bind(on.Params...)
	if len(on.Params) == 0 {
		w.bind("it")
	}
	w.block(on.Body)
	w.analyzedRelationLoads(on.Body, nil, false)
}

func (b *builder) walk(n *Node, module string) *walker {
	return &walker{builder: b, node: n, module: module}
}

func (b *builder) modelID(name string) string { return "model:" + b.owners[name] + "/" + name }
func (b *builder) fieldID(model, name string) string {
	return "field:" + b.owners[model] + "/" + model + "." + name
}

func (b *builder) model(m *ast.ModelDecl) {
	b.add(b.modelID(m.Name), m.Pos)
	for _, f := range m.Fields {
		b.modelField(m, f)
	}
	b.managedFields(m)
	for _, s := range m.Scopes {
		n := b.add(b.scopeID(m.Name, s.Name), s.Pos)
		b.walk(n, b.owners[m.Name]).scopeDefinition(m, s)
	}
	for _, op := range m.CRUDOperations() {
		name := ast.CRUDAPIName(m.Name, op)
		method := b.catalog.APIs[name]
		if method == nil {
			continue
		}
		api := b.handlers[name]
		if api != nil && (!inferred.IsNameDerivedDeclaration(api) || b.queries[api].query != nil) {
			continue
		}
		b.crud(m, op, name, method, api)
	}
}

func (b *builder) modelField(m *ast.ModelDecl, f *ast.FieldDecl) {
	n := b.add(b.fieldID(m.Name, f.Name), f.Pos)
	if f.Computed != nil {
		w := b.walk(n, b.owners[m.Name])
		w.body(f.Computed.Directives, f.Computed.Body)
		w.computedAggregates(m, f.Computed.Directives)
		return
	}
	target := b.models[f.Type.Name]
	if target == nil {
		if object := b.catalog.Models[m.Name]; object != nil && object.Fields[f.Name].Role() == wire.Relation {
			n.add("unknown", "", "missing relation target "+f.Type.Name, f.Pos)
		}
		return
	}
	if object := b.catalog.Models[m.Name]; object != nil {
		field := object.Fields[f.Name]
		n.privateRelation = field.Role() == wire.Relation && !emitsResponseField(field)
	}
	if via := directive(f.Directives, "via"); via != nil {
		first, second := via.ViaFields()
		n.add("relation", b.fieldID(m.Name, first), "via", via.Pos)
		for _, link := range m.Fields {
			if link.Name == first {
				n.add("relation", b.fieldID(link.Type.Name, second), "via", via.Pos)
				return
			}
		}
		n.add("unknown", "", "unresolved intermediate relation", via.Pos)
		return
	}
	if by := directive(f.Directives, "by"); by != nil {
		from, to := by.ByFields()
		n.add("relation", b.fieldID(m.Name, from.Name), "local", from.Pos)
		n.add("relation", b.fieldID(target.Name, to.Name), "remote", to.Pos)
		return
	}
	local, remote, _ := inferred.ImplicitRelationKeys(m, f, inferred.PrimaryKeyName(target))
	n.add("relation", b.fieldID(m.Name, local), "local", f.Pos)
	n.add("relation", b.fieldID(target.Name, remote), "remote", f.Pos)
}
