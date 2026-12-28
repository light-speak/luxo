package behavior

import (
	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

// Encoding lives on its own node so a SQL use of the same field cannot
// reach output-only guards, transformations, or masking.
func (b *builder) responseField(projection *Node, module, name string, decl *ast.FieldDecl, conditional bool, pos token.Position) (bool, string) {
	if decl == nil || decl.Type == nil {
		if conditional {
			projection.add("unknown", "", "missing conditional response field declaration", pos)
			return true, "if visible"
		}
		return true, ""
	}
	visible := directive(decl.Directives, "visible")
	transform, mask := b.scalarResponsePolicies(decl)
	if visible == nil && transform == nil && mask == nil {
		return true, ""
	}
	show, qualifier := responseVisibility(visible)
	id := "encoding:" + module + "/" + name + "." + decl.Name + ":response"
	projection.add("encoding", id, "", decl.Pos)
	if b.nodes[id] == nil {
		w := b.walk(b.add(id, decl.Pos), module)
		w.responsePolicies(decl, visible, transform, mask, show)
	}
	return show, qualifier
}

func (b *builder) scalarResponsePolicies(field *ast.FieldDecl) (transform, mask *ast.Directive) {
	// Nested objects use their own encoders instead of scalar transforms.
	name := field.Type.Name
	if _, enum := b.catalog.Enums[name]; !enum && !inferred.ScalarColumnType(name) {
		return nil, nil
	}
	transform = directive(field.Directives, "transform")
	if name == "String" && !field.Type.IsList {
		mask = directive(field.Directives, "mask")
	}
	return transform, mask
}

func responseVisibility(visible *ast.Directive) (bool, string) {
	if visible == nil {
		return true, ""
	}
	if literal, ok := visible.SingleExpression().(*ast.Literal); ok {
		switch literal.Kind {
		case token.True:
			return true, ""
		case token.False:
			return false, ""
		}
	}
	return true, "if visible"
}

func (w *walker) responsePolicies(field *ast.FieldDecl, visible, transform, mask *ast.Directive, show bool) {
	if visible != nil {
		if condition := visible.SingleExpression(); condition != nil {
			w.within = w.expression("visibility", condition) + 1
			w.responseClaims(condition, visible.AuthSubject)
		} else {
			w.step("unknown", "", "response visibility expression", visible.Pos)
		}
	}
	if !show || transform == nil && mask == nil {
		return
	}
	if field.Type.Nullable {
		w.within = w.step("branch", "", "field is present", field.Pos) + 1
	}
	if transform != nil {
		if value := transform.SingleExpression(); value != nil {
			w.bind("it")
			w.expression("transform", value)
		} else {
			w.step("unknown", "", "response transform expression", transform.Pos)
		}
	}
	if mask != nil {
		if directive(field.Directives, "email") != nil {
			w.step("mask", "", "email", mask.Pos)
		} else {
			w.policy(mask, "")
		}
	}
}

func (w *walker) responseClaims(condition ast.Expr, subject string) {
	ast.WalkExpr(condition, func(expression ast.Expr) {
		member, ok := expression.(*ast.MemberExpr)
		if !ok {
			return
		}
		receiver, ok := member.Object.(*ast.Ident)
		if !ok || receiver.Name != "my" {
			return
		}
		claim := "my." + member.Field
		if field := w.claimField(subject, member.Field); field != "" {
			w.step("visibility-claim", field, claim, member.Pos)
		} else {
			w.step("unknown", "", "response claim source is unresolved: "+claim, member.Pos)
		}
	})
}
