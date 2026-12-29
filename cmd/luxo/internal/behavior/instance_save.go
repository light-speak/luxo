package behavior

import (
	"slices"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

type instanceAssignment struct {
	field  *ast.FieldDecl
	value  ast.Expr
	within int
}

// Keep model-specific state out of ordinary parameters and query builders.
// Only an alias or a field assignment needs storage for a receiver.
type instanceBinding struct {
	writes *pendingWrites
	within int
}

type pendingWrites struct {
	fields []instanceAssignment
}

func (w *walker) leaveScope(mark int) {
	w.locals = w.locals[:mark]
	if len(w.instances) > mark {
		clear(w.instances[mark:])
		w.instances = w.instances[:mark]
	}
}

func (w *walker) bindInstance(index int, writes *pendingWrites) {
	if index >= len(w.instances) {
		w.instances = append(w.instances, make([]instanceBinding, len(w.locals)-len(w.instances))...)
	}
	w.instances[index] = instanceBinding{writes, w.within}
}

func (w *walker) receiverIndex(expression ast.Expr) int {
	name, ok := expression.(*ast.Ident)
	if !ok || !name.IsModelType() || name.IsListType() || name.IsQueryBuilderType() {
		return -1
	}
	return w.local(name.Name)
}

// A reassignment on another control path does not establish an alias here.
func (w *walker) knownInstance(index int) *pendingWrites {
	if index < 0 || index >= len(w.instances) {
		return nil
	}
	v := w.instances[index]
	if v.within != 0 && !w.inside(v.within) {
		return nil
	}
	return v.writes
}

func (w *walker) saveReceiver(expression ast.Expr) *pendingWrites {
	index := w.receiverIndex(expression)
	if index < 0 {
		return nil
	}
	if v := w.knownInstance(index); v != nil {
		return v
	}
	writes := &pendingWrites{}
	w.bindInstance(index, writes)
	// First use of an existing local does not reassign it in this branch.
	w.instances[index].within = 0
	return writes
}

func (w *walker) trackInstanceAssignment(assignment *ast.AssignStmt) {
	switch target := assignment.Target.(type) {
	case *ast.Ident:
		if i := w.receiverIndex(target); i >= 0 {
			w.bindInstance(i, w.saveReceiver(assignment.Value))
		}
	case *ast.MemberExpr:
		model := w.models[target.Object.GetTypeTag()]
		if model == nil || !target.DeclaredField {
			return
		}
		field := declaredField(model, target.Field)
		if !w.instanceSaveSetter(model, field) {
			return
		}
		if v := w.saveReceiver(target.Object); v != nil {
			v.fields = append(v.fields, instanceAssignment{field, assignment.Value, w.within})
		}
	}
}

// A helper can change or save a model passed by reference. Its call edge
// still reports any effects found while inspecting its own body.
func (w *walker) forgetPassedInstances(args []*ast.NamedArg) {
	if len(w.instances) == 0 {
		return
	}
	for _, arg := range args {
		if v := w.knownInstance(w.receiverIndex(arg.Value)); v != nil {
			v.fields = nil
		}
	}
}

// Branch-dependent assignments remain covered by the save's unknown step.
// A later assignment on another path can still change the value of a known column.
func (w *walker) savedAssignments(receiver ast.Expr) []instanceAssignment {
	v := w.knownInstance(w.receiverIndex(receiver))
	if v == nil {
		return nil
	}
	assignments := v.fields
	v.fields = nil
	selected := assignments[:0]
	for _, assignment := range assignments {
		index := slices.IndexFunc(selected, func(previous instanceAssignment) bool {
			return previous.field == assignment.field
		})
		if w.inside(assignment.within) {
			if index >= 0 {
				selected[index] = assignment
			} else {
				selected = append(selected, assignment)
			}
		} else if index >= 0 {
			selected[index].value = nil
		}
	}
	return selected
}

func (w *walker) prepareInstanceSave(model *ast.ModelDecl, receiver ast.Expr) []instanceAssignment {
	assignments := w.savedAssignments(receiver)
	if len(assignments) == 0 {
		return nil
	}
	// The dynamic write, query and key precede the conditional writes.
	// Reserve room for the next statement just as for a batch insert.
	steps := 5 + len(assignments)
	if managedDateTime(model, declaredField(model, "updatedAt")) {
		steps++
	}
	for _, assignment := range assignments {
		steps += preparationStepCount(assignment.field)
	}
	w.node.Steps = slices.Grow(w.node.Steps, steps)
	return assignments
}

func (w *walker) instanceSaveEffects(model *ast.ModelDecl, assignments []instanceAssignment, pos token.Position) {
	updatedAt := declaredField(model, "updatedAt")
	timed := managedDateTime(model, updatedAt) && w.hasInstanceSaveSetter(model)
	if len(assignments) == 0 && !timed {
		return
	}
	parent := w.within
	w.within = w.step("branch", "", "when changed fields are persisted", pos) + 1
	if timed {
		w.generatedUpdateTime(model.Name, updatedAt, pos)
	}
	for _, assignment := range assignments {
		field := assignment.field
		step := w.step("write", w.fieldID(model.Name, field.Name), "explicit assignment", pos)
		w.fieldPreparation(model.Name, field, assignment.value, step)
	}
	w.within = parent
}
