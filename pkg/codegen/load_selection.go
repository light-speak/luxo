package codegen

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

// A projection belongs to one load expression, not a source variable name.
type loadProjection struct {
	logic           string
	client          bool
	responseOnly    bool
	shared          bool
	relationWalk    bool
	storedBatch     bool
	columns         [][]string
	clientSelection *loadSelectionMapping
}

type loadSelectionMapping struct {
	paths    []loadClientPath
	branches *nativeBranches
}

type loadClientPath struct{ source, response []string }

func (projection loadProjection) singleColumn() string {
	if len(projection.columns) == 1 && len(projection.columns[0]) == 1 {
		return projection.columns[0][0]
	}
	return ""
}

func projectionForDemand(demand *loadDemand, paths [][]string) loadProjection {
	projection := demand.clientProjection()
	projection.columns = paths
	projection.logic = "nil"
	if !demand.whole {
		if branches := demand.branches(); branches != nil {
			projection.logic = compileNativeSelection(paths, branches)
			projection.shared = true
		} else {
			projection.logic = compileSelectionLiteral(paths)
		}
	}
	return projection
}

func (demand *loadDemand) clientProjection() loadProjection {
	return loadProjection{client: demand.client, responseOnly: demand.responseOnly, clientSelection: demand.clientPaths()}
}

// Batch functions receive immutable selection metadata. Bind fixed projections
// once per handler, retaining request-specific client selection at each call.
func (g *GeneratorContext) writeLoadProjectionBindings(b *strings.Builder, body *ast.Block, projections map[*ast.NamedArg]loadProjection) {
	if len(projections) == 0 {
		return
	}
	index := 0
	ast.WalkExprs(body, func(expr ast.Expr) {
		call, ok := expr.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 || g.writebackFields(call) != "" {
			return
		}
		projection, ok := projections[call.Args[0]]
		if !ok {
			return
		}
		model, _ := directLoadModel(call)
		plan := g.storedBatchProjectionName(model)
		projection.storedBatch = plan != ""
		if projection.logic == "[]*selection.Field{}" || !projection.storedBatch && projection.client && projection.singleColumn() != "" {
			projections[call.Args[0]] = projection
			return
		}
		projection.logic = selectStoredBatchProjection(plan, projection.logic)
		name := fmt.Sprintf("_loadFields%d", index)
		index++
		fmt.Fprintf(b, "\t%s := %s\n", name, projection.logic)
		projection.logic = name
		projections[call.Args[0]] = projection
	})
}

func (g *GeneratorContext) storedBatchProjectionName(model string) string {
	if g == nil || g.bindingPlan == nil {
		return ""
	}
	if plan := g.bindingPlan.storedBatch; plan != nil && plan.views[model] {
		return plan.prefix + model
	}
	return ""
}

func selectStoredBatchProjection(plan, fields string) string {
	if plan == "" || fields == "[]*selection.Field{}" {
		return fields
	}
	if fields == "nil" {
		return plan + ".Stored"
	}
	return plan + ".Select(" + fields + ")"
}

type loadOrigin struct {
	demand *loadDemand
	path   []string
}

// A read may be stored in a record and sent over a channel. Pack these
// independent uses together so ordinary reads keep the same allocation size.
type loadUsage uint8

const (
	loadStored loadUsage = 1 << iota
	loadChannelPayload
	loadChannelReference
	loadChannelRecord
	loadChannelEscapes
	loadRelationWalk
)

func (d *loadDemand) usedAs(usage loadUsage) bool {
	return d.usage&usage != 0
}

type loadDemand struct {
	model          string
	paths          [][]string
	usage          loadUsage
	client         bool
	whole          bool
	responseOnly   bool // This read can defer client aggregates until the response.
	opaqueMembers  bool // Native model fields have unknown origins until assigned.
	nativeSummary  bool // Multiple unopened descendants may share this typed slot.
	nativeIndirect bool // Reached by a native return without a source-level member read.
	nativeList     bool // A native call can return pointers to rows of this query.
	object         *loadObject
	mapping        *loadSelectionMapping
}

type loadReturnFlow struct {
	public  bool
	origins []loadOrigin
}

// A record can carry a model across a native call without being a
// database model itself. Keep the two declaration tables distinct.
type querySources struct {
	models    map[string]*ast.ModelDecl
	records   map[string]*ast.TypeDecl
	functions map[string]*ast.FnDecl
}

func (g *GeneratorContext) querySources(models map[string]*ast.ModelDecl, functions map[string]*ast.FnDecl) querySources {
	s := querySources{models: models, functions: functions}
	if g != nil {
		s.records = g.typeDeclarations
	}
	return s
}

type loadDemandAnalysis struct {
	records        map[string]*ast.TypeDecl
	models         map[string]*ast.ModelDecl
	resultType     *ast.TypeRef
	demands        map[*ast.NamedArg]*loadDemand
	scopes         []map[string][]loadOrigin
	queries        queryDemands
	sites          aggregateSites
	parameterReads map[*ast.FnDecl][]*loadDemand
	functions      map[string]*ast.FnDecl
	loopYields     []loadOrigin
	presenceReads  []loadOrigin
	objectStorage  bool
	storageWrites  bool
	channels       *loadChannelFlow
	controlDepth   int
	valueReturns   loadReturnFlow
	params         []*ast.ParamDecl
	external       map[*loadObject]bool
	nativeState    *loadNativeState
	repeated       *loadRepetition
	writebacks     *loadWritebacks
	awaitTypes     generationTypes
}

// Key the analysis by the read expression. Reusing a builder does not
// merge the field needs of different reads. SQL and relation hydration
// share one traversal so they agree on the origin of every value.
type queryDemands map[ast.Expr]*loadDemand

func analyzeQueryDemand(body *ast.Block, resultType *ast.TypeRef, models map[string]*ast.ModelDecl, functions map[string]*ast.FnDecl, params ...*ast.ParamDecl) queryDemands {
	return aggregateSites(nil).analyzeQueries(body, resultType, querySources{models: models, functions: functions}, params...)
}

func (sites aggregateSites) analyzeQueries(body *ast.Block, resultType *ast.TypeRef, sources querySources, params ...*ast.ParamDecl) queryDemands {
	models, functions := sources.models, sources.functions
	found := false
	storage, writes := walkLoadInputs(body, func(expr ast.Expr) {
		if call, ok := expr.(*ast.CallExpr); ok && !found {
			found = selectedQuerySource(call, models, functions) != ""
		}
	})
	if !found {
		return nil
	}
	if !writes {
		params = nil
	}
	analysis := loadDemandAnalysis{records: sources.records, models: models, resultType: resultType, functions: functions,
		objectStorage: storage, storageWrites: writes, queries: make(queryDemands), params: params, sites: sites}
	analysis.rootBlock(body, resultType != nil)
	return analysis.queries
}

func queryColumnArguments(paths [][]string) string {
	var names []string
	for _, path := range paths {
		if !slices.Contains(names, path[0]) {
			names = append(names, path[0])
		}
	}
	slices.Sort(names)
	var out strings.Builder
	for _, name := range names {
		out.WriteString(", ")
		out.WriteString(strconv.Quote(name))
	}
	return out.String()
}

func (c *compiler) compiledQueryColumns(model string, projection loadProjection, client string) string {
	g := c.generator
	if g == nil {
		g = defaultGenerator()
	}
	if g.querySQLSelectors == nil {
		g.querySQLSelectors = make(map[string]bool)
	}
	g.querySQLSelectors[model] = true
	if !projection.client {
		client = "[]*selection.Field{}"
	} else {
		client = compiledClientSelection(projection, client)
	}
	selector := "select" + model + "SQLColumns"
	if hasPrivateSQLFields(c.models[model]) {
		selector = "(*" + model + ")(nil).loadSQLColumns"
	}
	return selector + "(" + client + queryColumnArguments(projection.columns) + ")"
}

// A helper or writeback can receive a graph with shared descendants.
// Preserve that sharing even when this particular callee has no branches.
func readSelectionMerge(client string) string {
	if client == "req.Select" {
		return "selection.Merge("
	}
	return "selection.MergeReadOnly("
}

func compiledClientSelection(projection loadProjection, client string) string {
	if projection.clientSelection == nil {
		return client
	}
	var expression strings.Builder
	paths := projection.clientSelection.paths
	for index := 1; index < len(paths); index++ {
		expression.WriteString(readSelectionMerge(client))
	}
	for index, path := range paths {
		if index > 0 {
			expression.WriteString(", ")
		}
		for _, field := range path.source {
			expression.WriteString("[]*selection.Field{{Name: ")
			expression.WriteString(strconv.Quote(field))
			expression.WriteString(", Children: ")
		}
		if len(path.response) == 0 {
			expression.WriteString(client)
		} else {
			expression.WriteString("selection.At(")
			expression.WriteString(client)
			for _, field := range path.response {
				expression.WriteString(", ")
				expression.WriteString(strconv.Quote(field))
			}
			expression.WriteByte(')')
		}
		for range path.source {
			expression.WriteString("}}")
		}
		if index > 0 {
			expression.WriteByte(')')
		}
	}
	return expression.String()
}

func selectedQuerySource(call *ast.CallExpr, models map[string]*ast.ModelDecl, functions map[string]*ast.FnDecl) string {
	if ident, ok := call.Func.(*ast.Ident); ok && functions[ident.Name] != nil {
		fn := functions[ident.Name]
		if isCompiledLocalFunction(fn) && fn.ReturnType != nil && inferred.StructuredType(fn.ReturnType.Name) {
			return fn.ReturnType.Name
		}
		return ""
	}
	if name, load := directLoadModel(call); load && modelHasStoredRelations(models[name], models) {
		return name
	}
	return selectedQueryModel(call, models)
}

func selectedQueryModel(call *ast.CallExpr, models map[string]*ast.ModelDecl) string {
	var object ast.Expr
	switch target := call.Func.(type) {
	case *ast.MemberExpr:
		if target.DeclaredField || target.Object == nil || target.Object.IsListType() {
			return ""
		}
		switch target.Field {
		case "first", "all", "find", "findFirst", "findMany":
			object = target.Object
		default:
			return ""
		}
	case *ast.Ident:
		model, _ := functionFindModel(call)
		if model == nil {
			return ""
		}
		object = model
	default:
		return ""
	}
	// A local builder may shadow a model name. Prefer the resolved
	// result, then the receiver type for partially annotated trees.
	if name := call.GetTypeTag(); call.IsModelType() && !call.IsQueryBuilderType() && models[name] != nil {
		return name
	}
	if object.IsQueryBuilderType() {
		name := ast.QueryReceiverModelName(object)
		if models[name] == nil {
			return ""
		}
		return name
	}
	if root, ok := object.(*ast.Ident); ok && models[root.Name] != nil {
		return root.Name
	}
	return ""
}

// Apply columns only after all filters and await snapshots are prepared.
// A missing analysis (such as a manually assembled AST) keeps the full read.
func (c *compiler) projectQuery(b *strings.Builder, model string, expr ast.Expr) {
	demand := c.querySelections[expr]
	if demand == nil {
		return
	}
	if demand.usedAs(loadRelationWalk) {
		fmt.Fprintf(b, ".Select(%s...)", c.compiledQueryColumns(model, loadProjection{client: true}, relationWalkFields))
		return
	}
	// A SQL terminal needs column paths, never a generated selection tree.
	projection := demand.clientProjection()
	projection.columns = pruneSelectionPrefixes(demand.paths)
	declaration := c.models[model]
	if !projection.client && c.writeStoredColumns(b, declaration, projection.columns) {
		return
	}
	// A caller can pass business-only columns in both return and writeback
	// projections. Raw request fields still go through the public selector.
	client := c.generator.writebackFields(expr)
	fromCaller := client != "" || c.clientSelection == functionSelectionParameter
	if client == "" {
		client = c.clientSelection
	}
	if client == "" {
		client = "req.Select"
	}
	if len(projection.columns) != 0 && projection.singleColumn() != primaryKeyFieldName(declaration) {
		fmt.Fprintf(b, ".Select(%s...)", c.compiledQueryColumns(model, projection, client))
		return
	}
	// Selectors include a declared primary key even for a presence check.
	selector := "select" + model + "SQLColumns"
	if fromCaller && hasPrivateSQLFields(declaration) {
		selector = "(*" + model + ")(nil).loadSQLColumns"
	}
	fmt.Fprintf(b, ".Select(%s(%s)...)", selector, compiledClientSelection(projection, client))
}

// Resolve known fields at compile time. Listeners and other non-client reads
// can project relationship keys without relying on an API selector signature.
func (c *compiler) writeStoredColumns(b *strings.Builder, model *ast.ModelDecl, paths [][]string) bool {
	g := c.generator
	if g == nil {
		g = defaultGenerator()
	}
	var keys map[string]string
	var storage [8]string
	columns := storage[:0]
	for _, path := range paths {
		field := modelField(model, path[0])
		if field == nil {
			return false
		}
		name := field.Name
		if field.Computed != nil || isRelationField(field, c.enums) {
			if keys == nil {
				keys = make(map[string]string)
				g.collectProjectionKeys(keys, model, c.enums)
			}
			name = keys[name]
		}
		if name != "" && !slices.Contains(columns, name) {
			columns = append(columns, name)
		}
	}
	if key := declaredKeyName(model.Fields); key != "" && !slices.Contains(columns, key) {
		columns = append(columns, key)
	}
	b.WriteString(".Select(")
	for i, name := range columns {
		if i != 0 {
			b.WriteString(", ")
		}
		b.WriteString(strconv.Quote(g.sqlColumn(name)))
	}
	b.WriteByte(')')
	return true
}

func analyzeLoadProjections(body *ast.Block, models map[string]*ast.ModelDecl, resultType *ast.TypeRef) map[*ast.NamedArg]loadProjection {
	return queryDemands(nil).loadProjections(body, querySources{models: models}, resultType)
}

func (queries queryDemands) loadProjections(body *ast.Block, sources querySources, resultType *ast.TypeRef) map[*ast.NamedArg]loadProjection {
	models, functions := sources.models, sources.functions
	var projections map[*ast.NamedArg]loadProjection
	found := false
	storage, writes := walkLoadInputs(body, func(expr ast.Expr) {
		name, load := directLoadModel(expr)
		if !load {
			return
		}
		// For computed models the query plan already includes helper returns,
		// local business reads and any deferred response paths.
		if demand := queries[expr]; resultType != nil && demand != nil && modelHasComputedAggregates(models[name]) {
			call := expr.(*ast.CallExpr)
			if len(call.Args) == 0 {
				return
			}
			if projections == nil {
				projections = make(map[*ast.NamedArg]loadProjection)
			}
			projections[call.Args[0]] = projectionForDemand(demand, pruneSelectionPrefixes(demand.paths))
			return
		}
		found = true
	})
	if !found {
		return projections
	}
	analysis := loadDemandAnalysis{records: sources.records, models: models, resultType: resultType, demands: make(map[*ast.NamedArg]*loadDemand),
		functions: functions, objectStorage: storage, storageWrites: writes}
	if storage && writes {
		for _, demand := range queries {
			if demand.nativeList {
				analysis.nativeState = &loadNativeState{queries: queries}
				break
			}
		}
	}
	result := analysis.rootBlock(body, resultType != nil)
	if resultType == nil {
		analysis.consume(result)
	}
	if projections == nil {
		projections = make(map[*ast.NamedArg]loadProjection, len(analysis.demands))
	}
	for argument, demand := range analysis.demands {
		if _, planned := projections[argument]; !planned {
			projections[argument] = projectionForDemand(demand, pruneSelectionPrefixes(demand.paths))
		}
	}
	return projections
}

func (a *loadDemandAnalysis) block(body *ast.Block, bindings map[string][]loadOrigin, lastValue, publicReturn bool) []loadOrigin {
	if body == nil {
		return nil
	}
	if bindings == nil {
		bindings = make(map[string][]loadOrigin)
	}
	parent := a.valueReturns
	a.valueReturns = loadReturnFlow{public: publicReturn}
	a.scopes = append(a.scopes, bindings)
	var result []loadOrigin
	for index, statement := range body.Stmts {
		if value, ok := statement.(*ast.ExprStmt); ok && lastValue && index == len(body.Stmts)-1 {
			result = append(result, a.expression(value.Expr)...)
			if publicReturn {
				a.returnedAt(value.Expr, result, nil, nil)
			}
			continue
		}
		result = append(result, a.statement(statement, publicReturn)...)
		if projectionEndsBlock(statement) {
			break
		}
	}
	a.scopes = a.scopes[:len(a.scopes)-1]
	if len(a.scopes) == 0 && len(a.presenceReads) != 0 {
		a.resolvePresence()
	}
	result = append(result, a.valueReturns.origins...)
	a.valueReturns = parent
	return result
}

// A synchronous return or throw in an await body exits the caller after
// joining the tasks ahead of it. Other operations can still fall through.
func projectionEndsBlock(statement ast.Stmt) bool {
	if isHandlerTerminating(statement) {
		return true
	}
	if branch, ok := statement.(*ast.IfStmt); ok {
		condition, literal := branch.Condition.(*ast.Literal)
		return literal && condition.Kind == token.True && projectionBlockStops(branch.Then)
	}
	if await, ok := awaitProjectionTaskValue(statement).(*ast.AwaitExpr); ok {
		return projectionBlockStops(await.Body)
	}
	return false
}

func projectionBlockStops(body *ast.Block) bool {
	if body == nil {
		return false
	}
	for _, statement := range body.Stmts {
		if projectionEndsBlock(statement) {
			return true
		}
	}
	return false
}

func (a *loadDemandAnalysis) lookup(name string) ([]loadOrigin, bool) {
	for index := len(a.scopes) - 1; index >= 0; index-- {
		if value, exists := a.scopes[index][name]; exists {
			return value, true
		}
	}
	return nil, false
}

func (a *loadDemandAnalysis) statement(statement ast.Stmt, publicReturn bool) []loadOrigin {
	switch value := statement.(type) {
	case *ast.ValStmt:
		return a.declaration(value, publicReturn)
	case *ast.AssignStmt:
		a.assignment(value)
	case *ast.ReturnStmt:
		origins := a.expression(value.Value)
		if publicReturn {
			a.returnedAt(value.Value, origins, nil, nil)
		}
		return origins
	case *ast.ExprStmt:
		if await, ok := value.Expr.(*ast.AwaitExpr); ok {
			return a.discardAwait(await.Body, publicReturn)
		}
		// Evaluate effects and field reads; a discarded object is not a consumer
		// of its full contents (notably for standalone null guards).
		a.expression(value.Expr)
	case *ast.ThrowStmt:
		a.consume(a.expression(value.Error))
	case *ast.EmitStmt:
		for _, argument := range value.Args {
			a.consume(a.expression(argument.Value))
		}
	case *ast.IfStmt:
		a.consume(a.expression(value.Condition))
		return a.conditionalBlock(value.Then, nil, false, publicReturn)
	case *ast.ForStmt:
		return a.loop(value, false, publicReturn)
	}
	return nil
}

func (a *loadDemandAnalysis) declaration(declaration *ast.ValStmt, publicReturn bool) []loadOrigin {
	scope := a.scopes[len(a.scopes)-1]
	if await, ok := declaration.Value.(*ast.AwaitExpr); ok {
		return a.bindAwaitResults(scope, declaration, await, publicReturn)
	}
	origins := a.expression(declaration.Value)
	if channel := a.allocatedChannel(declaration); channel != nil {
		origins = channel
	}
	if len(declaration.Names) == 0 {
		scope[declaration.Name] = a.bindObject(origins, declaration.Value, declaration.Type)
		return nil
	}
	a.bindLoadAliases(scope, declaration.Names, origins, declaration.Value, declaration.Type)
	return nil
}

type loadAwaitResult struct {
	expression ast.Expr
	origins    []loadOrigin
}

func (a *loadDemandAnalysis) bindAwaitResults(scope map[string][]loadOrigin, declaration *ast.ValStmt, await *ast.AwaitExpr, publicReturn bool) []loadOrigin {
	names := loadDeclarationNames(declaration)

	// The tasks read the surrounding scope before any result is bound.
	var inline [2]loadAwaitResult
	results, returned := a.awaitResults(await.Body, inline[:0], publicReturn)
	if len(results) == 1 {
		result := results[0]
		a.bindLoadAliases(scope, names, result.origins, result.expression, declaration.Type)
		return returned
	}
	for index, name := range names {
		if name == "_" {
			continue
		}
		var bound []loadOrigin
		if index < len(results) {
			result := results[index]
			bound = a.bindObject(result.origins, result.expression, declaration.Type)
		}
		scope[name] = bound
	}
	return returned
}

func (a *loadDemandAnalysis) awaitResults(body *ast.Block, results []loadAwaitResult, publicReturn bool) ([]loadAwaitResult, []loadOrigin) {
	return a.awaitSequence(body, results, publicReturn, true)
}

func (a *loadDemandAnalysis) awaitPass(body *ast.Block, results []loadAwaitResult, publicReturn, collect bool, shadows loadAwaitShadows) ([]loadAwaitResult, []loadOrigin, map[string][]loadOrigin) {
	slot := 0
	var locals map[string][]loadOrigin
	var returned []loadOrigin
	a.controlDepth++
	parentDepth := len(a.scopes)
	for index, statement := range body.Stmts {
		shadows.hide(index)
		group := a.enterAwaitTask(body, index)
		if value, ok := statement.(*ast.ExprStmt); collect && ok {
			if value.Expr != nil {
				origins := a.expression(value.Expr)
				if slot == len(results) {
					results = append(results, loadAwaitResult{value.Expr, origins})
				} else if len(origins) > 0 {
					// Preserve tuple positions, including a task with no initial origin.
					results[slot].origins = mergeLoadOrigins(results[slot].origins, origins)
				}
				slot++
			}
		} else {
			// Only declarations bind names in this scope. A nested block
			// owns its bindings, and an assignment searches existing scopes.
			if _, local := statement.(*ast.ValStmt); local && locals == nil {
				locals = make(map[string][]loadOrigin)
				a.scopes = append(a.scopes, locals)
			}
			returned = append(returned, a.statement(statement, publicReturn)...)
		}
		if group != nil {
			group.leaveTask()
		}
		shadows.reveal(index)
	}
	a.scopes = a.scopes[:parentDepth]
	a.controlDepth--
	return results, returned, locals
}

func (a *loadDemandAnalysis) assignment(value *ast.AssignStmt) {
	if member, ok := value.Target.(*ast.MemberExpr); ok {
		base := a.expression(member.Object)
		origins := a.expression(value.Value)
		if a.assignObject(base, member, origins, value) {
			return
		}
		a.consume(origins)
		a.consume(a.expression(value.Target))
		return
	}
	origins := a.expression(value.Value)
	// Mutation may carry values across branches or loop iterations. Preserve
	// the complete declared object contract rather than dropping earlier reads.
	if target, ok := value.Target.(*ast.Ident); ok {
		for index := len(a.scopes) - 1; index >= 0; index-- {
			if previous, exists := a.scopes[index][target.Name]; exists {
				if a.assignObjectBinding(a.scopes[index], index, target, previous, origins, value) {
					return
				}
				a.consume(origins)
				a.consume(previous)
				a.scopes[index][target.Name] = append(slices.Clone(previous), origins...)
				return
			}
		}
	}
	// Member targets returned above. Semantic analysis permits no other
	// writable target, so there is no second target expression to consume.
	a.consume(origins)
}

func (a *loadDemandAnalysis) loop(loop *ast.ForStmt, lastValue, publicReturn bool) []loadOrigin {
	return a.repeatedCollection(loop, func(scope map[string][]loadOrigin) []loadOrigin {
		return a.conditionalBlock(loop.Body, scope, lastValue, publicReturn)
	})
}

func (a *loadDemandAnalysis) loopValue(loop *ast.ForStmt) []loadOrigin {
	previous := a.loopYields
	a.loopYields = nil
	// Ordinary nested loops share this target; value loops save their own target.
	result := a.repeatedCollection(loop, func(scope map[string][]loadOrigin) []loadOrigin {
		return a.loopValueBody(loop, scope)
	})
	result = append(result, a.loopYields...)
	a.loopYields = previous
	return result
}

func (a *loadDemandAnalysis) repeatedCollection(loop *ast.ForStmt, visit func(map[string][]loadOrigin) []loadOrigin) []loadOrigin {
	origins := a.expression(loop.Collection)
	if loop.Collection != nil && loop.Collection.GetTypeTag() == "Channel" {
		return a.repeatedBlock(nil, func(_ map[string][]loadOrigin) []loadOrigin {
			return visit(map[string][]loadOrigin{loop.VarName: a.receiveChannel(origins)})
		})
	}
	// Every batch loader already fetches its correlation keys. Presence/iteration
	// alone must not guess an external model's primary-key name.
	a.presence(origins)
	return a.repeatedBlock(map[string][]loadOrigin{loop.VarName: a.listElements(origins, loop.Collection)}, visit)
}

func (a *loadDemandAnalysis) loopValueBody(loop *ast.ForStmt, bindings map[string][]loadOrigin) []loadOrigin {
	if loop.Body == nil {
		return nil
	}
	a.controlDepth++
	a.scopes = append(a.scopes, bindings)
	defer func() {
		a.scopes = a.scopes[:len(a.scopes)-1]
		a.controlDepth--
	}()
	collect := !containsYield(loop.Body)
	for index, statement := range loop.Body.Stmts {
		if collect && index == len(loop.Body.Stmts)-1 {
			switch value := statement.(type) {
			case *ast.ExprStmt:
				return a.storedElement(value.Expr)
			case *ast.ReturnStmt:
				if value.Value != nil {
					return a.expression(value.Value)
				}
			}
		}
		returned := a.statement(statement, a.valueReturns.public)
		a.valueReturns.origins = append(a.valueReturns.origins, returned...)
	}
	return nil
}

func (a *loadDemandAnalysis) presence(origins []loadOrigin) {
	for _, origin := range origins {
		if object := origin.demand.object; object != nil {
			// The row's existence depends on its base, never on the
			// fields later assigned to that row.
			a.presence(object.base)
		} else if len(origin.path) > 0 || origin.demand.nativeSummary {
			// Only stored relations require an identity column. A record
			// field is already present and selecting its entire subtree
			// would mask narrower reads made through that field.
			if !selectionPathCovered(origin.path, origin.demand.paths) && a.originModel(origin) != nil {
				a.presenceReads = append(a.presenceReads, origin)
			}
		}
	}
}

// A read below a relation also proves its presence. Resolve the deepest
// checks first, once we know which values the rest of the body consumes.
// An explicit ID read stays in the projection regardless of source order.
func (a *loadDemandAnalysis) resolvePresence() {
	slices.SortFunc(a.presenceReads, func(left, right loadOrigin) int {
		return len(right.path) - len(left.path)
	})
	for _, origin := range a.presenceReads {
		if !selectionPathCovered(origin.path, origin.demand.paths) {
			a.add(origin, []string{primaryKeyFieldName(a.originModel(origin))})
		}
	}
	a.presenceReads = nil
}

func (a *loadDemandAnalysis) returnedAt(result ast.Expr, origins []loadOrigin, path []string, seen map[*loadObject]bool) {
	for _, origin := range origins {
		if origin.demand.object != nil {
			object := origin.demand.object
			if seen[object] {
				a.consumeOrigins(object.base, seen, false)
				object.eachField(func(fields []loadOrigin) { a.consumeOrigins(fields, seen, false) })
				continue
			}
			if seen == nil {
				seen = make(map[*loadObject]bool)
			}
			seen[object] = true
			a.returnedAt(result, object.base, path, seen)
			object.eachNamedField(func(name string, fields []loadOrigin) {
				a.returnedAt(result, fields, append(slices.Clone(path), name), seen)
			})
			delete(seen, object)
			continue
		}
		demand := origin.demand
		if a.models[demand.model] == nil || !demand.nativeSummary && len(origin.path) == 0 && (len(path) != 0 || a.resultType != nil && demand.model == a.resultType.Name) {
			demand.addClientPath(origin.path, path)
			if a.sites != nil {
				a.sites.record(result, demand, origin.path, path)
			}
		} else {
			a.consume([]loadOrigin{origin})
		}
	}
}

func (demand *loadDemand) clientPaths() *loadSelectionMapping {
	if demand.mapping != nil && len(demand.mapping.paths) > 0 {
		return demand.mapping
	}
	return nil
}

func (demand *loadDemand) addClientPath(source, response []string) {
	if len(source) == 0 && len(response) == 0 {
		demand.client = true
		if demand.mapping != nil {
			demand.mapping.paths = nil
		}
		return
	}
	if demand.client && demand.clientPaths() == nil {
		return
	}
	demand.client = true
	if demand.mapping == nil {
		demand.mapping = &loadSelectionMapping{}
	}
	for _, previous := range demand.mapping.paths {
		if slices.Equal(previous.source, source) && slices.Equal(previous.response, response) {
			return
		}
	}
	demand.mapping.paths = append(demand.mapping.paths, loadClientPath{slices.Clone(source), slices.Clone(response)})
}

func (a *loadDemandAnalysis) consume(origins []loadOrigin) {
	a.consumeOrigins(origins, nil, false)
}

func (a *loadDemandAnalysis) consumeOrigins(origins []loadOrigin, seen map[*loadObject]bool, native bool) {
	for _, origin := range origins {
		if object := origin.demand.object; object != nil {
			// Opaque rows without a query or materialized slot have
			// nothing to read and cannot introduce a traversal cycle.
			if len(object.base) == 0 && len(object.fields) == 0 && (object.initial == nil || len(object.initial.fields) == 0) {
				continue
			}
			if origin.demand.usedAs(loadChannelReference) {
				continue
			}
			if seen == nil {
				seen = make(map[*loadObject]bool)
			}
			if !seen[object] {
				seen[object] = true
				a.consumeOrigins(object.base, seen, native)
				object.eachField(func(fields []loadOrigin) { a.consumeOrigins(fields, seen, native) })
			}
			continue
		}
		if native && a.records[origin.demand.model] != nil {
			a.nativeRecordRead(origin)
		} else if a.models[origin.demand.model] == nil {
			a.add(origin, nil)
		} else if model := a.originModel(origin); model != nil {
			// Passing an object to an opaque/native consumer promises its declared
			// fields. Encode that explicit type contract as a static projection.
			for _, field := range model.Fields {
				a.add(origin, []string{field.Name})
			}
		} else if len(origin.path) > 0 {
			a.add(origin, nil)
		}
	}
}

func (a *loadDemandAnalysis) originModel(origin loadOrigin) *ast.ModelDecl {
	modelName := origin.demand.model
	for _, name := range origin.path {
		field := modelField(a.models[modelName], name)
		if field == nil || field.Type == nil {
			return nil
		}
		modelName = field.Type.Name
	}
	return a.models[modelName]
}

func (a *loadDemandAnalysis) add(origin loadOrigin, suffix []string) {
	path := origin.path
	if len(suffix) > 0 {
		path = append(slices.Clone(path), suffix...)
	}
	demand := origin.demand
	if a.models[demand.model] == nil {
		if demand.whole {
			return
		}
		if len(path) == 0 {
			demand.whole, demand.paths = true, nil
			return
		}
		for _, previous := range demand.paths {
			if len(previous) <= len(path) && slices.Equal(previous, path[:len(previous)]) {
				return
			}
		}
		demand.paths = slices.DeleteFunc(demand.paths, func(previous []string) bool {
			return len(path) <= len(previous) && slices.Equal(path, previous[:len(path)])
		})
	}
	if len(path) > 0 && !slices.ContainsFunc(demand.paths, func(previous []string) bool { return slices.Equal(previous, path) }) {
		demand.paths = append(demand.paths, path)
	}
}
