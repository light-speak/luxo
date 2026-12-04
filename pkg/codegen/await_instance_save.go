package codegen

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
)

func awaitInstanceSaveReceiver(call *ast.CallExpr, models map[string]*ast.ModelDecl) ast.Expr {
	member, ok := call.Func.(*ast.MemberExpr)
	if !ok || member.Field != "save" || member.DeclaredField || member.Object.IsListType() || models[member.Object.GetTypeTag()] == nil {
		return nil
	}
	return member.Object
}

func (c *compiler) recordAwaitSaveBoundary(call *ast.CallExpr, sites *awaitForwardingSites) bool {
	receiver := awaitInstanceSaveReceiver(call, c.models)
	if receiver == nil || c.generator == nil || c.generator.instanceSaves[receiver.GetTypeTag()] == nil || expressionMayHaveEffects(receiver) {
		return false
	}
	sites.saves = append(sites.saves, call)
	return true
}

func (c *compiler) emitAwaitInstanceSaveLocks(phases []awaitTaskPhase) {
	// One task runs its own saves in order. Only peers saving the same
	// model type can need a shared reservation set.
	var firstTask map[string]int
	var models []string
	for index, p := range phases {
		if p.cut.prefix == nil {
			continue
		}
		for _, call := range p.cut.prefix.saves {
			model := call.Func.(*ast.MemberExpr).Object.GetTypeTag()
			if firstTask == nil {
				firstTask = make(map[string]int)
			}
			if first, found := firstTask[model]; !found {
				firstTask[model] = index
			} else if first != index && !slices.Contains(models, model) {
				models = append(models, model)
			}
		}
	}
	if len(models) == 0 {
		return
	}
	slices.Sort(models)
	for _, model := range models {
		c.write("var _awaitSaveLock%s _luxoAwaitSaveLocks[*%s]", model, model)
	}
	for _, p := range phases {
		if p.cut.prefix != nil {
			p.cut.prefix.saveLocks = models
		}
	}
}

func (c *compiler) compileAwaitInstanceSave(plan *instanceSavePlan, receiver string, safe, nullable bool) string {
	plan.awaited = true
	name := plan.model.Name
	c.resultTmp++
	n := strconv.Itoa(c.resultTmp)
	value := "_awaitSaveValue" + n
	c.write("%s := %s", value, receiver)
	if safe && nullable {
		c.write("if %s != nil {", value)
		c.indent += "\t"
	}
	c.emitAwaitInstanceSave(plan, value, n)
	if safe && nullable {
		c.indent = strings.TrimSuffix(c.indent, "\t")
		c.write("}")
	}
	if safe {
		return value
	}
	return fmt.Sprintf("func() (*%s, error) { return %s, nil }()", name, value)
}

func (c *compiler) emitAwaitInstanceSave(plan *instanceSavePlan, value, n string) {
	name := plan.model.Name
	snapshot := "_awaitSaveSnapshot" + n
	lock := "_awaitSaveLock" + name
	hasLock := slices.Contains(c.awaitPhasePrefix.saveLocks, name)
	if hasLock {
		plan.awaitLock = true
		c.compileAwaitSaveReservation(lock, value, n)
	}
	c.write("%s, err := %s.%sAwaitCapture()", snapshot, value, plan.prefix)
	c.write("if err == nil && %s.writes != ([%d]uint64{}) {", snapshot, plan.wordCount())
	beforeIO := c.b.Len() + 1
	updated, writeErr := "_awaitSaved"+n, "_awaitSaveErr"+n
	c.write("\t%s, %s := app.%s.%sAwaitExec(ctx, &%s)", updated, writeErr, name, plan.prefix, snapshot)
	c.recordAwaitSaveSuspension(beforeIO, snapshot+".restore("+value+")")
	c.write("\t%s.apply(%s, %s, %s)", snapshot, value, updated, writeErr)
	c.write("\terr = %s", writeErr)
	c.write("}")
	if hasLock {
		c.write("%s.release(%s, _awaitSaveTicket%s, err)", lock, value, n)
	}
	c.writeErrorGuard()
}

func (c *compiler) compileAwaitSaveReservation(lock, value, n string) {
	ticket, wait, err := "_awaitSaveTicket"+n, "_awaitSaveWait"+n, "_awaitSaveWaitErr"+n
	c.write("%s, %s := %s.acquire(%s)", ticket, wait, lock, value)
	c.write("for %s != nil {", wait)
	// The owner needs the memory lock to publish, so wait outside this
	// task's memory phase before trying to become the new owner.
	beforeIO := c.b.Len() + 1
	c.write("\t%s := _luxoWaitForSave(ctx, %s)", err, wait)
	c.recordAwaitSaveSuspension(beforeIO, "")
	c.write("\tif %s != nil {", err)
	c.writeErrorReturn("\t\t", err)
	c.write("\t}")
	c.write("\t%s, %s = %s.acquire(%s)", ticket, wait, lock, value)
	c.write("}")
	// Abnormal exits leave the ticket pending. TaskGroup cancels the
	// waiters after it has recorded the original panic or Goexit.
}

func (c *compiler) recordAwaitSaveSuspension(beforeIO int, restore string) {
	cut := &c.awaitPhasePrefix.cut
	cut.suspensions = append(cut.suspensions, awaitSuspension{beforeIO: beforeIO, afterIO: c.b.Len() + 1, restore: restore})
}

const awaitInstanceSaveLocksSource = `
type _luxoAwaitSaveLocks[T comparable] struct {
	mu sync.Mutex
	active map[T]*_luxoAwaitSaveTicket
}

type _luxoAwaitSaveTicket struct {
	done chan struct{}
	err error
}

func (l *_luxoAwaitSaveLocks[T]) acquire(key T) (ticket, wait *_luxoAwaitSaveTicket) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if prior := l.active[key]; prior != nil {
		return nil, prior
	}
	if l.active == nil {
		l.active = make(map[T]*_luxoAwaitSaveTicket)
	}
	ticket = &_luxoAwaitSaveTicket{done: make(chan struct{})}
	l.active[key] = ticket
	return ticket, nil
}

func (l *_luxoAwaitSaveLocks[T]) release(key T, ticket *_luxoAwaitSaveTicket, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.active[key] == ticket && ticket.err == nil {
		ticket.err = err
		// Keep failures until the batch ends to cover a waiter that
		// arrives before TaskGroup has propagated cancellation.
		if err == nil {
			delete(l.active, key)
		}
		close(ticket.done)
	}
}

func _luxoWaitForSave(ctx context.Context, wait *_luxoAwaitSaveTicket) error {
	select {
	case <-wait.done:
		if wait.err != nil {
			return wait.err
		}
	case <-ctx.Done():
	}
	return ctx.Err()
}
`

func (g *GeneratorContext) generateAwaitInstanceSave(b *strings.Builder, plan *instanceSavePlan) {
	model := plan.model
	primary := primaryKeyField(model)
	key := str.Capitalize(primary.Name)
	staged := "_luxoAwaitSave" + model.Name
	auto := automaticUpdateField(plan.fields, model.Directives)
	fmt.Fprintf(b, "type %s struct {\nkey %s\nwrites, prior [%d]uint64\n", staged, resolveGoType(primary.Type), plan.wordCount())
	for _, field := range plan.setters {
		fmt.Fprintf(b, "%s %s\n", str.Capitalize(field.Name), resolveGoType(field.Type))
	}
	if auto != nil {
		fmt.Fprintf(b, "%s %s\n", str.Capitalize(auto.Name), resolveGoType(auto.Type))
	}
	b.WriteString("}\n\n")
	generateAwaitSaveCapture(b, plan, auto, staged, key)
	g.generateAwaitSaveExec(b, plan, staged)
	generateAwaitSaveApply(b, plan, auto, staged, key)
}

func generateAwaitSaveCapture(b *strings.Builder, plan *instanceSavePlan, auto *ast.FieldDecl, staged, key string) {
	name := plan.model.Name
	primary := primaryKeyField(plan.model)
	plan.write(b, "func (value *%s) _luxoSaveAwaitCapture() (captured %s, err error) {\n", name, staged)
	plan.write(b, "if value == nil { return captured, fmt.Errorf(%q) }; if (value._luxoSaveHasSnapshot || value._luxoSaveConstructed) && !(%s) { return captured,fmt.Errorf(%q) }\n", "save "+name+": nil model", plan.bitTest("value", "Loaded", plan.index[primary.Name]), "save "+name+": primary key was not loaded or explicitly constructed")
	plan.write(b, "if value._luxoSaveHasSnapshot && value.%s != value._luxoSaveOriginal.%s { return captured,fmt.Errorf(%q) }\n", key, key, "save "+name+": primary key cannot change")
	fmt.Fprintf(b, "captured.key = value.%s\n", key)
	for _, field := range plan.setters {
		name := str.Capitalize(field.Name)
		plan.write(b, "if value._luxoSaveChanged%s() {\n", name)
		index := plan.index[field.Name]
		fmt.Fprintf(b, "captured.writes[%d] |= uint64(1) << %d\n", index/64, index%64)
		fmt.Fprintf(b, "captured.%s = value.%s\n", name, name)
		writeSaveClone(b, "captured."+name, "value."+name, field.Type, "")
		b.WriteString("}\n")
	}
	if auto != nil {
		name := str.Capitalize(auto.Name)
		fmt.Fprintf(b, "captured.%s = value.%s\n", name, name)
		writeSaveClone(b, "captured."+name, "value."+name, auto.Type, "")
	}
	// Hand off the explicit marks at the same time as the input snapshot.
	// A later same-value DSL assignment then gets a fresh explicit mark.
	plan.write(b, "if captured.writes != ([%d]uint64{}) {\ncaptured.prior = value._luxoSaveExplicit\nvalue._luxoSaveExplicit = [%d]uint64{}\n}\nreturn captured, nil\n}\n\n", plan.wordCount(), plan.wordCount())
}

func (g *GeneratorContext) generateAwaitSaveExec(b *strings.Builder, plan *instanceSavePlan, staged string) {
	name := plan.model.Name
	plan.write(b, "func (client *%sClient) _luxoSaveAwaitExec(ctx context.Context, captured *%s) (*%s, error) {\nbuilder := new%sUpdateBuilder(client.db,%q,captured.key)\n", name, staged, name, name, g.sqlTable(name))
	for _, field := range plan.setters {
		name := str.Capitalize(field.Name)
		index := plan.index[field.Name]
		fmt.Fprintf(b, "if captured.writes[%d] & (uint64(1) << %d) != 0 {\n", index/64, index%64)
		value := "captured." + name
		if hasDirective(field.Directives, "beforeSave") {
			fmt.Fprintf(b, "input := %s\n", value)
			writeSaveClone(b, "input", value, field.Type, "")
			value = "input"
		}
		fmt.Fprintf(b, "builder.Set%s(%s)\n}\n", name, value)
	}
	b.WriteString("updated, err := builder.Exec(ctx)\nif err != nil { return nil,err }\nif updated == nil { return nil,fmt.Errorf(\"save: record no longer exists\") }\nreturn updated,nil\n}\n\n")
}

func generateAwaitSaveApply(b *strings.Builder, plan *instanceSavePlan, auto *ast.FieldDecl, staged, key string) {
	name := plan.model.Name
	plan.write(b, "func (captured *%s) restore(value *%s) {\nfor word,bits := range captured.prior { value._luxoSaveExplicit[word] |= bits }\n}\n\n", staged, name)
	plan.write(b, "func (captured *%s) apply(value, updated *%s, err error) {\nif err != nil { captured.restore(value); return }\n", staged, name)
	for _, field := range plan.setters {
		index := plan.index[field.Name]
		fmt.Fprintf(b, "if captured.writes[%d] & (uint64(1) << %d) != 0 {\n", index/64, index%64)
		writeAwaitSaveField(b, plan, field)
		name := str.Capitalize(field.Name)
		// Advance the persisted baseline even when a later local edit
		// keeps the live value dirty for the next save.
		plan.write(b, "value._luxoSaveOriginal.%s = updated._luxoSaveOriginal.%s\n}\n", name, name)
	}
	if auto != nil {
		writeAwaitSaveField(b, plan, auto)
	}
	plan.write(b, "%s\nvalue._luxoSaveOriginal.%s = captured.key\nvalue._luxoSaveHasSnapshot = true\n}\n\n", plan.bitSet("value", "Loaded", plan.index[primaryKeyField(plan.model).Name]), key)
}

func writeAwaitSaveField(b *strings.Builder, plan *instanceSavePlan, field *ast.FieldDecl) {
	name, index := str.Capitalize(field.Name), plan.index[field.Name]
	value, captured := "value."+name, "captured."+name
	fmt.Fprintf(b, "if !(%s) && !func() bool {\n", plan.bitTest("value", "Explicit", index))
	typ := field.Type
	if typ.Nullable && !typ.IsList {
		fmt.Fprintf(b, "if (%s == nil) != (%s == nil) { return true }; if %s == nil { return false }\n", value, captured, value)
		copy := *typ
		copy.Nullable = false
		writeSaveCompare(b, "(*"+value+")", "(*"+captured+")", &copy, "")
	} else {
		writeSaveCompare(b, value, captured, typ, "")
	}
	fmt.Fprintf(b, "return false\n}() { %s = updated.%s }; %s\n", value, name, plan.bitSet("value", "Loaded", index))
}
