package behavior

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

const permissionUnknownPrefix = "permission: "

func (w *walker) explicitPermission(d *ast.Directive, policy int) {
	if d.Name != "auth" || (!strings.HasPrefix(w.node.ID, "api:") && !strings.HasPrefix(w.node.ID, "service:")) {
		return
	}
	for _, arg := range d.Args {
		if arg.Name != "permission" {
			continue
		}
		parent := w.within
		w.within = policy + 1
		w.permissionCondition(d.AuthSubject, arg.Value, d.Pos)
		w.within = parent
		return
	}
}

func (w *walker) permissionCondition(subject string, argument ast.Expr, location token.Position) {
	var condition ast.Expr
	if lambda, ok := argument.(*ast.LambdaExpr); ok && lambda != nil {
		condition = (&ast.Directive{Body: lambda.Body}).SingleExpression()
	}
	if condition == nil {
		w.step("unknown", "", permissionUnknownPrefix+"condition shape is unresolved", location)
		return
	}

	i := w.step("permission", "", "", condition.GetPos())
	w.within = i + 1
	trace := permissionTrace{walker: w, subject: subject}
	trace.expression(condition)
	step := &w.node.Steps[i]
	step.Value = trace.display.String()
	if trace.hidden.Len() != 0 {
		fingerprint := sha256.Sum256([]byte(trace.hidden.String()))
		step.private = hex.EncodeToString(fingerprint[:])
	}
}

type permissionTrace struct {
	*walker
	subject string
	display strings.Builder
	hidden  strings.Builder
}

// Match the static forms accepted by codegen's permission emitter.
func (trace *permissionTrace) expression(expression ast.Expr) {
	switch value := expression.(type) {
	case *ast.BinaryExpr:
		if permissionOperator(value.Op) {
			trace.display.WriteByte('(')
			trace.expression(value.Left)
			trace.display.WriteString(" " + value.Op + " ")
			trace.expression(value.Right)
			trace.display.WriteByte(')')
			return
		}
	case *ast.UnaryExpr:
		if value.Op == "!" || value.Op == "-" {
			trace.display.WriteString(value.Op + "(")
			trace.expression(value.Value)
			trace.display.WriteByte(')')
			return
		}
	case *ast.MemberExpr:
		if trace.member(value) {
			return
		}
	case *ast.Literal:
		if trace.literal(value) {
			return
		}
	}
	trace.display.WriteString("<unresolved>")
	trace.step("unknown", "", permissionUnknownPrefix+"expression is unresolved", expression.GetPos())
}

func permissionOperator(operator string) bool {
	switch operator {
	case "&&", "||", "==", "!=", "<", "<=", ">", ">=", "+", "-", "*":
		return true
	}
	return false
}

func (trace *permissionTrace) literal(value *ast.Literal) bool {
	var kind string
	switch value.Kind {
	case token.Int:
		kind = "int"
	case token.Float:
		kind = "float"
	case token.String:
		kind = "string"
	case token.True, token.False:
		kind = "boolean"
	default:
		return false
	}
	trace.redact(kind, value.Value)
	return true
}

func (trace *permissionTrace) redact(kind, value string) {
	trace.display.WriteString("<" + kind + ">")
	trace.hidden.WriteString(kind)
	trace.hidden.WriteByte(':')
	trace.hidden.WriteString(strconv.Quote(value))
	trace.hidden.WriteByte('\n')
}

func (trace *permissionTrace) member(value *ast.MemberExpr) bool {
	if value.EnumConstant {
		trace.redact("enum", value.GetTypeTag()+"."+value.Field)
		return true
	}
	name, ok := value.Object.(*ast.Ident)
	if !ok || name.Name != "my" || value.SafeCall || value.IsListType() || value.IsNullable() {
		return false
	}
	switch value.GetTypeTag() {
	case "Int", "Float", "String", "Boolean":
	default:
		if !value.IsEnumType() {
			return false
		}
	}
	claim := "my." + value.Field
	trace.display.WriteString(claim)
	if field := trace.claimField(trace.subject, value.Field); field != "" {
		trace.step("permission-claim", field, claim, value.Pos)
	} else {
		trace.step("unknown", "", permissionUnknownPrefix+"claim source is unresolved: "+claim, value.Pos)
	}
	return true
}

// Resolve the model field that supplies a token claim. A legacy or externally
// supplied claim can have a checked type without a known field.
func (b *builder) claimField(subject, name string) string {
	model := b.models[subject]
	if model == nil || !permissionStoresClaim(directive(model.Directives, "withAuth"), name) {
		return ""
	}
	for _, field := range model.Fields {
		if field.Name == name && field.Type != nil && field.Computed == nil {
			return b.fieldID(model.Name, name)
		}
	}
	return ""
}

func (w *walker) bodyClaim(member *ast.MemberExpr) {
	receiver, ok := member.Object.(*ast.Ident)
	if !ok || receiver.Name != "my" || receiver.GetTypeTag() != "Identity" {
		return
	}
	claim := "my." + member.Field
	if target := w.claimField(w.bodyAuth.AuthSubject, member.Field); target != "" {
		w.step("identity-claim", target, claim, member.Pos)
	} else {
		w.step("unknown", "", "body claim source is unresolved: "+claim, member.Pos)
	}
}

// Record claims at the applying API. The scope declaration can be reused
// by different identities, including with different types for one claim.
func (w *walker) scopeClaims(scope *ast.ScopeDecl, subject string, application int) {
	parent := w.within
	w.within = application + 1
	ast.WalkExpr(scope.Expr, func(expression ast.Expr) {
		member, ok := expression.(*ast.MemberExpr)
		if !ok || !member.DeclaredField {
			return
		}
		receiver, ok := member.Object.(*ast.Ident)
		if !ok || receiver.Name != "my" || receiver.GetTypeTag() != "Identity" {
			return
		}
		claim := "my." + member.Field
		if target := w.claimField(subject, member.Field); target != "" {
			w.step("scope-claim", target, claim, member.Pos)
		} else {
			w.step("unknown", "", "scope claim source is unresolved: "+claim, member.Pos)
		}
	})
	w.within = parent
}

func permissionStoresClaim(withAuth *ast.Directive, name string) bool {
	if withAuth == nil {
		return false
	}
	for _, arg := range withAuth.Args {
		if arg.Name != "stores" {
			continue
		}
		list, ok := arg.Value.(*ast.ListExpr)
		return ok && slices.ContainsFunc(list.Items, func(item ast.Expr) bool {
			field, ok := item.(*ast.Ident)
			return ok && field.Name == name
		})
	}
	return false
}

// PermissionUnknowns lists explicit permission locations where static evidence
// cannot establish a full condition or a claim's model provenance.
func (g *Graph) PermissionUnknowns() []Site {
	var locations []Site
	for _, node := range g.nodes {
		for _, step := range node.Steps {
			if step.Kind == "unknown" && strings.HasPrefix(step.Value, permissionUnknownPrefix) {
				locations = append(locations, step.At)
			}
		}
	}
	slices.SortFunc(locations, func(a, b Site) int {
		return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column))
	})
	return slices.Compact(locations)
}
