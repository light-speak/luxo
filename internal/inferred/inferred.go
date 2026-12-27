// Package inferred defines compile-time conventions shared by analysis and generation.
package inferred

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
	"github.com/light-speak/luxo/pkg/token"
)

// PredicateField returns the SQL column selected by the current row binding.
func PredicateField(expr ast.Expr, receiver string) string {
	if member, ok := expr.(*ast.MemberExpr); ok {
		if ident, ok := member.Object.(*ast.Ident); ok && ident.Name == receiver {
			return member.Field
		}
	}
	if ident, ok := expr.(*ast.Ident); ok {
		return ident.Name
	}
	return ""
}

// QueryWhere validates the complete optional predicate without allocating.
// Analysis and generation consume this same argument contract.
// Error suffixes join the caller's method context in the final diagnostic.
func QueryWhere(arguments []*ast.NamedArg) (ast.Expr, int, string) {
	var where ast.Expr
	for index, argument := range arguments {
		if argument == nil || argument.Name != "where" {
			return nil, index, " accepts only one named where argument"
		}
		if argument.Value == nil {
			return nil, index, " where requires a value"
		}
		if where != nil {
			return nil, index, " repeats where"
		}
		value := argument.Value
		if !queryPredicate(value) {
			return nil, index, " where must be a non-null Boolean"
		}
		where = value
	}
	return where, -1, ""
}

func queryPredicate(value ast.Expr) bool {
	if lambda, ok := value.(*ast.LambdaExpr); ok {
		value, _ = lambda.SingleExpression()
	}
	return value != nil && value.GetTypeTag() == "Boolean" && !value.IsListType() && !value.IsNullable()
}

// MutationField describes resolved write metadata without exposing SDK visibility.
type MutationField struct {
	TypeName  string
	List      bool
	Nullable  bool
	Computed  bool
	Immutable bool
	Relation  bool
}

// MutationArgument validates one named setter or query predicate before lowering.
func MutationArgument(argument *ast.NamedArg, field MutationField) (bool, string) {
	if argument != nil && argument.Name == "where" && argument.Value != nil {
		if !queryPredicate(argument.Value) {
			return true, " where must be a non-null Boolean"
		}
		return true, ""
	}
	return false, MutationSetter(argument, field)
}

// MutationSetter validates a write argument even if its field is named where.
func MutationSetter(argument *ast.NamedArg, field MutationField) string {
	if argument == nil || argument.Name == "" {
		return " requires named field setters"
	}
	if argument.Value == nil {
		return " argument requires a value"
	}
	if field.TypeName == "" {
		return " setter field does not exist"
	}
	if field.Computed || field.Relation {
		return " setter requires a stored field"
	}
	if field.Immutable {
		return " cannot change an immutable field"
	}
	if !mutationValueMatches(argument.Value, field) {
		return " setter value does not match the field type"
	}
	return ""
}

func mutationValueMatches(value ast.Expr, field MutationField) bool {
	if literal, ok := value.(*ast.Literal); ok && literal.Kind == token.Null {
		return field.Nullable
	}
	if list, ok := value.(*ast.ListExpr); ok && len(list.Items) == 0 {
		return field.List
	}
	return mutationValueName(value) == field.TypeName && value.IsListType() == field.List && (!value.IsNullable() || field.Nullable)
}

func mutationValueName(value ast.Expr) string {
	if name := value.GetTypeTag(); name != "" {
		return name
	}
	if literal, ok := value.(*ast.Literal); ok {
		switch literal.Kind {
		case token.Int:
			return "Int"
		case token.Float:
			return "Float"
		case token.String:
			return "String"
		case token.True, token.False:
			return "Boolean"
		}
	}
	return ""
}

// IsWhereTerminal identifies database terminals with one optional named predicate.
func IsWhereTerminal(method string) bool {
	return method != "updateMany" && ModelTerminalType(method) != ""
}

// ModelTerminalType returns the scalar result for a resolved model terminal.
func ModelTerminalType(method string) string {
	switch method {
	case "deleteMany", "count", "updateMany":
		return "Int"
	case "exists":
		return "Boolean"
	}
	return ""
}

// Query-builder modifiers and predicate terminals require a type/query receiver.
// Instance update/delete/save and identity methods keep their existing ABI.
func RequiresModelQueryReceiver(method string) bool {
	switch method {
	case "where", "orderBy", "limit", "offset", "groupBy", "find", "findMany", "findFirst", "first", "all", "load":
		return true
	}
	return ModelTerminalType(method) != ""
}

// InferredAPI represents a parsed method name like getUserByEmailOrPhone.
type InferredAPI struct {
	Action    string        // "get", "list", "count", "delete", "exists"
	ModelName string        // "User", "Post"
	Groups    []ClauseGroup // OR-separated groups of AND clauses
	OrderBy   string        // "createdAt" (optional)
	OrderDesc bool          // true if ends with Desc
	TopN      int           // listTop10... → 10 (0 = no limit)
}

// ClauseGroup is a group of AND-ed clauses. Groups are OR-ed together.
// ByEmailOrPhone → [{email,eq}] OR [{phone,eq}]
// ByNameAndRoleOrEmail → [{name,eq},{role,eq}] OR [{email,eq}]
type ClauseGroup struct {
	Clauses []InferClause
}

// InferClause is a single field condition.
type InferClause struct {
	Field string // "email", "title", "age"
	Op    string // "eq", "containing", "gt", "lt", "gte", "lte", "between", "isNull", "isNotNull", "true", "false"
}

// Parse tries to parse an API name into a structured query.
// Returns nil if the name doesn't match any known pattern.
func Parse(name string, models map[string]*ast.ModelDecl) *InferredAPI {
	result := &InferredAPI{}
	// Call the shared validator directly to keep Parse within the inlining budget.
	if inspectName(name, models, result, nil, nil, false).Kind != NameValid {
		return nil
	}
	return result
}

type NameIssueKind uint8

const (
	NameValid NameIssueKind = iota
	NameUnrecognized
	NameInvalidLimit
	NameMissingField
	NameUnknownField
	NameInvalidOrder
	NameProjectedModel
)

// NameIssue describes a rejected query name. Detail names a clause or a field.
type NameIssue struct {
	Kind   NameIssueKind
	Detail string
}

// NameFieldLookup resolves a field spelling to an existing model field name.
type NameFieldLookup func(*ast.ModelDecl, string) (string, bool)

// NameFieldVisitor sees each bound operation, including managed columns.
// multiplePredicates reports whether a By condition has any sibling.
type NameFieldVisitor func(model *ast.ModelDecl, clause InferClause, multiplePredicates bool)

const (
	NameBySeparator    = "By"
	NameOrderSeparator = "OrderBy"
	NameAndSeparator   = "And"
	NameOrSeparator    = "Or"
)

// CheckName validates an inferred query name. A nil result validates without
// constructing a query or its clause lists. A nil lookup reads the declaration.
func CheckName(name string, models map[string]*ast.ModelDecl, result *InferredAPI, lookup NameFieldLookup) NameIssue {
	return InspectName(name, models, result, lookup, nil)
}

// InspectName lets the analyzer check a field as soon as its suffix has been
// resolved, without allocating the clause groups used for code generation.
func InspectName(name string, models map[string]*ast.ModelDecl, result *InferredAPI, lookup NameFieldLookup, visit NameFieldVisitor) NameIssue {
	return inspectName(name, models, result, lookup, visit, false)
}

// InspectExecutableName additionally requires the generated handler to have local model storage.
func InspectExecutableName(name string, models map[string]*ast.ModelDecl, result *InferredAPI, lookup NameFieldLookup, visit NameFieldVisitor) NameIssue {
	return inspectName(name, models, result, lookup, visit, true)
}

func inspectName(name string, models map[string]*ast.ModelDecl, result *InferredAPI, lookup NameFieldLookup, visit NameFieldVisitor, executable bool) NameIssue {
	if lookup == nil {
		lookup = MatchNameField
	}
	var groups *[]ClauseGroup
	if result == nil {
		result = &InferredAPI{}
	} else {
		groups = &result.Groups
	}

	rest, limitValid := extractActionPrefix(name, result)
	if result.Action == "" {
		return NameIssue{Kind: NameUnrecognized}
	}

	rest, order, hasOrder := CutNameOrder(rest)

	byIdx := strings.Index(rest, NameBySeparator)
	modelPart, fieldsPart := rest, ""
	if byIdx > 0 {
		modelPart, fieldsPart = rest[:byIdx], rest[byIdx+len(NameBySeparator):]
	}

	modelName := modelPart
	model, ok := models[modelName]
	if !ok {
		modelName = Singularize(modelPart)
		model, ok = models[modelName]
	}
	if !ok {
		return NameIssue{Kind: NameUnrecognized}
	}
	if !limitValid {
		return NameIssue{Kind: NameInvalidLimit}
	}
	if byIdx > 0 && fieldsPart == "" {
		return NameIssue{Kind: NameMissingField, Detail: "By"}
	}
	result.ModelName = modelName

	if hasOrder {
		field, descending := splitOrderDirection(order)
		if field == "" {
			return NameIssue{Kind: NameMissingField, Detail: "OrderBy"}
		}
		if result.Action != "list" {
			return NameIssue{Kind: NameInvalidOrder}
		}
		result.OrderBy, ok = lookup(model, field)
		if !ok {
			result.OrderBy = ManagedTimestampName(model, field)
			if result.OrderBy == "" {
				return NameIssue{Kind: NameUnknownField, Detail: str.LowerFirst(field)}
			}
		}
		result.OrderDesc = descending
		if visit != nil {
			visit(model, InferClause{Field: result.OrderBy, Op: "order"}, false)
		}
	}
	if invalid := parseClauseGroups(fieldsPart, model, groups, lookup, visit); invalid != "" {
		for _, separator := range []string{"And", "Or"} {
			if strings.HasSuffix(invalid, separator) {
				return NameIssue{Kind: NameMissingField, Detail: separator}
			}
		}
		return NameIssue{Kind: NameUnknownField, Detail: str.LowerFirst(invalid)}
	}
	if executable && isProjection(model) {
		return NameIssue{Kind: NameProjectedModel, Detail: modelName}
	}

	return NameIssue{}
}

// extractActionPrefix parses the action (get/list/count/exists/delete) and optional TopN.
func extractActionPrefix(name string, result *InferredAPI) (string, bool) {
	for _, prefix := range []string{"list", "get", "count", "exists", "delete"} {
		if !strings.HasPrefix(name, prefix) || len(name) <= len(prefix) {
			continue
		}
		after := name[len(prefix):]
		limitValid := true
		if prefix == "list" {
			after, limitValid = extractTopN(after, result)
		}
		initial, _ := utf8.DecodeRuneInString(after)
		if unicode.IsUpper(initial) {
			result.Action = prefix
			return after, limitValid
		}
	}
	return "", false
}

// extractTopN parses Top10 or First5 from the string, sets result.TopN.
func extractTopN(s string, result *InferredAPI) (string, bool) {
	for _, keyword := range []string{"Top", "First"} {
		if !strings.HasPrefix(s, keyword) {
			continue
		}
		numStart := len(keyword)
		numEnd := numStart
		for numEnd < len(s) && s[numEnd] >= '0' && s[numEnd] <= '9' {
			numEnd++
		}
		if numEnd > numStart {
			n, err := strconv.Atoi(s[numStart:numEnd])
			result.TopN = n
			return s[numEnd:], err == nil && n > 0
		}
	}
	return s, true
}

// IsPaginationParameter matches the parameter names added by a paginated handler.
func IsPaginationParameter(name string) bool {
	return name == "page" || name == "pageSize"
}

// UsesInferredPagination reports the window mode of a validated name.
func UsesInferredPagination(name string) bool {
	rest, list := strings.CutPrefix(name, "list")
	if !list {
		return false
	}
	var query InferredAPI
	_, valid := extractTopN(rest, &query)
	return valid && query.TopN == 0
}

// parseClauseGroups splits by Or, then each group by And.
// "EmailOrPhone" → [{email}] OR [{phone}]
// "NameAndRoleOrEmail" → [{name,role}] OR [{email}]
func parseClauseGroups(s string, model *ast.ModelDecl, groups *[]ClauseGroup, lookup NameFieldLookup, visit NameFieldVisitor) string {
	multiple := false
	for s != "" {
		var part string
		part, s = cutClause(s, NameOrSeparator)
		var clauses []InferClause
		for part != "" {
			var field string
			field, part = cutClause(part, NameAndSeparator)
			clause, ok := parseOneClause(field, model, lookup)
			if !ok {
				return field
			}
			if visit != nil {
				multiple = multiple || part != "" || s != ""
				visit(model, clause, multiple)
			}
			if groups != nil {
				clauses = append(clauses, clause)
			}
		}
		if groups != nil {
			*groups = append(*groups, ClauseGroup{Clauses: clauses})
		}
	}
	return ""
}

// CutNameOrder splits a query name at its last OrderBy after a model or filter.
func CutNameOrder(name string) (query, order string, found bool) {
	index := strings.LastIndex(name, NameOrderSeparator)
	if index <= 0 {
		return name, "", false
	}
	return name[:index], name[index+len(NameOrderSeparator):], true
}

// LastNameClause splits a By expression before its last predicate, using the
// same separator rules as name inference. The predicate may be incomplete.
func LastNameClause(name string) (prefix, clause string) {
	clause = name
	for _, separator := range [...]string{NameOrSeparator, NameAndSeparator} {
		for {
			_, next := cutClause(clause, separator)
			if next == "" {
				break
			}
			clause = next
		}
	}
	return name[:len(name)-len(clause)], clause
}

// StartsNameClause reports whether a field spelling can follow And or Or.
func StartsNameClause(spelling string) bool {
	if spelling == "" {
		return false
	}
	initial := spelling[0]
	if initial < utf8.RuneSelf {
		return initial >= 'A' && initial <= 'Z'
	}
	first, _ := utf8.DecodeRuneInString(spelling)
	return unicode.IsUpper(first)
}

// SplitBySeparator splits "EmailAndRole" by "And" or "EmailOrPhone" by "Or".
// A separator must follow a nonempty part and precede an uppercase initial.
func SplitBySeparator(s, sep string) []string {
	var parts []string
	for s != "" {
		var part string
		part, s = cutClause(s, sep)
		parts = append(parts, part)
	}
	return parts
}

func cutClause(s, sep string) (string, string) {
	for offset := 0; len(sep) > 0 && offset < len(s); {
		found := strings.Index(s[offset:], sep)
		if found < 0 {
			break
		}
		idx := offset + found
		after := idx + len(sep)
		if idx > 0 && StartsNameClause(s[after:]) {
			return s[:idx], s[after:]
		}
		offset = after
	}
	return s, ""
}

// Suffixes share a compact table; each final-byte bucket retains the
// original operator priority, including overlapping NotIn/In and NotLike/Like.
type operatorSuffix struct {
	suffix, op string
}

var operatorSuffixes = [...]operatorSuffix{
	{"Before", "lt"},
	{"IgnoreCase", "ignoreCase"},
	{"NotLike", "notLike"},
	{"Like", "like"},
	{"True", "true"},
	{"False", "false"},
	{"NotContaining", "notContaining"},
	{"Containing", "containing"},
	{"StartingWith", "startswith"},
	{"EndingWith", "endswith"},
	{"GreaterThanEqual", "gte"},
	{"LessThanEqual", "lte"},
	{"IsNotNull", "isNotNull"},
	{"IsNull", "isNull"},
	{"NotNull", "isNotNull"},
	{"GreaterThan", "gt"},
	{"LessThan", "lt"},
	{"Between", "between"},
	{"NotIn", "notIn"},
	{"In", "in"},
	{"After", "gt"},
	{"Not", "ne"},
}

// Two byte offsets per ASCII letter avoid26 permanent slice headers.
var operatorSuffixBuckets = [26][2]uint8{
	'e' - 'a': {0, 6},
	'g' - 'a': {6, 8},
	'h' - 'a': {8, 10},
	'l' - 'a': {10, 15},
	'n' - 'a': {15, 20},
	'r' - 'a': {20, 21},
	't' - 'a': {21, 22},
}

func operatorSuffixesForName(name string) []operatorSuffix {
	if len(name) == 0 {
		return nil
	}
	last := name[len(name)-1]
	if last < 'a' || last > 'z' {
		return nil
	}
	bounds := operatorSuffixBuckets[last-'a']
	return operatorSuffixes[bounds[0]:bounds[1]]
}

// parseOneClause parses "TitleContaining" or "Email" or "PublishedTrue".
func parseOneClause(s string, model *ast.ModelDecl, lookup NameFieldLookup) (InferClause, bool) {
	for _, op := range operatorSuffixesForName(s) {
		if strings.HasSuffix(s, op.suffix) {
			if field, ok := lookup(model, s[:len(s)-len(op.suffix)]); ok {
				return InferClause{Field: field, Op: op.op}, true
			}
		}
	}
	// Default: eq
	if field, ok := lookup(model, s); ok {
		return InferClause{Field: field, Op: "eq"}, true
	}
	return parseManagedTimestampClause(s, model)
}

// Declared names keep their existing interpretation, including names ending
// in an operator. Managed columns are tried only after declaration matching.
func parseManagedTimestampClause(spelling string, model *ast.ModelDecl) (InferClause, bool) {
	for _, operator := range operatorSuffixesForName(spelling) {
		if !strings.HasSuffix(spelling, operator.suffix) {
			continue
		}
		switch operator.op {
		case "ne", "gt", "gte", "lt", "lte", "between", "in", "notIn", "isNull", "isNotNull":
			if field := ManagedTimestampName(model, spelling[:len(spelling)-len(operator.suffix)]); field != "" {
				return InferClause{Field: field, Op: operator.op}, true
			}
		}
	}
	if field := ManagedTimestampName(model, spelling); field != "" {
		return InferClause{Field: field, Op: "eq"}, true
	}
	return InferClause{}, false
}

// ManagedTimestampName resolves the implicit database columns of a model.
// Callers check declared fields first so their name and type stay authoritative.
func ManagedTimestampName(model *ast.ModelDecl, spelling string) string {
	switch spelling {
	case "createdAt", "CreatedAt":
		if !hasDirective(model.Directives, "noTime") {
			return "createdAt"
		}
	case "updatedAt", "UpdatedAt":
		if !hasDirective(model.Directives, "noTime") {
			return "updatedAt"
		}
	case "deletedAt", "DeletedAt":
		if hasDirective(model.Directives, "soft") {
			return "deletedAt"
		}
	}
	return ""
}

// MatchNameField reads declaration fields using the inferred field spelling.
func MatchNameField(model *ast.ModelDecl, name string) (string, bool) {
	var buffer [64]byte
	written, tail := foldNameFieldInitial(buffer[:], name)
	length := written + len(tail)
	if length <= len(buffer) {
		copy(buffer[written:], tail)
		for _, field := range model.Fields {
			if field.Name == string(buffer[:length]) {
				return field.Name, true
			}
		}
		return "", false
	}
	for _, field := range model.Fields {
		stored := field.Name
		if len(stored) == length && stored[:written] == string(buffer[:written]) && stored[written:] == tail {
			return stored, true
		}
	}
	return "", false
}

// LookupNameField reuses a field index without allocating a temporary key.
func LookupNameField[T any](fields map[string]T, name string) (T, bool) {
	var buffer [64]byte
	written, tail := foldNameFieldInitial(buffer[:], name)
	length := written + len(tail)
	if length <= len(buffer) {
		copy(buffer[written:], tail)
		field, ok := fields[string(buffer[:length])]
		return field, ok
	}
	for stored, field := range fields {
		if len(stored) == length && stored[:written] == string(buffer[:written]) && stored[written:] == tail {
			return field, true
		}
	}
	var zero T
	return zero, false
}

func foldNameFieldInitial(buffer []byte, name string) (int, string) {
	if len(name) != 0 && name[0] < utf8.RuneSelf {
		initial := name[0]
		if initial >= 'A' && initial <= 'Z' {
			initial += 'a' - 'A'
		}
		buffer[0] = initial
		return 1, name[1:]
	}
	initial, size := utf8.DecodeRuneInString(name)
	if size == 0 {
		return 0, ""
	}
	written := utf8.EncodeRune(buffer, unicode.ToLower(initial))
	return written, name[size:]
}

// Singularize strips trailing 's' for simple English plurals.
func Singularize(s string) string {
	if strings.HasSuffix(s, "ies") {
		return s[:len(s)-3] + "y"
	}
	if strings.HasSuffix(s, "ses") || strings.HasSuffix(s, "xes") || strings.HasSuffix(s, "zes") {
		return s[:len(s)-2]
	}
	if strings.HasSuffix(s, "s") && !strings.HasSuffix(s, "ss") {
		return s[:len(s)-1]
	}
	return s
}

// ParseOrderBy parses "CreatedAtDesc" → ("createdAt", true)
func ParseOrderBy(s string) (string, bool) {
	field, descending := splitOrderDirection(s)
	return str.LowerFirst(field), descending
}

func splitOrderDirection(s string) (string, bool) {
	if strings.HasSuffix(s, "Desc") {
		return s[:len(s)-4], true
	}
	if strings.HasSuffix(s, "Asc") {
		return s[:len(s)-3], false
	}
	return s, false
}

// ParseOrderExpression accepts a field or it.field with an optional asc/desc suffix.
// For it.asc/it.desc, the final result is an alternative qualified column: callers
// use it only when no stored column named it exists, preserving suffix precedence.
func ParseOrderExpression(expression ast.Expr) (string, bool, string) {
	descending := false
	if member, ok := expression.(*ast.MemberExpr); ok {
		if member.SafeCall {
			return "", false, ""
		}
		if row, ok := member.Object.(*ast.Ident); ok && row.Name == "it" {
			if member.Field == "asc" || member.Field == "desc" {
				return "it", member.Field == "desc", member.Field
			}
			return member.Field, false, ""
		}
		if member.Field != "asc" && member.Field != "desc" {
			return "", false, ""
		}
		descending = member.Field == "desc"
		expression = member.Object
	}
	switch field := expression.(type) {
	case *ast.Ident:
		return field.Name, descending, ""
	case *ast.MemberExpr:
		if row, ok := field.Object.(*ast.Ident); ok && row.Name == "it" && !field.SafeCall {
			return field.Field, descending, ""
		}
	}
	return "", false, ""
}

// Contract derives schema metadata without mutating the source declaration.
func Contract(api *ast.ApiDecl, models map[string]*ast.ModelDecl) *ast.ApiDecl {
	if !IsNameDerivedDeclaration(api) {
		return api
	}
	inf := Parse(api.Name, models)
	if inf == nil {
		return api
	}
	contract := *api
	inf.fillContract(&contract, models)
	return &contract
}

// DeriveContract fills missing schema metadata in a caller-owned API copy.
// Signature inference and the choice of a CRUD list handler are independent.
func DeriveContract(contract *ast.ApiDecl, models map[string]*ast.ModelDecl) (derived bool, listModel *ast.ModelDecl) {
	if !IsNameDerivedDeclaration(contract) {
		return false, nil
	}
	inf := Parse(contract.Name, models)
	listModel = inf.CRUDListModel(contract, models)
	if inf == nil {
		return false, listModel
	}
	inf.fillContract(contract, models)
	return true, listModel
}

func (inf *InferredAPI) fillContract(contract *ast.ApiDecl, models map[string]*ast.ModelDecl) {
	if len(contract.Params) == 0 {
		contract.Params = Parameters(inf, models[inf.ModelName])
	}
	if contract.ReturnType == nil {
		name, list := inf.resultShape()
		contract.ReturnType = &ast.TypeRef{Name: name, IsList: list}
	}
	if inf.Action == "list" && inf.TopN == 0 && !hasDirective(contract.Directives, "paginate") {
		contract.Directives = append(append([]*ast.Directive(nil), contract.Directives...), &ast.Directive{Name: "paginate"})
	}
}

// A missing get returns an error. Count and delete both encode a row count.
func (q *InferredAPI) resultShape() (name string, list bool) {
	switch q.Action {
	case "count", "delete":
		return "Int", false
	case "exists":
		return "Boolean", false
	default:
		return q.ModelName, q.Action == "list"
	}
}

// ReturnTypeProblem checks an explicit declaration against the handler's wire result.
func (q *InferredAPI) ReturnTypeProblem(api *ast.ApiDecl) string {
	rt := api.ReturnType
	if rt == nil {
		return ""
	}
	name, list := q.resultShape()
	if rt.Name == name && rt.IsList == list && !rt.Nullable && len(rt.TypeArgs) == 0 && len(rt.Tuple) == 0 {
		return ""
	}
	if list {
		name = "[" + name + "]"
	}
	return fmt.Sprintf("inferred API '%[1]s' targets '%[2]s' with an incompatible return type. Expected %[3]s / 推导接口 '%[1]s' 查询 '%[2]s'，返回类型应为 %[3]s", api.Name, q.ModelName, name)
}

// QueryProblem rejects declarations that would silently change the scope of
// a write or advertise a page envelope that the handler never emits.
func (q *InferredAPI) QueryProblem(api *ast.ApiDecl, model *ast.ModelDecl, facts *QueryFacts) string {
	if q.Action == "delete" && len(q.Groups) == 0 && !boundedDeleteScope(api, model, facts) {
		return fmt.Sprintf("unbounded inferred delete '%[1]s'. Use a By condition, a filtered or limited @scope, or an explicit body / 推导删除 '%[1]s' 没有限制，请使用 By 条件、带过滤或限量的 @scope，或显式编写函数体", api.Name)
	}
	if (q.Action != "list" || q.TopN > 0) && hasDirective(api.Directives, "paginate") {
		return fmt.Sprintf("inferred API '%[1]s' cannot combine @paginate with this query / 推导接口 '%[1]s' 不能与 @paginate 组合", api.Name)
	}
	return ""
}

// IsNameDerivedDeclaration excludes APIs that own their separate contracts.
func IsNameDerivedDeclaration(api *ast.ApiDecl) bool {
	return api.Body == nil && !hasDirective(api.Directives, "native") && !hasDirective(api.Directives, "stream")
}

// ModelsForAPIs avoids constructing an index when all API contracts are explicit.
func ModelsForAPIs(files []*ast.File) map[string]*ast.ModelDecl {
	for _, file := range files {
		for _, api := range file.APIs {
			if IsNameDerivedDeclaration(api) {
				return Models(files)
			}
		}
	}
	return nil
}

// Parameters auto-generates parameter declarations from inferred clauses.
// Each clause that requires a parameter produces one (or two for between).
func Parameters(inf *InferredAPI, m *ast.ModelDecl) []*ast.ParamDecl {
	var params []*ast.ParamDecl
	for _, group := range inf.Groups {
		for _, clause := range group.Clauses {
			first, second := ParameterNames(clause)
			if first.Base == "" {
				continue
			}
			switch clause.Op {
			case "between":
				fieldType := FieldType(m, clause.Field)
				params = append(params,
					&ast.ParamDecl{Name: first.String(), Type: fieldType},
					&ast.ParamDecl{Name: second.String(), Type: fieldType},
				)

			case "in", "notIn":
				// Array param: [Int], [String], etc.
				fieldType := FieldType(m, clause.Field)
				params = append(params, &ast.ParamDecl{
					Name: first.String(),
					Type: &ast.TypeRef{Name: fieldType.Name, IsList: true},
				})

			case "containing", "notContaining", "startswith", "endswith", "like", "notLike", "ignoreCase":
				// String operations always take string param
				params = append(params, &ast.ParamDecl{
					Name: first.String(),
					Type: &ast.TypeRef{Name: "String"},
				})

			default:
				// eq, ne, gt, gte, lt, lte — same type as field
				params = append(params, &ast.ParamDecl{
					Name: first.String(),
					Type: FieldType(m, clause.Field),
				})
			}
		}
	}
	return params
}

// ParameterName keeps a generated name split so name validation can compare
// it without allocating the complete spelling on every analysis.
type ParameterName struct {
	Base   string
	Suffix string
}

func (name ParameterName) String() string { return name.Base + name.Suffix }

func (name ParameterName) Len() int { return len(name.Base) + len(name.Suffix) }

func (name ParameterName) Equal(other ParameterName) bool {
	if len(name.Base) == len(other.Base) {
		return name == other
	}
	return equalSplitParameterName(name, other)
}

// Names of equal length and different split points can match across a
// generated suffix and part of a field name.
func equalSplitParameterName(name, other ParameterName) bool {
	if name.Len() != other.Len() {
		return false
	}
	if len(name.Base) > len(other.Base) {
		name, other = other, name
	}
	part, matches := strings.CutPrefix(other.Base, name.Base)
	suffix, suffixed := strings.CutPrefix(name.Suffix, part)
	return matches && suffixed && suffix == other.Suffix
}

// ParameterNames returns the effective names consumed by a clause.
func ParameterNames(clause InferClause) (first, second ParameterName) {
	switch clause.Op {
	case "true", "false", "isNull", "isNotNull", "order":
		return ParameterName{}, ParameterName{}
	case "between":
		return ParameterName{clause.Field, "From"}, ParameterName{clause.Field, "To"}
	}
	return parameterName(clause), ParameterName{}
}

// ParamName generates a reasonable parameter name from a clause.
func ParamName(clause InferClause) string {
	return parameterName(clause).String()
}

func parameterName(clause InferClause) ParameterName {
	switch clause.Op {
	case "containing", "notContaining":
		return ParameterName{Base: "keyword"}
	case "startswith":
		return ParameterName{clause.Field, "Prefix"}
	case "endswith":
		return ParameterName{clause.Field, "Suffix"}
	case "in", "notIn":
		return ParameterName{clause.Field, "s"} // plural: ids, roles, etc.
	default:
		return ParameterName{Base: clause.Field}
	}
}

// FieldType returns a copy of the AST TypeRef for a model field.
func FieldType(m *ast.ModelDecl, name string) *ast.TypeRef {
	if field := StorageFieldType(m, name); field != nil {
		return &ast.TypeRef{Name: field.Name}
	}
	return &ast.TypeRef{Name: "String"}
}

// StorageFieldType preserves the declaration's complete type for SQL lowering.
// Managed timestamps have scalar DateTime storage outside the wire model.
func StorageFieldType(m *ast.ModelDecl, name string) *ast.TypeRef {
	for _, f := range m.Fields {
		if f.Name == name && f.Type != nil {
			return f.Type
		}
	}
	if timestamp := ManagedTimestampName(m, name); timestamp != "" {
		return &ast.TypeRef{Name: "DateTime", Nullable: timestamp == "deletedAt"}
	}
	return nil
}

// InvalidSoftDeleteTimestamp checks effective fields after inheritance expansion.
// An absent field is valid: the database generator supplies an implicit timestamp.
func InvalidSoftDeleteTimestamp(model *ast.ModelDecl) *ast.FieldDecl {
	if !hasDirective(model.Directives, "soft") {
		return nil
	}
	for _, field := range model.Fields {
		if field.Name != "deletedAt" {
			continue
		}
		typ := field.Type
		if typ == nil || typ.Name != "DateTime" || !typ.Nullable || typ.IsList || field.Computed != nil {
			return field
		}
	}
	return nil
}

func hasDirective(directives []*ast.Directive, name string) bool {
	for _, directive := range directives {
		if directive.Name == name {
			return true
		}
	}
	return false
}

// Models indexes local models and extension stubs for compile-time name resolution.
func Models(files []*ast.File) map[string]*ast.ModelDecl {
	models, inherited := indexDeclarations(files)
	if inherited {
		resolveInheritedModels(models, files)
	}
	return models
}

func indexDeclarations(files []*ast.File) (map[string]*ast.ModelDecl, bool) {
	count := 0
	for _, file := range files {
		count += len(file.Models) + len(file.Extends)
	}
	models := make(map[string]*ast.ModelDecl, count)
	return models, IndexModelDeclarations(files, models)
}

// Synthetic remote declarations share this read-only storage policy.
var remoteProjectionDirectives = []*ast.Directive{{Name: "noTime"}}

func isProjection(model *ast.ModelDecl) bool {
	return len(model.Directives) == 1 && model.Directives[0] == remoteProjectionDirectives[0]
}

// ProjectionQueryProblem describes how to access a model without a local query client.
func ProjectionQueryProblem(api, model string) string {
	return fmt.Sprintf("inferred API '%[1]s' cannot query a projection of '%[2]s'. Write an explicit body with authorized %[2]s.load(id), or call an API or @service function exposed by the owning module / 推导接口 '%[1]s' 无法直接查询 '%[2]s' 的投影。请显式编写函数体并使用获授权的 %[2]s.load(id)，或调用所属模块开放的 API 或 @service 函数", api, model)
}

// IndexModelDeclarations indexes source declarations and reports whether any
// model needs inherited fields added by Models.
func IndexModelDeclarations(files []*ast.File, models map[string]*ast.ModelDecl) bool {
	hasInheritance := false
	for _, file := range files {
		for _, model := range file.Models {
			models[model.Name] = model
			hasInheritance = hasInheritance || len(model.Parents) != 0
		}
		for _, extension := range file.Extends {
			if models[extension.Name] == nil {
				// A remote projection exposes only its declared fields.
				models[extension.Name] = &ast.ModelDecl{
					Name: extension.Name, Fields: extension.Fields,
					Directives: remoteProjectionDirectives,
				}
			}
		}
	}
	return hasInheritance
}
