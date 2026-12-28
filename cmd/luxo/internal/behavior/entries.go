package behavior

import (
	"maps"
	"slices"
	"strconv"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/ast"
)

type queryBinding struct {
	query *inferred.InferredAPI
	model *ast.ModelDecl
}

// Match handler generation. A model in another service can have the same
// name as a local plural or the prefix before By in a local CRUD route.
func (b *builder) bindQueries(files []*ast.File) {
	for _, api := range b.handlers {
		if inferred.IsNameDerivedDeclaration(api) {
			b.queries = make(map[*ast.ApiDecl]queryBinding)
			break
		}
	}
	if b.queries == nil {
		return
	}
	groups := make(map[string][]*ast.File)
	for _, file := range files {
		module := moduleName(file.Name)
		groups[module] = append(groups[module], file)
	}
	for _, group := range groups {
		models := b.models
		if len(groups) > 1 {
			models = inferred.ModelsForAPIs(group)
		}
		for _, file := range group {
			for _, api := range file.APIs {
				if !inferred.IsNameDerivedDeclaration(api) {
					continue
				}
				if query := inferred.Parse(api.Name, models); query != nil && query.CRUDListModel(api, models) == nil {
					b.queries[api] = queryBinding{query: query, model: models[query.ModelName]}
				}
			}
		}
	}
}

func (b *builder) api(module string, a *ast.ApiDecl) {
	binding := b.queries[a]
	if binding.query == nil && inferred.IsNameDerivedDeclaration(a) {
		return // A bodyless declaration on an existing CRUD route.
	}
	n := b.add("api:"+module+"/"+a.Name, a.Pos)
	n.Entry = true
	w := b.walk(n, module)
	w.api = a
	w.bindParams(a.Params)
	w.requestDefaults(a.Params)
	w.planPagination(a)
	w.body(a.Directives, a.Body)
	w.analyzedRelationLoads(a.Body, a.ReturnType, true)
	if inferredCall := binding.query; inferredCall != nil {
		n.Origin = "inferred"
		model := inferredCall.ModelName
		inherited := directive(a.Directives, "auth") == nil
		if inherited {
			if auth := directive(binding.model.Directives, "auth"); auth != nil {
				w.policy(auth, "")
			} else if withAuth := directive(binding.model.Directives, "withAuth"); withAuth != nil {
				var subject string
				if b.models[withAuth.AuthSubject] != nil {
					subject = b.modelID(withAuth.AuthSubject)
				}
				w.policy(withAuth, subject)
			}
		}
		n.add("query", b.modelID(model), inferredCall.Action, a.Pos)
		for _, group := range inferredCall.Groups {
			if len(inferredCall.Groups) > 1 {
				w.within = w.step("predicate-group", "", "or", a.Pos) + 1
			}
			for _, condition := range group.Clauses {
				w.step("filter", b.fieldID(model, condition.Field), condition.Op, a.Pos)
			}
			w.within = 0
		}
		ordered := w.recordQueryOrder(model, inferredCall.Action, nil, a.Pos)
		w.applyScopes(model, ordered, a.Pos)
		if inferredCall.OrderBy != "" {
			n.add("order", b.fieldID(model, inferredCall.OrderBy), orderDirection(inferredCall.OrderDesc), a.Pos)
		}
		if inferredCall.TopN > 0 {
			n.add("limit", b.modelID(model), strconv.Itoa(inferredCall.TopN), a.Pos)
		} else if inferredCall.Action == "list" {
			n.add("pagination", b.modelID(model), databasePagination, a.Pos)
		}
		w.generatedQueryEffects(binding.model, inferredCall.Action, nil, a.Pos)
		w.generatedRelationLoads(model, inferredCall.Action, a.Pos)
		if inherited {
			w.generatedOwnership(binding.model, inferredCall.Action, nil)
		}
	}
	b.projection(n, b.catalog.APIs[a.Name], a.Body, a.Pos)
}

func (b *builder) crud(m *ast.ModelDecl, op, name string, method *wire.Method, api *ast.ApiDecl) {
	pos := m.Pos
	if api != nil {
		pos = api.Pos
	}
	module := b.owners[m.Name]
	n := b.add("api:"+module+"/"+name, pos)
	n.Origin = m.Name + " @crud"
	n.Entry = true
	w := b.walk(n, module)
	w.directives(m.Directives)
	if api != nil {
		w.directives(api.Directives)
	}
	n.add("query", b.modelID(m.Name), op, m.Pos)
	if op == "list" {
		// The wire method lists fields a request may use, without fixing its clauses.
		for _, name := range slices.Sorted(maps.Keys(method.Filters)) {
			n.add("filter", b.fieldID(m.Name, name), "if requested", pos)
		}
		for _, name := range method.Sorters {
			n.add("order", b.fieldID(m.Name, name), "if requested", pos)
		}
		n.add("pagination", b.modelID(m.Name), databasePagination, pos)
	}
	w.generatedQueryEffects(m, op, nil, m.Pos)
	w.generatedRelationLoads(m.Name, op, m.Pos)
	w.generatedOwnership(m, op, method.Params)
	if op != "create" && op != "list" {
		n.add("filter", b.fieldID(m.Name, inferred.PrimaryKeyName(m)), "id", m.Pos)
	}
	if op == "create" || op == "update" {
		kind := "create"
		if op == "update" {
			kind = "write"
		}
		for _, f := range m.Fields {
			if _, ok := method.Params[f.Name]; ok && !(op == "update" && f.Name == "id") {
				step := w.step(kind, b.fieldID(m.Name, f.Name), f.Name, f.Pos)
				w.fieldPreparation(m.Name, f, nil, step)
			}
		}
	}
	b.projection(n, method, nil, pos)
}
