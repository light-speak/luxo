package behavior

import (
	"slices"
	"strconv"

	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/ast"
)

func (b *builder) indexFunctionDefaults(id string, params []*ast.ParamDecl) {
	for _, param := range params {
		if param.Default == nil {
			continue
		}
		if b.functionDefaults == nil {
			b.functionDefaults = make(map[string][]*ast.ParamDecl)
		}
		b.functionDefaults[id] = params
		return
	}
}

func errorID(decl *ast.ErrorDecl) string {
	return "error:" + moduleName(decl.Pos.File) + "/" + decl.Name
}

func (b *builder) declareError(decl *ast.ErrorDecl) {
	node := b.add(errorID(decl), decl.Pos)
	node.add("error-status", "", strconv.Itoa(decl.Code), decl.Pos)
	node.add("error-internal", "", strconv.FormatBool(decl.Internal), decl.Pos)
	node.add("error-message", "", "<string>", decl.Pos)
	node.Steps[len(node.Steps)-1].private = strconv.Quote(decl.Message)
	for _, field := range decl.Fields {
		node.add("error-payload", "", field.Name+": "+wire.TypeName(field.Type), field.Pos)
	}
}

// Checked calls bind a positional prefix, then any named arguments in source
// order. A default is evaluated only if neither form supplied that parameter.
func (w *walker) callDefaults(params []*ast.ParamDecl, args []*ast.NamedArg) {
	if len(params) == 0 {
		return
	}
	positional := 0
	for positional < len(args) && args[positional].Name == "" {
		positional++
	}
	for index := positional; index < len(params); index++ {
		param := params[index]
		if param.Default == nil || slices.ContainsFunc(args[positional:], func(arg *ast.NamedArg) bool {
			return arg.Name == param.Name
		}) {
			continue
		}
		w.parameterDefault("default", param)
	}
}

// A caller in source has a known argument set. An incoming request may
// omit any defaulted parameter, so retain the conditional path at the entry.
func (w *walker) requestDefaults(params []*ast.ParamDecl) {
	for _, param := range params {
		if param.Default != nil {
			w.parameterDefault("if-omitted", param)
		}
	}
}

func (w *walker) parameterDefault(kind string, param *ast.ParamDecl) {
	step := w.step(kind, "", "", param.Default.GetPos())
	value := render{}
	value.WriteString(param.Name + ": " + wire.TypeName(param.Type) + " = ")
	value.expr(param.Default)
	w.finish(step, &value)
}
