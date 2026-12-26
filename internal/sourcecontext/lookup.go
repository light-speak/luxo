// Package sourcecontext reports explicit field references in checked Luxo source.
package sourcecontext

import (
	"cmp"
	"slices"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

// Usage describes direct source sites and public APIs that can reach them.
// Incomplete means source alone could not account for all possible accesses.
type Usage struct {
	Sites      []Site
	Entries    []string
	Incomplete bool
}

// Site identifies an explicit field use. Named labels use the position of their
// argument's value because the AST does not retain a separate label position.
type Site struct {
	File     string
	Position token.Position `json:"-"`
	Subject  string
	Kind     string
	Named    bool
}

// Lookup uses nominal type and field declarations from a successful analysis.
// It has no runtime policy: a write denotes an assignment, initializer, or SQL
// setter in source, and an entry denotes possible reachability along local calls.
// Native code, raw SQL, declaration-level scopes, unresolved query forms, and
// conflicting field metadata limit coverage. Implicit CRUD and wire dependencies
// are outside this analysis.
func Lookup(result *semantic.Result, module, owner, field string) Usage {
	if result == nil || len(result.Errors) != 0 {
		return Usage{Incomplete: true}
	}
	decl := result.Types[owner]
	if decl == nil || (decl.Kind != semantic.TypeModel && decl.Kind != semantic.TypeCustom) ||
		semantic.FileToModule(decl.Pos.File).Name != module {
		return Usage{}
	}
	target := decl.LookupField(field)
	if target == nil || target.IsMethod {
		return Usage{}
	}
	a := analysis{result: result, owner: decl, field: target}
	nodes := a.index(result.Files)
	for i := range nodes {
		a.scan(&nodes[i])
	}
	a.usage.Entries = reachableEntries(nodes)
	slices.SortFunc(a.usage.Sites, compareSites)
	a.usage.Sites = slices.CompactFunc(a.usage.Sites, func(left, right Site) bool { return compareSites(left, right) == 0 })
	return a.usage
}

type callable struct {
	module, name    string
	body            *ast.Block
	public, matched bool
	callers         []*callable
}

type callableKey struct{ module, name string }

type analysis struct {
	result *semantic.Result
	owner  *semantic.ResolvedType
	field  *semantic.FieldInfo
	funcs  map[callableKey]*callable
	usage  Usage
}

func (a *analysis) index(files []*ast.File) []callable {
	var size int
	for _, file := range files {
		size += len(file.Functions) + len(file.APIs) + len(file.Listeners)
	}
	// Fixed capacity keeps indexed function addresses valid across appends.
	nodes := make([]callable, 0, size)
	a.funcs = make(map[callableKey]*callable)
	relationSites := a.canReferenceRelation()
	for _, file := range files {
		module := semantic.FileToModule(file.Name).Name
		for _, fn := range file.Functions {
			a.usage.Incomplete = a.usage.Incomplete || hasDirective(fn.Directives, "native")
			nodes = append(nodes, callable{module: module, name: fn.Name, body: fn.Body})
			a.funcs[callableKey{module, fn.Name}] = &nodes[len(nodes)-1]
		}
		for _, api := range file.APIs {
			a.usage.Incomplete = a.usage.Incomplete || hasDirective(api.Directives, "native")
			nodes = append(nodes, callable{module: module, name: api.Name, body: api.Body, public: !hasDirective(api.Directives, "internal")})
		}
		for _, listener := range file.Listeners {
			a.usage.Incomplete = a.usage.Incomplete || listener.Native
			nodes = append(nodes, callable{module: module, name: "on " + listener.EventName, body: listener.Body})
		}
		for _, model := range file.Models {
			if len(model.Scopes) != 0 && a.hasField(a.result.Types[model.Name]) {
				a.usage.Incomplete = true
			}
			a.scanModelKeys(module, model)
			if relationSites {
				a.scanRelationFields(module, model.Name, model.Fields, false)
			}
		}
		if relationSites {
			for _, extension := range file.Extends {
				a.scanRelationFields(module, extension.Name, extension.Fields, true)
			}
		}
	}
	return nodes
}

func hasDirective(directives []*ast.Directive, name string) bool {
	for _, directive := range directives {
		if directive.Name == name {
			return true
		}
	}
	return false
}

func (a *analysis) functionCall(name *ast.Ident, caller *callable) bool {
	symbol := a.result.Scope.LookupReadOnly(name.Name)
	if symbol == nil || symbol.Kind != semantic.SymFn {
		return false
	}
	callee := a.funcs[callableKey{caller.module, name.Name}]
	if callee == nil {
		callee = a.funcs[callableKey{"common", name.Name}]
	}
	if callee == nil {
		a.usage.Incomplete = true
		return true
	}
	callee.callers = append(callee.callers, caller)
	return true
}

func reachableEntries(nodes []callable) []string {
	var entries []string
	var pending []*callable
	for i := range nodes {
		if nodes[i].matched {
			pending = append(pending, &nodes[i])
		}
	}
	for index := 0; index < len(pending); index++ {
		node := pending[index]
		if node.public {
			entries = append(entries, subject(node))
		}
		for _, caller := range node.callers {
			if !caller.matched {
				caller.matched = true
				pending = append(pending, caller)
			}
		}
	}
	slices.Sort(entries)
	return slices.Compact(entries)
}

func subject(node *callable) string { return node.module + "." + node.name }

func (a *analysis) site(node *callable, position token.Position, kind string, named bool) {
	node.matched = true
	a.usage.Sites = append(a.usage.Sites, Site{File: position.File, Position: position, Subject: subject(node), Kind: kind, Named: named})
}

func compareSites(left, right Site) int {
	if order := cmp.Compare(left.File, right.File); order != 0 {
		return order
	}
	if order := cmp.Compare(left.Position.Offset, right.Position.Offset); order != 0 {
		return order
	}
	if order := cmp.Compare(left.Subject, right.Subject); order != 0 {
		return order
	}
	if order := cmp.Compare(left.Kind, right.Kind); order != 0 {
		return order
	}
	if left.Named == right.Named {
		return 0
	}
	if left.Named {
		return 1
	}
	return -1
}
