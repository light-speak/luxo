package compilerdiag

import (
	"maps"
	"slices"
	"strings"

	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/ast"
)

type contractImpact struct {
	before, after           wire.Catalog
	files                   []*ast.File
	baselineGraph, newGraph *contractGraph
}

type contractGraph struct {
	catalog wire.Catalog
	parents map[string][]string
	methods map[string][]string
	cache   map[string]contractReach
}

type contractReach struct {
	methods []string
	events  bool
}

func (i *contractImpact) affected(targets []contractTarget) ([]string, bool) {
	if len(targets) == 1 && targets[0].subject.kind == "api" {
		return []string{targets[0].subject.name}, false
	}
	names := make(map[string]struct{})
	incomplete := len(targets) != 1
	for _, target := range targets {
		subject := target.subject
		if i.baselineGraph == nil {
			i.baselineGraph = graphForContract(i.before)
		}
		incomplete = i.baselineGraph.addImpact(subject, names) || incomplete
		incomplete = i.current(subject, names) || incomplete
	}
	return slices.Sorted(maps.Keys(names)), incomplete || len(names) == 0
}

func (i *contractImpact) current(subject contractSubject, names map[string]struct{}) bool {
	if subject.kind == "api" {
		if i.after.APIs[subject.name] != nil {
			names[subject.name] = struct{}{}
		}
		return false
	}
	if i.newGraph == nil {
		i.newGraph = graphForContract(i.after)
		i.newGraph.addDeclaredStreams(i.files)
	}
	return i.newGraph.addImpact(subject, names)
}

func (g *contractGraph) addDeclaredStreams(files []*ast.File) {
	for _, file := range files {
		for _, api := range file.APIs {
			if method := g.catalog.APIs[api.Name]; method == nil || method.Mode != "stream" {
				continue
			}
			for _, directive := range api.Directives {
				if directive.Name != "stream" || len(directive.Args) == 0 {
					continue
				}
				if event, ok := directive.Args[0].Value.(*ast.Ident); ok && g.catalog.Events[event.Name] != nil {
					g.methods[event.Name] = append(g.methods[event.Name], api.Name)
				}
			}
		}
	}
}

func graphForContract(catalog wire.Catalog) *contractGraph {
	graph := &contractGraph{catalog: catalog, parents: make(map[string][]string), methods: make(map[string][]string), cache: make(map[string]contractReach)}
	for _, objects := range []map[string]*wire.Object{catalog.Models, catalog.Types, catalog.Events} {
		for name, object := range objects {
			for _, field := range object.Fields {
				if contractExposed(field) {
					appendContractEdge(graph.parents, graph, field.Type, name)
				}
			}
		}
	}
	for name, method := range catalog.APIs {
		appendContractEdge(graph.methods, graph, method.Result, name)
		for _, field := range method.Params {
			appendContractEdge(graph.methods, graph, field.Type, name)
		}
	}
	return graph
}

func appendContractEdge(edges map[string][]string, graph *contractGraph, raw, dependent string) {
	name := raw
	for {
		unwrapped := strings.TrimSuffix(name, "?")
		if len(unwrapped) >= 2 && unwrapped[0] == '[' && unwrapped[len(unwrapped)-1] == ']' {
			unwrapped = unwrapped[1 : len(unwrapped)-1]
		}
		if unwrapped == name {
			break
		}
		name = unwrapped
	}
	if graph.catalog.Models[name] != nil || graph.catalog.Types[name] != nil || graph.catalog.Events[name] != nil || graph.catalog.Enums[name] != nil {
		edges[name] = append(edges[name], dependent)
	}
}

func (g *contractGraph) addImpact(subject contractSubject, output map[string]struct{}) bool {
	switch subject.kind {
	case "api":
		if g.catalog.APIs[subject.name] != nil {
			output[subject.name] = struct{}{}
		}
		return false
	case "enum":
		if g.catalog.Enums[subject.name] == nil {
			return false
		}
	default:
		object := contractObject(g.catalog, subject)
		if object == nil || object.Service == "" {
			return false
		}
		if subject.member != "" {
			field, present := object.Fields[subject.member]
			if !present || !contractExposed(field) {
				return false
			}
		}
	}
	result := g.reach(subject.name)
	for _, method := range result.methods {
		output[method] = struct{}{}
	}
	return result.events
}

func contractExposed(field wire.Field) bool {
	return field.Access() != wire.Hidden && field.Access() != wire.Internal
}

func contractObject(catalog wire.Catalog, subject contractSubject) *wire.Object {
	switch subject.kind {
	case "model":
		return catalog.Models[subject.name]
	case "type":
		return catalog.Types[subject.name]
	case "event":
		return catalog.Events[subject.name]
	default:
		return nil
	}
}

func (g *contractGraph) reach(name string) contractReach {
	if result, ok := g.cache[name]; ok {
		return result
	}
	nodes := []string{name}
	seen := map[string]bool{name: true}
	methods := make(map[string]struct{})
	events := false
	for index := 0; index < len(nodes); index++ {
		current := nodes[index]
		events = events || g.catalog.Events[current] != nil
		for _, method := range g.methods[current] {
			methods[method] = struct{}{}
		}
		for _, parent := range g.parents[current] {
			if !seen[parent] {
				seen[parent] = true
				nodes = append(nodes, parent)
			}
		}
	}
	result := contractReach{methods: slices.Sorted(maps.Keys(methods)), events: events}
	g.cache[name] = result
	return result
}

func contractField(catalog wire.Catalog, subject contractSubject) wire.Field {
	if subject.kind == "api" {
		if method := catalog.APIs[subject.name]; method != nil {
			return method.Params[subject.member]
		}
	} else if object := contractObject(catalog, subject); object != nil {
		return object.Fields[subject.member]
	}
	return wire.Field{}
}
