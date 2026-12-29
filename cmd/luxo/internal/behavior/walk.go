package behavior

import (
	"slices"
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

// Nesting records lexical control flow. A transaction enclosing an emit is
// different from a transaction followed by that emit.
type walker struct {
	*builder
	node       *Node
	module     string
	within     int
	locals     []localBinding
	queries    map[ast.Expr]*queryPlan
	api        *ast.ApiDecl
	bodyAuth   *ast.Directive
	pagination *inferred.PaginationPlan
	scopeModel *ast.ModelDecl
	row        string
	instances  []instanceBinding
}

func (w *walker) step(kind, target, value string, p token.Position) int {
	w.node.Steps = append(w.node.Steps, Step{Kind: kind, Target: target, Value: value, At: site(p), Within: w.within})
	return len(w.node.Steps) - 1
}

func (w *walker) body(ds []*ast.Directive, body *ast.Block) {
	w.directives(ds)
	w.bodyAuth = directive(ds, "auth")
	w.block(body)
}

func (w *walker) directives(ds []*ast.Directive) {
	for _, d := range ds {
		switch d.Name {
		case "native":
			w.step("unknown", "", "native", d.Pos)
		case "stream":
			w.streamSubscription(d, w.policy(d, ""))
		case "withAuth":
			if directive(ds, "auth") == nil {
				w.policy(d, "")
			}
		case "auth", "rateLimit", "cache", "validate", "permission", "guard", "transaction", "owner":
			w.policy(d, "")
		}
	}
}

func (w *walker) policy(d *ast.Directive, target string) int {
	i := w.step("policy", target, "", d.Pos)
	text := render{}
	text.WriteString("@" + d.Name)
	args := d.Args
	if d.Name == "withAuth" {
		// The default flag chooses the identity for other @auth sites. A
		// handler on the identity itself remains bound to that model.
		args = slices.DeleteFunc(slices.Clone(args), func(a *ast.NamedArg) bool { return a.Name == "default" })
	}
	text.arguments(args)
	w.finish(i, &text)
	w.requestPolicyClock(d, i)
	w.explicitPermission(d, i)
	// Changing the default identity changes the effective policy even when
	// the @auth declaration itself has not moved or changed.
	if (d.Name == "auth" || d.Name == "withAuth") && w.models[d.AuthSubject] != nil {
		parent := w.within
		w.within = i + 1
		w.step("auth-subject", w.modelID(d.AuthSubject), "", d.Pos)
		w.within = parent
	}
	w.children(i, d.Body)
	return i
}

// The subscription depends on its event. Reverse lookup can then distinguish
// subscription entries from publishers without adding a delivery guarantee.
func (w *walker) streamSubscription(d *ast.Directive, policy int) {
	if len(d.Args) == 0 {
		return // A source-less native stream has no declared event.
	}
	pos := d.Pos
	var target string
	if event, ok := d.Args[0].Value.(*ast.Ident); ok {
		pos, target = event.Pos, w.events[event.Name]
	}
	kind, value := "subscribe", ""
	if target == "" {
		kind, value = "unknown", "unresolved stream event"
	}
	i := w.step(kind, target, value, pos)
	w.node.Steps[i].Within = policy + 1
}

func (w *walker) block(body *ast.Block) {
	if body == nil {
		return
	}
	mark := len(w.locals)
	for _, s := range body.Stmts {
		w.statement(s)
	}
	w.leaveScope(mark)
}

func (w *walker) children(index int, body *ast.Block) {
	parent := w.within
	w.within = index + 1
	w.block(body)
	w.within = parent
}

func (w *walker) expression(kind string, e ast.Expr) int {
	i := w.step(kind, "", "", e.GetPos())
	text := render{w: w}
	if await, ok := e.(*ast.AwaitExpr); ok && kind == "evaluate" {
		text.await(await, false)
	} else if arm, ok := e.(*ast.LambdaExpr); ok && (kind == "result" || kind == "else") {
		// A when arm uses a lambda AST without introducing an implicit it.
		text.lambda(arm, false)
	} else {
		text.expr(e)
	}
	w.finish(i, &text)
	return i
}

func (w *walker) finish(i int, value *render) {
	w.node.Steps[i].Value = value.String()
	w.node.Steps[i].private = value.omitted.String()
}

func (w *walker) statement(stmt ast.Stmt) {
	switch s := stmt.(type) {
	case *ast.ValStmt:
		name := s.Name
		if len(s.Names) > 0 {
			name = strings.Join(s.Names, ", ")
		}
		i := w.step("bind", "", "", s.Pos)
		t := render{w: w}
		if s.Mutable {
			t.WriteString("var ")
		}
		t.WriteString(name + " = ")
		t.expr(s.Value)
		w.finish(i, &t)
		if s.Name != "" {
			alias := w.saveReceiver(s.Value)
			w.locals = append(w.locals, localBinding{name: s.Name, plan: w.queryFor(s.Value)})
			if alias != nil {
				w.bindInstance(len(w.locals)-1, alias)
			}
		}
		w.bind(s.Names...)
	case *ast.IfStmt:
		w.children(w.expression("branch", s.Condition), s.Then)
	case *ast.ForStmt:
		w.loop(s)
	case *ast.AssignStmt:
		w.assign(s)
	case *ast.EmitStmt:
		i := w.step("emit", w.events[s.EventName], "", s.Pos)
		t := render{w: w}
		t.WriteString(s.EventName)
		t.arguments(s.Args)
		w.finish(i, &t)
	case *ast.ReturnStmt:
		if s.Value == nil {
			w.step("return", "", "", s.Pos)
		} else {
			w.expression("return", s.Value)
		}
	case *ast.ThrowStmt:
		w.expression("throw", s.Error)
	case *ast.BreakStmt:
		w.step("break", "", "", s.Pos)
	case *ast.ContinueStmt:
		w.step("continue", "", "", s.Pos)
	case *ast.ExprStmt:
		w.expression("evaluate", s.Expr)
	}
}

func (w *walker) assign(s *ast.AssignStmt) {
	// A local assignment can mark a model field dirty. The persistence
	// operation records the resulting database write separately.
	i := w.step("assign", "", "", s.Pos)
	text := render{w: w}
	// A plain assignment evaluates its receiver without reading the assigned field.
	if member, ok := s.Target.(*ast.MemberExpr); ok && s.Op == "=" {
		text.member(member)
	} else {
		text.expr(s.Target)
	}
	text.WriteString(" " + s.Op + " ")
	text.expr(s.Value)
	w.finish(i, &text)
	w.trackInstanceAssignment(s)
	if name, ok := s.Target.(*ast.Ident); ok && s.Target.IsQueryBuilderType() {
		if index := w.local(name.Name); index >= 0 {
			// A reassignment can occur on only one branch. Retain the
			// possible source references and mark the value uncertain.
			w.locals[index].plan = &queryPlan{unknown: true}
		}
	}
}

func (w *walker) loop(s *ast.ForStmt) {
	i := w.step("loop", "", "", s.Pos)
	text := render{w: w}
	if s.VarName != "" {
		text.WriteString(s.VarName + " in ")
	}
	text.expr(s.Collection)
	w.finish(i, &text)
	mark := len(w.locals)
	if s.VarName != "" {
		w.bind(s.VarName)
	}
	w.children(i, s.Body)
	w.leaveScope(mark)
}

func (w *walker) when(s *ast.WhenExpr) {
	// Even a synchronous function can have several buffered channels ready.
	if len(s.Branches) > 1 && semantic.IsChannelSelect(s) {
		w.node.schedulingSensitive = true
	}
	parent := w.within
	i := w.step("when", "", "", s.Pos)
	if s.Subject != nil {
		text := render{w: w}
		text.expr(s.Subject)
		w.finish(i, &text)
	}
	for _, branch := range s.Branches {
		w.within = i + 1
		if branch.Condition != nil {
			w.within = w.expression("case", branch.Condition) + 1
		} else {
			w.within = w.step("case", "", "is "+branch.IsType, s.Pos) + 1
		}
		w.expression("result", branch.Body)
	}
	if s.Else != nil {
		w.within = i + 1
		w.expression("else", s.Else)
	}
	w.within = parent
}
