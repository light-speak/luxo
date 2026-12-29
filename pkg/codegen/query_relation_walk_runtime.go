package codegen

import (
	"slices"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
)

type runtimeRelationWalk struct {
	loop           *ast.ForStmt
	model          string
	fields         []string
	reads          map[*ast.MemberExpr]runtimeRelationRead
	moves          map[ast.Stmt]relationWalkMove
	channelAdvance *ast.MemberExpr
	returned       *ast.ReturnStmt
	returnDepth    int
	aliases        int
	memos          int
	memoEdges      []string
	coveredBy      map[int][]int
	retainsAlias   bool
}

type runtimeRelationRead struct {
	receiver ast.Expr
	depth    int
	fields   int
	memo     int
	carry    bool
	edge     string
}

// Reads of the same relation path can fetch their union of terminal stored
// columns without prefetching unrelated paths.
type relationWalkFieldGroup struct {
	prefix []string
	paths  [][]string
	carry  bool
}

func (c *compiler) planRuntimeRelationWalk(walk relationWalk, demand *loadDemand) bool {
	relations := c.generator.analyzeRelations(c.models[demand.model], c.enums)
	for _, read := range walk.reads.reads {
		key := relationWalkKey(relations, read.path[0])
		if key == "" {
			return false
		}
		walk.reads.addColumn(key)
	}

	plan := &runtimeRelationWalk{
		loop: walk.loop, model: demand.model, moves: walk.reads.moves,
		aliases: walk.reads.aliases, retainsAlias: walk.reads.retainsAlias,
		returned: walk.returned, returnDepth: walk.returnDepth,
	}
	if walk.channel {
		plan.channelAdvance = walk.advance
	}
	plan.planReads(walk.reads)
	demand.paths = make([][]string, 0, len(walk.reads.columns))
	for _, column := range walk.reads.columns {
		demand.paths = append(demand.paths, []string{column})
	}
	if plan.returned != nil {
		demand.addClientPath(nil, nil)
	}
	c.relationWalk = plan
	return true
}

func relationWalkKey(relations []Relation, edge string) string {
	for _, relation := range relations {
		if relation.FieldName == edge && relation.Type != Via {
			return relation.LocalKey
		}
	}
	return ""
}

func (walk *runtimeRelationWalk) planReads(planned relationWalkReads) {
	walk.reads = make(map[*ast.MemberExpr]runtimeRelationRead, len(planned.reads))
	var groups []relationWalkFieldGroup
	memos := make(map[string]int)
	for _, read := range planned.reads {
		if !read.carry {
			edge := read.path[0]
			if _, present := memos[edge]; !present {
				memos[edge] = len(memos) + 1
			}
		}
	}
	for _, read := range planned.reads {
		var index int
		groups, index = relationWalkFieldsForRead(groups, planned.columns, read)
		walk.reads[read.member] = runtimeRelationRead{
			receiver: read.receiver, depth: read.depth, fields: index,
			memo: memos[read.path[0]], carry: read.carry, edge: str.Capitalize(read.path[0]),
		}
	}
	walk.memos = len(memos)
	// A retained alias can independently reload part of a previously
	// resolved tree. Only a closed cursor can reuse a broader read.
	if walk.memos != 0 && walk.aliases == 0 {
		if walk.returned == nil {
			walk.planCarryReuse(groups)
		} else {
			walk.memoEdges = make([]string, walk.memos)
			for edge, slot := range memos {
				walk.memoEdges[slot-1] = edge
			}
		}
	}
	walk.fields = make([]string, len(groups))
	for index, group := range groups {
		if walk.returned != nil && group.carry {
			walk.fields[index] = group.responseFields()
		} else {
			walk.fields[index] = compileSelectionLiteral(pruneSelectionPrefixes(group.paths))
		}
	}
}

// A deeper read already visits every shorter prefix. Ask for the
// stored carry columns along those visits so the shorter read can reuse it.
func (walk *runtimeRelationWalk) planCarryReuse(groups []relationWalkFieldGroup) {
	for index := range groups {
		carry := &groups[index]
		if !carry.carry {
			continue
		}
		for other := range groups {
			loaded := &groups[other]
			if len(loaded.prefix) <= len(carry.prefix) || !slices.Equal(loaded.prefix[:len(carry.prefix)], carry.prefix) {
				continue
			}
			loaded.paths = append(loaded.paths, carry.paths...)
			if walk.coveredBy == nil {
				walk.coveredBy = make(map[int][]int)
			}
			walk.coveredBy[index] = append(walk.coveredBy[index], other)
		}
	}
}

const relationWalkResponseFields = "_relationWalkResponseFields"
const relationWalkResponseProjection = "_relationWalkResponseProjection"

func (group relationWalkFieldGroup) responseFields() string {
	var fields strings.Builder
	for _, edge := range group.prefix {
		fields.WriteString("[]*selection.Field{{Name: ")
		fields.WriteString(strconv.Quote(edge))
		fields.WriteString(", Children: ")
	}
	fields.WriteString("selection.Merge(")
	leaf := make([][]string, len(group.paths))
	for index, path := range group.paths {
		leaf[index] = path[len(group.prefix):]
	}
	fields.WriteString(compileSelectionLiteral(pruneSelectionPrefixes(leaf)))
	fields.WriteString(", " + relationWalkResponseFields + ")")
	fields.WriteString(strings.Repeat("}}", len(group.prefix)))
	return fields.String()
}

func relationWalkFieldsForRead(groups []relationWalkFieldGroup, columns []string, read relationWalkRead) ([]relationWalkFieldGroup, int) {
	prefix := read.path
	if !read.carry {
		prefix = prefix[:len(prefix)-1]
	}
	index := slices.IndexFunc(groups, func(group relationWalkFieldGroup) bool {
		return slices.Equal(group.prefix, prefix)
	})
	if index < 0 {
		index = len(groups)
		groups = append(groups, relationWalkFieldGroup{prefix: prefix})
	}
	group := &groups[index]
	if !read.carry {
		group.paths = append(group.paths, read.path)
	} else if !group.carry {
		group.carry = true
		for _, column := range columns {
			group.paths = append(group.paths, slices.Concat(prefix, []string{column}))
		}
	}
	return groups, index
}

const runtimeRelationWalkDepth = "_relationWalkDepth"
const runtimeRelationWalkAliases = "_relationWalkAliases"
const runtimeRelationWalkLoaded = "_relationWalkLoaded"
const runtimeRelationWalkLookup = "_relationWalkLookup"

func (walk *runtimeRelationWalk) writeResponseProjection(c *compiler, b *strings.Builder) {
	if walk.returned == nil {
		return
	}
	b.WriteString("\t" + relationWalkResponseProjection + " := selection.ReadProjection")
	c.writeModelReadProjection(b, c.models[walk.model], true)
	b.WriteByte('\n')
}

func (walk *runtimeRelationWalk) compileFields(c *compiler) {
	c.write("%s := max(0, MaxRelationDepth)", runtimeRelationWalkDepth)
	if walk.returned != nil {
		c.write("%s := %s.Select(req.Select)", relationWalkResponseFields, relationWalkResponseProjection)
	}
	if walk.aliases != 0 {
		c.write("var %s [%d]int", runtimeRelationWalkAliases, walk.aliases)
	}
	if walk.memos != 0 {
		walk.compileMemoSlots(c)
	}
	if len(walk.fields) == 1 {
		c.write("%s := %s", relationWalkFields, walk.fields[0])
		return
	}
	c.write("%s := [...][]*selection.Field{", relationWalkFields)
	for _, fields := range walk.fields {
		c.write("\t%s,", fields)
	}
	c.write("}")
}

func (walk *runtimeRelationWalk) compileMemoSlots(c *compiler) {
	c.write("type %s struct { fields, depth int; absent bool }", runtimeRelationWalkLookup)
	if walk.retainsAlias {
		c.write("var %s [%d]map[*%s]%s", runtimeRelationWalkLoaded, walk.memos, walk.model, runtimeRelationWalkLookup)
	} else {
		c.write("var %s [%d]struct { value *%s; read %s }", runtimeRelationWalkLoaded, walk.memos, walk.model, runtimeRelationWalkLookup)
	}
	// Lowering can omit every use of a statically unreachable side read.
	c.write("_ = %s", runtimeRelationWalkLoaded)
}

func (walk *runtimeRelationWalk) fieldsFor(index int) string {
	if len(walk.fields) == 1 {
		return relationWalkFields
	}
	return relationWalkFields + "[" + strconv.Itoa(index) + "]"
}

func relationWalkDepthFor(index int) string {
	if index == 0 {
		return runtimeRelationWalkDepth
	}
	return runtimeRelationWalkAliases + "[" + strconv.Itoa(index-1) + "]"
}

func (walk *runtimeRelationWalk) compileMove(c *compiler, statement ast.Stmt) {
	move, tracked := walk.moves[statement]
	if !tracked {
		return
	}
	source := relationWalkDepthFor(move.source.binding)
	if move.source.hops != 0 {
		source = "max(0, " + source + "-" + strconv.Itoa(move.source.hops) + ")"
	}
	c.write("%s = %s", relationWalkDepthFor(move.destination), source)
}

func (walk *runtimeRelationWalk) hasRead(expression ast.Expr) bool {
	found := false
	ast.WalkExpr(expression, func(expr ast.Expr) {
		if member, ok := expr.(*ast.MemberExpr); ok {
			_, read := walk.reads[member]
			found = found || read
		}
	})
	return found
}

func (walk *runtimeRelationWalk) compileRead(c *compiler, member *ast.MemberExpr) bool {
	read, planned := walk.reads[member]
	if !planned {
		return false
	}
	receiver := c.compileMaterializedValue(read.receiver, &ast.TypeRef{Name: walk.model, Nullable: true})
	depth := relationWalkDepthFor(read.depth)
	if read.memo != 0 {
		walk.compileMemoizedRead(c, read, receiver, depth)
	} else {
		walk.compileResolve(c, receiver, walk.fieldsFor(read.fields), depth)
	}
	if member == walk.channelAdvance {
		c.write("%s = max(0, %s-1)", runtimeRelationWalkDepth, runtimeRelationWalkDepth)
	}
	// Consume a side read before another read can populate the same relation.
	return !read.carry
}

func (walk *runtimeRelationWalk) compileMemoizedRead(c *compiler, read runtimeRelationRead, receiver, depth string) {
	receiver = c.captureExpressionValue(read.receiver, receiver, "")
	slot, entry, different := walk.memoEntry(c, read.memo-1, receiver)
	fields := read.fields + 1
	var coverage strings.Builder
	if read.carry {
		for _, other := range walk.coveredBy[read.fields] {
			coverage.WriteString(" && " + entry + ".fields != " + strconv.Itoa(other+1))
		}
	}
	c.write("if %s != nil && (%s || (%s.fields != %d%s && !%s.absent) || %s.depth != %s) {",
		receiver, different, entry, fields, coverage.String(), entry, entry, depth)
	indent := c.indent
	c.indent += "\t"
	walk.compileResolve(c, receiver, walk.fieldsFor(read.fields), depth)
	walk.saveRead(c, slot, receiver, read.edge, depth, fields)
	c.indent = indent
	c.write("}")
}

func (walk *runtimeRelationWalk) memoEntry(c *compiler, index int, receiver string) (slot, entry, different string) {
	slot = runtimeRelationWalkLoaded + "[" + strconv.Itoa(index) + "]"
	if !walk.retainsAlias {
		return slot, slot + ".read", slot + ".value != " + receiver
	}
	c.resultTmp++
	entry = "_relationRead" + strconv.Itoa(c.resultTmp)
	c.write("%s := %s[%s]", entry, slot, receiver)
	return slot, entry, entry + ".fields == 0"
}

func (walk *runtimeRelationWalk) saveRead(c *compiler, slot, receiver, edge, depth string, fields int) {
	target := slot + ".read"
	if walk.retainsAlias {
		c.write("if %s == nil { %s = make(map[*%s]%s) }", slot, slot, walk.model, runtimeRelationWalkLookup)
		target = slot + "[" + receiver + "]"
	} else {
		c.write("%s.value = %s", slot, receiver)
	}
	// A missing first edge is complete for any projection from this cursor.
	c.write("%s = %s{fields: %d, depth: %s, absent: %s.%s == nil}",
		target, runtimeRelationWalkLookup, fields, depth, receiver, edge)
}

func (walk *runtimeRelationWalk) compileResponse(c *compiler, returned *ast.ReturnStmt) {
	if returned != walk.returned {
		return
	}
	receiver := c.compileMaterializedValue(returned.Value, &ast.TypeRef{Name: walk.model, Nullable: true})
	depth, fields := relationWalkDepthFor(walk.returnDepth), "req.Select"
	if len(walk.memoEdges) != 0 {
		receiver = c.captureExpressionValue(returned.Value, receiver, "")
		fields = walk.compileResponseFields(c, receiver, depth)
	}
	walk.compileResolve(c, receiver, fields, depth)
	c.computedReady = false
}

func (walk *runtimeRelationWalk) compileResponseFields(c *compiler, receiver, depth string) string {
	const fields = "_relationWalkResultFields"
	c.write("%s := req.Select", fields)
	c.write("if %s != nil {", receiver)
	indent := c.indent
	c.indent += "\t"
	for index, edge := range walk.memoEdges {
		_, entry, different := walk.memoEntry(c, index, receiver)
		loaded := relationWalkFields
		if len(walk.fields) != 1 {
			loaded += "[" + entry + ".fields-1]"
		}
		c.write("if !(%s) && %s.depth == %s {", different, entry, depth)
		c.write("\t%s = selection.WithoutLoadedRelation(%s, %s, %q, %s.absent)", fields, fields, loaded, edge, entry)
		c.write("}")
	}
	c.indent = indent
	c.write("}")
	return fields
}

func (walk *runtimeRelationWalk) compileResolve(c *compiler, receiver, fields, depth string) {
	c.write("if err := resolve%sRelations(ctx, app, %s, %s, %s); err != nil {", walk.model, receiver, fields, depth)
	c.writeErrorReturn("\t", "err")
	c.write("}")
}
