package codegen

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"slices"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/semantic"
)

// rpcShape records the wire facts of a single declaration. References are
// expanded only from a method root. A new unrelated type must not invalidate
// existing clients and recursive declarations must be visited only once.
type rpcShape struct {
	data []byte
	refs []string
}

func (s *rpcShape) number(n int)  { s.data = binary.AppendUvarint(s.data, uint64(n)) }
func (s *rpcShape) text(v string) { s.number(len(v)); s.data = append(s.data, v...) }
func (s *rpcShape) flag(v bool) {
	if v {
		s.data = append(s.data, 1)
	} else {
		s.data = append(s.data, 0)
	}
}

func (s *rpcShape) ref(t *ast.TypeRef) {
	s.flag(t != nil)
	if t == nil {
		return
	}
	s.text(t.Name)
	s.flag(t.Nullable)
	s.flag(t.IsList)
	if !semantic.IsBuiltinTypeName(t.Name) {
		s.refs = append(s.refs, t.Name)
	}
	for _, nested := range [][]*ast.TypeRef{t.Tuple, t.TypeArgs} {
		s.number(len(nested))
		for _, part := range nested {
			s.ref(part)
		}
	}
}

// Reuse the compiler's normalized scalar values, including exact integers,
// duration nanoseconds and the distinction between absent and explicit null.
func (s *rpcShape) defaultValue(t *ast.TypeRef, expr ast.Expr) {
	s.flag(expr != nil)
	if expr == nil {
		return
	}
	value, err := columnDefault(&ast.FieldDecl{Type: t, Default: expr})
	if err != nil {
		panic(&InternalCompilerError{Detail: fmt.Sprintf("cannot encode RPC default: %v", err)})
	}
	s.number(int(value.Kind))
	s.text(value.Text)
	s.data = binary.AppendVarint(s.data, value.Int)
	s.data = binary.BigEndian.AppendUint64(s.data, math.Float64bits(value.Float))
	s.flag(value.Bool)
}

func orderedRPCFields[T any](fields []T, name func(T) string) []T {
	compare := func(a, b T) int { return cmp.Compare(name(a), name(b)) }
	if slices.IsSortedFunc(fields, compare) {
		return fields
	}
	fields = slices.Clone(fields)
	slices.SortFunc(fields, compare)
	return fields
}

func (s *rpcShape) params(fields []*ast.ParamDecl, ids map[string]int, optional map[string]bool) {
	s.number(len(fields))
	for _, p := range orderedRPCFields(fields, func(p *ast.ParamDecl) string { return p.Name }) {
		s.text(p.Name)
		s.number(ids[p.Name])
		s.ref(p.Type)
		s.flag(optional[p.Name])
		s.defaultValue(p.Type, p.Default)
	}
}

func (s *rpcShape) controls(q *schema.QueryCapabilities) {
	s.flag(q != nil)
	if q == nil {
		return
	}
	s.number(len(q.Filters))
	for _, filter := range orderedRPCFields(q.Filters, func(f schema.QueryFilter) string { return f.Field }) {
		s.text(filter.Field)
		s.text(filter.Type)
		s.values(filter.Operators)
	}
	s.values(q.Sorters)
}

func (s *rpcShape) values(items []string) {
	s.number(len(items))
	for _, v := range orderedRPCFields(items, func(v string) string { return v }) {
		s.text(v)
	}
}

func (g *GeneratorContext) rpcObject(model *ast.ModelDecl, kind string, enums map[string]bool) rpcType {
	shape := rpcShape{data: make([]byte, 0, 16+len(model.Fields)*32)}
	shape.text(kind)
	for _, f := range orderedRPCFields(model.Fields, func(f *ast.FieldDecl) string { return f.Name }) {
		if f.Type == nil || hasDirective(f.Directives, "hidden") || hasDirective(f.Directives, "internal") {
			continue
		}
		shape.text(f.Name)
		shape.number(g.modelFieldID(model.Name, f.Name))
		shape.ref(f.Type)
		presence := g.inputFieldPresence(model, f, enums)
		shape.number(int(presence))
		if presence == inputFieldDefaulted {
			shape.defaultValue(f.Type, f.Default)
		}
		shape.flag(f.Computed != nil)
		for _, directive := range []string{"id", "visible", "mask", "transform"} {
			shape.flag(hasDirective(f.Directives, directive))
		}
	}
	return shape.freeze()
}

func (g *GeneratorContext) rpcSealed(sealed *ast.SealedDecl) rpcType {
	var shape rpcShape
	shape.text("sealed")
	for _, v := range orderedRPCFields(sealed.Variants, func(v *ast.SealedVariant) string { return v.Name }) {
		shape.text(v.Name)
		shape.number(g.modelFieldID(sealed.Name, v.Name))
		shape.params(v.Fields, g.ids.ModelFields[sealed.Name+"."+v.Name], nil)
	}
	return shape.freeze()
}

// Hash each declaration once, with its references represented by name.
// Methods still walk the complete graph, so changes beyond a cycle count.
type rpcType struct {
	digest [sha256.Size]byte
	refs   []string
}

func (s *rpcShape) freeze() rpcType {
	return rpcType{digest: sha256.Sum256(s.data), refs: s.refs}
}

type rpcTypes map[string]rpcType

func (g *GeneratorContext) rpcTypes(result *semantic.Result, models []*ast.ModelDecl, enums map[string]bool) rpcTypes {
	types := make(rpcTypes)
	for _, m := range models {
		types[m.Name] = g.rpcObject(m, "model", enums)
	}
	for _, file := range result.Files {
		for _, d := range file.Types {
			types[d.Name] = g.rpcObject(&ast.ModelDecl{Name: d.Name, Fields: d.Fields}, "type", enums)
		}
		for _, d := range file.Sealeds {
			types[d.Name] = g.rpcSealed(d)
		}
		for _, e := range file.Enums {
			types.addEnum(e)
		}
	}
	if g.events != nil {
		for name, declaration := range g.events.Enums {
			if _, known := types[name]; !known {
				types.addEnum(declaration)
			}
		}
	}
	return types
}

func (types rpcTypes) addEnum(e *ast.EnumDecl) {
	var shape rpcShape
	shape.text("enum")
	shape.values(e.Values)
	types[e.Name] = shape.freeze()
}

// The output is independent of the scratch buffers. Reuse them for all
// methods in one module, including graphs that grow beyond the initial size.
func (method *rpcShape) signature(g *GeneratorContext, a schemaAPIInfo, types rpcTypes) string {
	method.data = method.data[:0]
	method.refs = method.refs[:0]
	method.text(a.moduleName)
	method.text(a.name)
	method.number(g.apiID(a.name))
	method.flag(a.internal)
	method.flag(a.stream)
	method.flag(a.stream && hasDirective(a.directives, "native"))
	method.flag(a.paginated)
	method.number(a.defaultPageSize)
	method.text(a.crud)
	method.params(a.params, g.apiParamIDs(a.name), a.optionalParams)
	method.ref(a.returnType)
	method.controls(a.query)
	seen := make(map[string]bool)
	for i := 0; i < len(method.refs); i++ {
		name := method.refs[i]
		if seen[name] {
			continue
		}
		child, ok := types[name]
		if !ok {
			continue
		}
		seen[name] = true
		method.text(name)
		method.data = append(method.data, child.digest[:]...)
		method.refs = append(method.refs, child.refs...)
	}
	signature := sha256.Sum256(method.data)
	return string(signature[:])
}
