package codegen

import (
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
)

// Different local slots can hold references to the same object. Use the DSL
// type of each reachable storage object when its identity is not known.
type awaitObjectCaptures struct {
	types          generationTypes
	vars           map[string]valType
	query          awaitQueryCapture
	access         map[string]awaitObjectAccess
	rebound        map[string]bool
	graphs         map[awaitObjectGraph]bool
	effects        *awaitFunctionEffects
	discovery      *awaitEffectDiscovery
	synchronizes   bool
	diagnostic     bool
	sendsOnChannel bool
	advancesPeer   bool
}

type awaitQueryCapture struct {
	api                *ast.ApiDecl
	functions          map[string]*ast.FnDecl
	selectionFunctions map[string]bool
	enums              map[string]bool
	enabled            bool
}

type awaitObjectAccess struct {
	root   string // a single pointer binding, or empty when the identity is unknown
	write  bool
	inline bool // a scalar slot within the root model
}

func mergeAwaitObjectAccess(old, next awaitObjectAccess, present bool) awaitObjectAccess {
	if !present {
		return next
	}
	if old.root != next.root {
		old.root = ""
	}
	old.write = old.write || next.write
	old.inline = old.inline && next.inline
	return old
}

type awaitObjectGraph struct {
	name   string
	shared bool
}

func (a *awaitObjectCaptures) begin(c *compiler) {
	a.types = c.generationTypes()
	a.vars = c.vars
	a.query = awaitQueryCapture{
		api:                c.api,
		functions:          c.functions,
		selectionFunctions: c.selectionFunctions,
		enums:              c.enums,
		enabled:            true,
	}
	a.synchronizes = false
	a.diagnostic = false
	a.sendsOnChannel = false
	a.advancesPeer = false
	clear(a.access)
	clear(a.rebound)
	clear(a.graphs)
}

func (a *awaitObjectCaptures) preparesQueryBuilder(call *ast.CallExpr) bool {
	if !strings.HasSuffix(call.GetTypeTag(), "QueryBuilder") {
		return false
	}
	// Receiver analysis needs lexical metadata without the emission state.
	query := compiler{
		api:                a.query.api,
		models:             a.types.models,
		vars:               a.vars,
		functions:          a.query.functions,
		selectionFunctions: a.query.selectionFunctions,
		enums:              a.query.enums,
	}
	return query.awaitQueryReceiver(call, nil)
}

func (a *awaitObjectCaptures) record(name string, write bool) {
	a.recordRoot(name, "", write)
}

func (a *awaitObjectCaptures) recordRoot(name, root string, write bool) {
	a.recordAccess(name, awaitObjectAccess{root: root, write: write})
}

func (a *awaitObjectCaptures) recordAccess(name string, access awaitObjectAccess) {
	if name == "" {
		return
	}
	// A native boundary can supply pointers converted between named Go
	// scalar types with identical underlying storage.
	switch name {
	case "Duration":
		name = "Int"
	case "JSON":
		name = "Bytes"
	default:
		if a.types.enums[name] {
			name = "String"
		}
	}
	if a.access == nil {
		a.access = make(map[string]awaitObjectAccess)
	}
	prior, known := a.access[name]
	a.access[name] = mergeAwaitObjectAccess(prior, access, known)
}

func (a *awaitObjectCaptures) pointerRoot(expr ast.Expr, model string, shadow map[string]int) string {
	ident, ok := expr.(*ast.Ident)
	if !ok || shadow[ident.Name] != 0 {
		return ""
	}
	v := a.vars[ident.Name]
	if v.name != model || v.isValue || v.isList {
		return ""
	}
	if !v.isModel && !strings.HasSuffix(v.name, "QueryBuilder") {
		return ""
	}
	return ident.Name
}

func (a *awaitObjectCaptures) recordRebind(ident *ast.Ident, shadow map[string]int) {
	if root := a.pointerRoot(ident, a.vars[ident.Name].name, shadow); root != "" {
		if a.rebound == nil {
			a.rebound = make(map[string]bool)
		}
		a.rebound[root] = true
	}
}

func (a *awaitObjectCaptures) member(member *ast.MemberExpr, shadow map[string]int, write bool) {
	if !member.DeclaredField {
		return
	}
	pointee := !member.IsNullable() && a.types.structuredMemberPointer(member)
	if write && !pointee {
		root, _ := sealedAssignmentCopy(member, a.vars, a.types.generator)
		if root != nil && shadow[root.Name] == 0 && !a.vars[root.Name].nullable {
			// Lowering forks this value slot before the write. Reading the
			// original still participates in dependencies.
			return
		}
	}
	if pointee {
		// Lowering copies or assigns the pointee of a non-null structured field.
		a.record(member.GetTypeTag(), write)
	} else if !member.IsNullable() && !member.IsListType() && a.shared(member.Object, shadow) {
		// A nullable scalar passed from Go can point directly at this field.
		root := a.pointerRoot(member.Object, member.Object.GetTypeTag(), shadow)
		a.recordAccess(member.GetTypeTag(), awaitObjectAccess{root: root, write: write, inline: true})
	}
	for receiver := member.Object; receiver != nil; {
		if a.shared(receiver, shadow) {
			name := receiver.GetTypeTag()
			a.recordRoot(name, a.pointerRoot(receiver, name, shadow), write)
		}
		embedded, ok := receiver.(*ast.MemberExpr)
		if !write || !ok || embedded.IsNullable() || a.types.structuredMemberPointer(embedded) {
			return
		}
		// Without a definite pointer boundary, account for copies of the
		// enclosing value along an inline field path as well.
		receiver = embedded.Object
	}
}

func (a *awaitObjectCaptures) shared(expr ast.Expr, shadow map[string]int) bool {
	switch e := expr.(type) {
	case *ast.Ident:
		if value, exists := a.vars[e.Name]; exists && shadow[e.Name] == 0 {
			return value.nullable || value.isModel && !value.isValue || a.isSealed(value.name)
		}
	case *ast.ObjectExpr:
		return false
	case *ast.MemberExpr:
		if a.types.structuredMemberPointer(e) || a.shared(e.Object, shadow) {
			return true
		}
	}
	return expr.IsModelType() || expr.IsNullable() || a.isSealed(expr.GetTypeTag())
}

func (a *awaitObjectCaptures) isSealed(name string) bool {
	return a.types.generator.sealedDeclaration(name) != nil
}

func (a *awaitObjectCaptures) narrowed(ident *ast.Ident, shadow map[string]int, write bool) {
	if !ident.NarrowedTag {
		return
	}
	declared, known := a.vars[ident.Name]
	if !known || shadow[ident.Name] != 0 {
		// The narrowing tag also identifies nullable declarations introduced
		// inside a task, before their compiler binding has been installed.
		declared = valType{name: ident.GetTypeTag(), nullable: true, isModel: ident.IsModelType(), isList: ident.IsListType()}
	}
	if a.types.isNarrowedScalar(ident, declared) {
		a.record(ident.GetTypeTag(), write)
	}
}

func (a *awaitObjectCaptures) readNullable(expr ast.Expr) {
	if expr.IsNullable() && !expr.IsListType() && a.types.models[expr.GetTypeTag()] == nil {
		a.record(expr.GetTypeTag(), false)
	}
}

func (a *awaitObjectCaptures) readArgument(expr ast.Expr, shadow map[string]int) {
	if expr != nil {
		a.readNullable(expr)
		a.readGraph(expr.GetTypeTag(), expr.IsListType() || a.shared(expr, shadow))
	}
}

func (a *awaitObjectCaptures) readDiagnostic(expr ast.Expr, shadow map[string]int) {
	name := expr.GetTypeTag()
	model := a.types.models[name]
	root := a.pointerRoot(expr, name, shadow)
	if model != nil && root != "" && a.inlineDiagnosticFields(model.Fields) {
		a.recordRoot(name, root, false)
		a.readModelSlots(model, root)
		return
	}
	a.readArgument(expr, shadow)
}

// Distinct model pointers separate diagnostics that only read inline fields
// and immutable strings. Nullable, collection and structured fields can lead
// the formatter to memory shared with another root.
func (a *awaitObjectCaptures) inlineDiagnosticFields(fields []*ast.FieldDecl) bool {
	for _, field := range fields {
		ref := field.Type
		if ref == nil || ref.Nullable || ref.IsList {
			return false
		}
		switch ref.Name {
		case "Boolean", "Int", "Float", "Duration", "String":
		default:
			if !a.types.enums[ref.Name] {
				return false
			}
		}
	}
	return true
}

// Calls can reach their arguments' references, and async copies the reachable
// object graph when it launches. Value arguments still carry nested pointers.
func (a *awaitObjectCaptures) readGraph(name string, shared bool) {
	model := a.types.models[name]
	g := a.types.generator
	var object *ast.TypeDecl
	var sealed *ast.SealedDecl
	if g != nil {
		object = g.typeDeclarations[name]
		sealed = g.sealedDeclaration(name)
	}
	if model == nil && object == nil && sealed == nil {
		return
	}
	key := awaitObjectGraph{name, shared}
	if a.graphs[key] {
		return
	}
	if a.graphs == nil {
		a.graphs = make(map[awaitObjectGraph]bool)
	}
	a.graphs[key] = true
	if shared {
		a.record(name, false)
	}
	switch {
	case model != nil:
		if shared {
			a.readModelSlots(model, "")
		}
		a.readFields(model.Fields, shared)
	case object != nil:
		a.readFields(object.Fields, shared)
	default:
		for _, variant := range sealed.Variants {
			for _, field := range variant.Fields {
				a.readField(field.Type, true)
			}
		}
	}
}

func (a *awaitObjectCaptures) readModelSlots(model *ast.ModelDecl, root string) {
	for _, field := range model.Fields {
		ref := field.Type
		if ref != nil && !ref.Nullable && !ref.IsList && a.types.models[ref.Name] == nil && !a.types.isTypeDecl(ref.Name) {
			a.recordAccess(ref.Name, awaitObjectAccess{root: root, inline: true})
		}
	}
}

func (a *awaitObjectCaptures) readFields(fields []*ast.FieldDecl, shared bool) {
	for _, field := range fields {
		a.readField(field.Type, shared)
	}
}

func (a *awaitObjectCaptures) readField(ref *ast.TypeRef, shared bool) {
	if ref != nil {
		if ref.Nullable && !ref.IsList {
			a.record(ref.Name, false)
		}
		a.readGraph(ref.Name, shared || ref.Nullable || ref.IsList || a.types.models[ref.Name] != nil || a.types.isTypeDecl(ref.Name))
	}
}
