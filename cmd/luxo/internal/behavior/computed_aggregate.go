package behavior

import (
	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
)

func (w *walker) computedAggregates(model *ast.ModelDecl, directives []*ast.Directive) {
	for _, aggregate := range directives {
		if aggregate.Name == "count" || scalarAggregate(aggregate.Name) {
			w.computedAggregate(model, aggregate)
		}
	}
}

func (w *walker) computedAggregate(model *ast.ModelDecl, aggregate *ast.Directive) {
	relation, operand := computedAggregateOperand(aggregate)
	if relation == nil {
		w.step("unknown", w.modelID(model.Name), "computed aggregate operand", aggregate.Pos)
		return
	}
	link := declaredField(model, relation.Name)
	if link == nil || link.Type == nil || !link.Type.IsList || directive(link.Directives, "via") != nil {
		w.step("unknown", w.modelID(model.Name), "computed aggregate relation", relation.Pos)
		return
	}
	target := w.models[link.Type.Name]
	if target == nil || w.owners[target.Name] != w.owners[model.Name] {
		w.step("unknown", w.fieldID(model.Name, link.Name), "computed aggregate target", relation.Pos)
		return
	}

	w.operation(modelOperation{model: target.Name, method: aggregate.Name}, aggregate.Pos)
	// Keep the join in the aggregate's executable steps so a key change
	// reaches aggregate callers without adding another relation edge.
	w.step("relation", w.fieldID(model.Name, link.Name), computedAggregateJoin(model, target, link), relation.Pos)
	if operand == nil {
		return
	}
	field := declaredField(target, operand.Field)
	if field == nil || field.Computed != nil {
		w.step("unknown", w.modelID(target.Name), "computed aggregate column", operand.Pos)
		return
	}
	w.step("column", w.fieldID(target.Name, field.Name), aggregate.Name, operand.Pos)
}

func computedAggregateJoin(model, target *ast.ModelDecl, link *ast.FieldDecl) string {
	var local, remote string
	if by := directive(link.Directives, "by"); by != nil {
		from, to := by.ByFields()
		local, remote = from.Name, to.Name
	} else {
		local, remote, _ = inferred.ImplicitRelationKeys(model, link, "")
	}
	return model.Name + "." + local + " -> " + target.Name + "." + remote
}

func computedAggregateOperand(aggregate *ast.Directive) (*ast.Ident, *ast.MemberExpr) {
	if len(aggregate.Args) != 1 {
		return nil, nil
	}
	if aggregate.Name == "count" {
		relation, _ := aggregate.Args[0].Value.(*ast.Ident)
		return relation, nil
	}
	operand, ok := aggregate.Args[0].Value.(*ast.MemberExpr)
	if !ok {
		return nil, nil
	}
	relation, _ := operand.Object.(*ast.Ident)
	return relation, operand
}
