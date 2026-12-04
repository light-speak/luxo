package codegen

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
)

type awaitHandlerPlan struct {
	effects awaitFunctionEffects
	uses    map[*ast.FnDecl]awaitSendUse
	body    strings.Builder
	next    int
}

type awaitSendUse struct {
	name       string
	references uint8
	checked    bool
}

// Each handler file starts with the marker. Only a compiler that needs to
// inspect function effects or reuse workers allocates its own plan.
var pendingAwaitHandlerPlan = &awaitHandlerPlan{}

func (g *GeneratorContext) writableAwaitHandler() *awaitHandlerPlan {
	if g.awaitHandler == pendingAwaitHandlerPlan {
		g.awaitHandler = &awaitHandlerPlan{}
	}
	return g.awaitHandler
}

func canReuseAwaitSendWorker(task awaitTask, phase awaitTaskPhase) bool {
	return task.body == "" && !task.isQuery && task.goType == "int64" &&
		phase.memoryLock != 0 && phase.signal == "" && len(phase.resumeAfter) == 0 &&
		phase.cut.kind == awaitResumableBoundary && !phase.cut.cancelChannelSends
}

func (c *compiler) emitAwaitSendWorker(task awaitTask, phase awaitTaskPhase) bool {
	if c.generator == nil || c.generator.awaitHandler == nil || !canReuseAwaitSendWorker(task, phase) {
		return false
	}
	call, ok := task.source.(*ast.CallExpr)
	if !ok || call.ConstructorType != nil || call.ErrorConstructor != nil || call.Group != nil {
		return false
	}
	send := phase.cut.prefix.singleAwaitSend()
	if send == nil {
		return false
	}
	fn := phase.cut.prefix.forwarders[call]
	if fn == nil || fn.ReturnType == nil || fn.ReturnType.Name != "Int" ||
		fn.ReturnType.Nullable || fn.ReturnType.IsList || !awaitSendLeaf(fn, send) {
		return false
	}
	name := c.registerAwaitSendWorker(fn, send)
	if name == "" {
		return false
	}
	var local [8]string
	var args []string
	var body string
	if len(call.Args) < len(local) && c.directAwaitArguments(call, fn, local[:len(call.Args)]) {
		args = local[:len(call.Args)]
	} else {
		sub := c.errorCompiler()
		sub.indent = c.indent + "\t"
		args = sub.compileDeclaredFunctionArguments(call, fn)
		body = sub.b.String()
	}
	c.emitAwaitPhaseStart(phase)
	if strings.Contains(body, "ctx") {
		c.write("\tctx := gctx")
		c.write("\t_ = ctx")
	}
	c.b.WriteString(body)
	args = append(args, "&_awaitGuard")
	c.write("\t_awaitValue, err := %s(%s)", name, strings.Join(args, ", "))
	c.write("\tif err != nil { return err }")
	c.write("\t%s = _awaitValue", c.bindings.name(task.varName))
	c.write("\treturn nil")
	return true
}

// Read unchanged local arguments in source order while holding the guard.
// Reordered, substituted and converted arguments use the ordinary ABI.
func (c *compiler) directAwaitArguments(call *ast.CallExpr, fn *ast.FnDecl, args []string) bool {
	if len(call.Args) != len(fn.Params) || hasVariadicParameter(fn) {
		return false
	}
	for index, argument := range call.Args {
		id, ok := argument.Value.(*ast.Ident)
		if !ok || id.NarrowedTag || argument.Name != "" {
			return false
		}
		value, local := c.vars[id.Name]
		_, substituted := c.expressionBindings[id]
		if !local || substituted || c.localGoTypeForValType(value) != compiledFunctionGoType(fn.Params[index].Type, c.models) {
			return false
		}
		args[index] = c.bindings.name(id.Name)
	}
	return true
}

func awaitSendLeaf(fn *ast.FnDecl, send *ast.BinaryExpr) bool {
	for _, statement := range fn.Body.Stmts {
		switch value := statement.(type) {
		case *ast.ValStmt:
			if !expressionMayHaveEffects(value.Value) {
				continue
			}
		case *ast.AssignStmt:
			if !expressionMayHaveEffects(value.Target) && !expressionMayHaveEffects(value.Value) {
				continue
			}
		case *ast.ExprStmt:
			if value.Expr == send {
				continue
			}
		case *ast.ReturnStmt:
			if !expressionMayHaveEffects(value.Value) {
				continue
			}
		}
		return false
	}
	return true
}

func (prefix *awaitPhasePrefix) singleAwaitSend() *ast.BinaryExpr {
	if prefix == nil || prefix.cut.kind != awaitResumableBoundary || len(prefix.forwarders) != 1 ||
		prefix.terminalQuery != nil || len(prefix.diagnostics) != 0 || len(prefix.nativeCalls) != 0 ||
		len(prefix.queries) != 0 || len(prefix.saves) != 0 || len(prefix.channels) != 1 {
		return nil
	}
	send, ok := prefix.channels[0].(*ast.BinaryExpr)
	if !ok || send.Op != "<-" {
		return nil
	}
	return send
}

func (c *compiler) registerAwaitSendWorker(fn *ast.FnDecl, send *ast.BinaryExpr) string {
	g := c.generator
	workers := g.writableAwaitHandler()
	if workers.uses == nil {
		workers.uses = c.countAwaitSendUses()
	}
	use := workers.uses[fn]
	if use.checked || use.references < 2 {
		return use.name
	}
	use.checked = true

	prefix := &awaitPhasePrefix{awaitForwardingSites: awaitForwardingSites{channels: []ast.Expr{send}}}
	bindings := g.parameterBindings(fn.Params, fn.Body, c.models, c.enums)
	var body strings.Builder
	sub := compiler{
		generator: g, b: &body, indent: "\t", models: c.models, enums: c.enums,
		api: functionCompilerAPI(fn), vars: make(map[string]valType), functions: c.functions,
		functionResult: fn.ReturnType, bindings: bindings, inFunction: true, awaitPhasePrefix: prefix,
	}
	registerCallableParams(&sub, fn.Params)
	sub.compileCallableBody(fn.Body.Stmts)
	source := body.String()
	if sites := prefix.cut.suspensions; len(sites) != 1 || !sites[0].channelSend ||
		strings.Contains(source, "app.") || strings.Contains(source, "ctx") {
		workers.uses[fn] = use
		return ""
	}

	name := c.nextAwaitSendWorkerName(workers)
	use.name = name
	workers.uses[fn] = use
	fmt.Fprintf(&workers.body, "func %s(", name)
	for _, param := range fn.Params {
		fmt.Fprintf(&workers.body, "%s %s, ", bindings.name(param.Name), compiledFunctionGoType(param.Type, c.models))
	}
	workers.body.WriteString("_awaitGuard *api.TaskMemoryGuard) (_value int64, err error) {\n")
	worker := compiler{b: &workers.body, indent: "\t"}
	worker.emitAwaitSuspendingBody(source, awaitTaskPhase{memoryLock: 1}, prefix.cut.suspensions)
	workers.body.WriteString("}\n\n")
	return name
}

// Index direct tasks once for the handler. Counts above two do not affect reuse.
func (c *compiler) countAwaitSendUses() map[*ast.FnDecl]awaitSendUse {
	uses := make(map[*ast.FnDecl]awaitSendUse)
	visit := func(expr ast.Expr) {
		branch, ok := expr.(*ast.AwaitExpr)
		if !ok || branch.Body == nil {
			return
		}
		for _, statement := range branch.Body.Stmts {
			value, ok := statement.(*ast.ExprStmt)
			if !ok {
				continue
			}
			call, ok := value.Expr.(*ast.CallExpr)
			if !ok {
				continue
			}
			if fn := awaitLocalFunction(call, c.functions); fn != nil && fn.ReturnType != nil && fn.ReturnType.Name == "Int" {
				use := uses[fn]
				if use.references < 2 {
					use.references++
					uses[fn] = use
				}
			}
		}
	}
	for _, file := range c.generator.bindingSource.Files {
		for _, function := range file.Functions {
			ast.WalkExprs(function.Body, visit)
		}
		for _, handler := range file.APIs {
			ast.WalkExprs(handler.Body, visit)
		}
	}
	return uses
}

func (c *compiler) nextAwaitSendWorkerName(workers *awaitHandlerPlan) string {
	for {
		name := "_luxoAwaitSend" + strconv.Itoa(workers.next)
		workers.next++
		plan := c.generator.bindingPlan
		if c.functions[name] == nil && (plan == nil || !plan.contains(name)) {
			return name
		}
	}
}
