package codegen

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
)

// A native call may choose either of several relations of the same type.
// Keep their common suffix once, even when that suffix branches again.
type nativeBranches struct {
	models map[string]*ast.ModelDecl
	edges  []nativeBranch
}

type nativeBranch struct {
	prefix []string
	names  []string
	child  *loadDemand
}

func (d *loadDemand) branches() *nativeBranches {
	if d.mapping == nil {
		return nil
	}
	return d.mapping.branches
}

func (d *loadDemand) addBranch(edge nativeBranch, models map[string]*ast.ModelDecl) {
	if d.mapping == nil {
		d.mapping = &loadSelectionMapping{}
	}
	if d.mapping.branches == nil {
		d.mapping.branches = &nativeBranches{models: models}
	}
	b := d.mapping.branches
	b.edges = append(b.edges, edge)
}

func (d *loadDemand) includeBranches(source *loadDemand, prefix []string) {
	if branches := source.branches(); branches != nil {
		for _, edge := range branches.edges {
			if len(prefix) > 0 {
				edge.prefix = append(slices.Clone(prefix), edge.prefix...)
			}
			d.addBranch(edge, branches.models)
		}
	}
}

// Build an immutable selection graph. An ordinary read below one edge
// may add columns there, but must not change the sibling's shared suffix.
type nativeSelection struct {
	fields map[string]*nativeSelection
}

type nativeSelectionBuilder struct {
	plans  map[*loadDemand]*nativeSelection
	unions map[[2]*nativeSelection]*nativeSelection
}

func (b *nativeSelectionBuilder) join(left, right *nativeSelection) *nativeSelection {
	if left == nil || left == right {
		return right
	}
	key := [2]*nativeSelection{left, right}
	if node := b.unions[key]; node != nil {
		return node
	}
	node := &nativeSelection{fields: maps.Clone(left.fields)}
	for name, child := range right.fields {
		node.fields[name] = b.join(node.fields[name], child)
	}
	b.unions[key] = node
	return node
}

func (b *nativeSelectionBuilder) build(paths [][]string, branches *nativeBranches) *nativeSelection {
	root := &nativeSelection{fields: make(map[string]*nativeSelection)}
	for _, path := range paths {
		node := root
		for _, name := range path {
			next := node.fields[name]
			if next == nil {
				next = &nativeSelection{fields: make(map[string]*nativeSelection)}
				node.fields[name] = next
			}
			node = next
		}
	}
	if branches != nil {
		for _, edge := range branches.edges {
			child, exists := b.plans[edge.child]
			if !exists {
				paths := append(slices.Clone(edge.child.paths), relationBusinessPaths(edge.child, branches.models)...)
				child = b.build(paths, edge.child.branches())
				b.plans[edge.child] = child
			}
			if len(child.fields) == 0 {
				continue
			}
			link := child
			if len(edge.names) > 0 {
				link = &nativeSelection{fields: make(map[string]*nativeSelection, len(edge.names))}
				for _, name := range edge.names {
					link.fields[name] = child
				}
			}
			for _, name := range slices.Backward(edge.prefix) {
				link = &nativeSelection{fields: map[string]*nativeSelection{name: link}}
			}
			root = b.join(root, link)
		}
	}
	return root
}

func nativeSelectionGraph(paths [][]string, branches *nativeBranches) *nativeSelection {
	b := nativeSelectionBuilder{plans: make(map[*loadDemand]*nativeSelection), unions: make(map[[2]*nativeSelection]*nativeSelection)}
	return b.build(paths, branches)
}

type nativeSelectionWriter struct {
	code     strings.Builder
	names    map[*nativeSelection]string
	literals map[string]string
}

func compileNativeSelection(paths [][]string, branches *nativeBranches) string {
	w := nativeSelectionWriter{names: make(map[*nativeSelection]string), literals: make(map[string]string)}
	w.code.WriteString("func() []*selection.Field {\n")
	root := w.emit(nativeSelectionGraph(paths, branches))
	w.code.WriteString("return ")
	w.code.WriteString(root)
	w.code.WriteString("\n}()")
	return w.code.String()
}

// Intern identical layouts across independent inputs but never coalesce
// their origins during analysis. Emit children before their parents.
func (w *nativeSelectionWriter) emit(node *nativeSelection) string {
	if name, ok := w.names[node]; ok {
		return name
	}
	var body strings.Builder
	for _, field := range slices.Sorted(maps.Keys(node.fields)) {
		body.WriteString("{Name: ")
		body.WriteString(strconv.Quote(field))
		child := node.fields[field]
		if len(child.fields) != 0 {
			body.WriteString(", Children: ")
			body.WriteString(w.emit(child))
		}
		body.WriteString("},")
	}
	key := body.String()
	name := w.literals[key]
	if name == "" {
		name = "_fields" + strconv.Itoa(len(w.literals))
		w.literals[key] = name
		w.code.WriteString(name)
		w.code.WriteString(" := []*selection.Field{")
		w.code.WriteString(key)
		w.code.WriteString("}\n")
	}
	w.names[node] = name
	return name
}
