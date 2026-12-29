package semantic

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

// DirectiveContext defines where a directive can be applied.
type DirectiveContext int

const (
	OnField      DirectiveContext = 1 << iota // field in model/interface/type/extend
	OnModel                                   // model declaration
	OnApi                                     // api declaration
	OnFn                                      // fn declaration
	OnMiddleware                              // middleware declaration
	OnEvent                                   // event declaration
	OnComputed                                // computed field (val ... get)
)

// ParamDef defines an expected parameter for a directive.
type ParamDef struct {
	Name     string // parameter name (empty = positional)
	Required bool   // whether parameter is required
}

// DirectiveDef defines a built-in directive with its validation rules.
type DirectiveDef struct {
	Name           string           // directive name without @
	Contexts       DirectiveContext // bitmask of allowed contexts
	Params         []ParamDef       // expected parameters (nil = no params)
	MaxArgs        int              // max number of args (-1 = unlimited, 0 = same as len(Params))
	TypeConstraint []string         // field type must be one of these (nil = any type)
	HasBody        bool             // whether directive allows a { body } block
	Description    string           // brief description for docs/errors
}

// contextName returns the display name for a directive context.
func contextName(ctx DirectiveContext) string {
	switch ctx {
	case OnField:
		return "field"
	case OnModel:
		return "model"
	case OnApi:
		return "api"
	case OnFn:
		return "fn"
	case OnMiddleware:
		return "middleware"
	case OnEvent:
		return "event"
	case OnComputed:
		return "computed"
	}
	return "unknown"
}

// contextNames returns a comma-separated list of allowed context names.
func contextNames(ctx DirectiveContext) string {
	var names []string
	for _, c := range []DirectiveContext{OnField, OnModel, OnApi, OnFn, OnMiddleware, OnEvent, OnComputed} {
		if ctx&c != 0 {
			names = append(names, contextName(c))
		}
	}
	if len(names) == 0 {
		return "unknown"
	}
	result := names[0]
	for i := 1; i < len(names); i++ {
		result += ", " + names[i]
	}
	return result
}

// builtinDirectives is the authoritative registry of all built-in directives.
var builtinDirectives = []DirectiveDef{
	// ===== Model-level directives =====
	{
		Name: "crud", Contexts: OnModel,
		Params:      []ParamDef{{Name: "only"}, {Name: "except"}},
		MaxArgs:     2,
		Description: "control CRUD API generation",
	},
	{
		Name: "soft", Contexts: OnModel,
		Description: "enable soft delete (deletedAt timestamp)",
	},
	{
		Name: "noTime", Contexts: OnModel,
		Description: "disable automatic createdAt/updatedAt timestamps",
	},
	{
		Name: "withAuth", Contexts: OnModel,
		Params:      []ParamDef{{Name: "stores", Required: true}, {Name: "default"}},
		MaxArgs:     2,
		HasBody:     false,
		Description: "mark model as auth subject, auto-generates .createToken()/.createRefreshToken()/.verify()/.refreshToken(). stores: fields to store in JWT token. default: true means @auth without args defaults to this model. JWT secret/expires/refresh configured via .env",
	},

	// ===== Field-level directives — identity & indexing =====
	{
		Name: "id", Contexts: OnField,
		Description: "mark field as primary key",
	},
	{
		Name: "unique", Contexts: OnField | OnModel,
		Params:      []ParamDef{{Name: "fields"}},
		MaxArgs:     1,
		Description: "require one field or a combination of fields to be unique",
	},
	{
		Name: "index", Contexts: OnField | OnModel,
		Params:      []ParamDef{{Name: "fields"}},
		MaxArgs:     1,
		Description: "add database index",
	},

	// ===== Field-level directives — relations =====
	{
		Name: "by", Contexts: OnField,
		Params:      []ParamDef{{}, {}}, // parsed as local -> target
		MaxArgs:     2,
		Description: "map a local field to a field on the target model with @by(localField -> targetField)",
	},

	{
		Name: "via", Contexts: OnField,
		Params: []ParamDef{{}}, MaxArgs: 1,
		Description: "project a list of related models through two existing relations: @via(memberships.team)",
	},

	// ===== Field-level directives — visibility & security =====
	{
		Name: "hidden", Contexts: OnField,
		Description: "exclude from API responses",
	},
	{
		Name: "internal", Contexts: OnField,
		Description: "server-only field, not exposed to clients",
	},
	{
		Name: "visible", Contexts: OnField,
		Params:      []ParamDef{{}}, // positional: condition expression
		MaxArgs:     1,
		HasBody:     true,
		Description: "conditionally visible based on expression",
	},
	{
		Name: "mask", Contexts: OnField,
		Params:         []ParamDef{{Name: "pattern"}},
		MaxArgs:        1,
		TypeConstraint: []string{"String"},
		Description:    "mask field value in responses (e.g., phone: 138****1234)",
	},
	{
		Name: "hash", Contexts: OnField,
		TypeConstraint: []string{"String"},
		Description:    "auto-hash value before save (bcrypt)",
	},
	{
		Name: "encrypt", Contexts: OnField,
		TypeConstraint: []string{"String"},
		Description:    "authenticated storage for String or String?, requires a field key / 字符串加密存储，需配置字段密钥",
	},
	{
		Name: "immutable", Contexts: OnField,
		Description: "field cannot be changed after creation",
	},

	// ===== Field-level directives — data transformation =====
	{
		Name: "transform", Contexts: OnField,
		HasBody:     true,
		Description: "transform field value on read",
	},
	{
		Name: "beforeSave", Contexts: OnField,
		HasBody:     true,
		Description: "transform field value before save",
	},

	// ===== Field-level directives — query =====
	{
		Name: "filterable", Contexts: OnField,
		Description: "enable filtering on this field in list queries",
	},
	{
		Name: "sortable", Contexts: OnField,
		Description: "enable sorting on this field in list queries",
	},
	{
		Name: "search", Contexts: OnField,
		TypeConstraint: []string{"String"},
		Description:    "enable full-text search on a String or String? column",
	},
	{
		Name: "auto", Contexts: OnField,
		Description: "generate a non-null Int or a scalar UUID without an explicit default",
	},

	// ===== Field-level directives — lifecycle =====
	{
		Name: "deprecated", Contexts: OnField | OnApi,
		Params:      []ParamDef{{Name: "reason"}},
		MaxArgs:     1,
		Description: "mark as deprecated with optional reason",
	},
	// ===== Field-level directives — validation (String) =====
	{
		Name: "email", Contexts: OnField,
		TypeConstraint: []string{"String"},
		Description:    "validate email format",
	},
	{
		Name: "varchar", Contexts: OnField,
		Params:         []ParamDef{{}}, // positional: length
		MaxArgs:        1,
		TypeConstraint: []string{"String"},
		Description:    "set VARCHAR length",
	},
	{
		Name: "pattern", Contexts: OnField,
		Params:         []ParamDef{{}}, // positional: regex
		MaxArgs:        1,
		TypeConstraint: []string{"String"},
		Description:    "validate against regex pattern",
	},
	{
		Name: "minLength", Contexts: OnField,
		Params:         []ParamDef{{}}, // positional: min
		MaxArgs:        1,
		TypeConstraint: []string{"String"},
		Description:    "minimum string length",
	},
	{
		Name: "maxLength", Contexts: OnField,
		Params:         []ParamDef{{}}, // positional: max
		MaxArgs:        1,
		TypeConstraint: []string{"String"},
		Description:    "maximum string length",
	},
	{
		Name: "notBlank", Contexts: OnField,
		TypeConstraint: []string{"String"},
		Description:    "string must not be empty or whitespace",
	},

	// ===== Field-level directives — validation (Numeric) =====
	{
		Name: "range", Contexts: OnField,
		Params:      []ParamDef{{}}, // positional
		MaxArgs:     2,
		Description: "inclusive bounds @range(min, max) for Int or Float fields",
	},

	// ===== Field-level directives — database types =====
	{
		Name: "length", Contexts: OnField,
		Params:      []ParamDef{{}},
		MaxArgs:     1,
		Description: "unsupported on stored fields; use String @varchar(n)",
	},
	{
		Name: "serial", Contexts: OnField,
		Description: "auto-incrementing integer (SERIAL)",
	},
	{
		Name: "bigint", Contexts: OnField,
		Description: "64-bit integer (BIGINT)",
	},
	{
		Name: "smallint", Contexts: OnField,
		Description: "16-bit integer (SMALLINT)",
	},
	{
		Name: "decimal", Contexts: OnField,
		Params:      []ParamDef{{Name: "precision"}, {Name: "scale"}},
		MaxArgs:     2,
		Description: "fixed-point decimal (DECIMAL(p, s))",
	},
	{
		Name: "uuid", Contexts: OnField,
		Description: "unsupported on stored fields; use the UUID type",
	},
	{
		Name: "inet", Contexts: OnField,
		Description: "IP address type (INET)",
	},
	{
		Name: "point", Contexts: OnField,
		Description: "geographic point type (POINT)",
	},
	{
		Name: "brin", Contexts: OnField,
		Description: "BRIN index (for time-series / append-only data)",
	},
	{
		Name: "date", Contexts: OnField,
		Description: "date-only column (DATE)",
	},
	{
		Name: "time", Contexts: OnField,
		Description: "time-only column (TIME)",
	},
	{
		Name: "vector", Contexts: OnField,
		Params:      []ParamDef{{Name: "dim"}},
		MaxArgs:     1,
		Description: "vector embedding column (pgvector)",
	},

	// ===== Field-level directives — file upload =====
	{
		Name: "upload", Contexts: OnField,
		Params:         []ParamDef{{Name: "bucket"}, {Name: "maxSize"}, {Name: "accept"}},
		MaxArgs:        3,
		TypeConstraint: []string{"String"},
		Description:    "file upload field, stored as URL",
	},

	// ===== Computed field directives =====
	{
		Name: "count", Contexts: OnComputed,
		Params:      []ParamDef{{Name: "relation"}},
		MaxArgs:     1,
		Description: "count aggregation",
	},
	{
		Name: "sum", Contexts: OnComputed,
		Params:      []ParamDef{{Name: "field"}},
		MaxArgs:     1,
		Description: "sum aggregation",
	},
	{
		Name: "avg", Contexts: OnComputed,
		Params:      []ParamDef{{Name: "field"}},
		MaxArgs:     1,
		Description: "average aggregation",
	},
	{
		Name: "min", Contexts: OnComputed,
		Params:      []ParamDef{{Name: "field"}},
		MaxArgs:     1,
		Description: "min aggregation",
	},
	{
		Name: "max", Contexts: OnComputed,
		Params:      []ParamDef{{Name: "field"}},
		MaxArgs:     1,
		Description: "max aggregation",
	},

	// ===== API/Fn-level directives =====
	{
		Name: "auth", Contexts: OnModel | OnApi | OnFn,
		Params:      []ParamDef{{Name: "permission"}, {Name: "own"}, {Name: "role"}},
		MaxArgs:     -1,
		HasBody:     false,
		Description: "require authentication for an API, service function, or generated model CRUD handlers; supports optional roles, permission lambda, and ownership checks",
	},
	{
		Name: "native", Contexts: OnApi | OnFn | OnMiddleware,
		Description: "implementation provided by Go (not Luxo)",
	},
	{
		Name: "service", Contexts: OnFn,
		Description: "expose fn as RPC endpoint via Luxo protocol for cross-service calls",
	},
	{
		Name: "cache", Contexts: OnApi,
		Params:      []ParamDef{{Name: "policy", Required: true}},
		MaxArgs:     1,
		Description: "cache response using a statically resolved policy",
	},
	{
		Name: "cacheable", Contexts: OnFn | OnApi,
		Params:      []ParamDef{{Name: "dependsOn", Required: true}},
		MaxArgs:     1,
		Description: "declare a native implementation read-only with explicit cache dependencies",
	},
	{
		Name: "rateLimit", Contexts: OnApi,
		Params:      []ParamDef{{Name: "max", Required: true}, {Name: "window", Required: true}},
		MaxArgs:     2,
		Description: "limit requests per client within a time window",
	},
	{
		Name: "scope", Contexts: OnApi,
		Params:      []ParamDef{}, // positional scope names
		MaxArgs:     -1,
		Description: "apply query scope(s) to API",
	},
	{
		Name: "stream", Contexts: OnApi,
		Params:      []ParamDef{{Name: "event"}},
		MaxArgs:     1,
		Description: "enable WebSocket streaming; optional event source binding",
	},
	{
		Name: "paginate", Contexts: OnApi,
		Params:      []ParamDef{{Name: "defaultPageSize"}},
		MaxArgs:     1,
		Description: "auto-inject pagination params and wrap return type in Page<T>",
	},
}

// directiveRegistry is the lookup table built from builtinDirectives.
var directiveRegistry map[string]*DirectiveDef

func init() {
	directiveRegistry = make(map[string]*DirectiveDef, len(builtinDirectives))
	for i := range builtinDirectives {
		directiveRegistry[builtinDirectives[i].Name] = &builtinDirectives[i]
	}
}

// LookupDirective returns the definition of a directive by name, or nil if unknown.
func LookupDirective(name string) *DirectiveDef {
	return directiveRegistry[name]
}

// AllDirectiveNames returns all registered directive names (for typo suggestions).
func AllDirectiveNames() []string {
	names := make([]string, 0, len(directiveRegistry))
	for name := range directiveRegistry {
		names = append(names, name)
	}
	return names
}

// validateDirective checks a directive against its definition and context.
func (a *Analyzer) validateDirective(d *ast.Directive, ctx DirectiveContext, fieldTypeName string) {
	def := LookupDirective(d.Name)
	if def == nil {
		a.errorUnknownDirective(d)
		return
	}
	if def.Contexts&ctx == 0 {
		a.addError(d.Pos, "@%s cannot be used on %s, allowed on: %s / @%s 不能用在 %s 上，允许用在：%s",
			d.Name, contextName(ctx), contextNames(def.Contexts),
			d.Name, contextName(ctx), contextNames(def.Contexts))
		return
	}
	a.checkDirectiveArgs(d, def)
	a.checkDirectiveType(d, def, fieldTypeName)
	for _, argument := range d.Args {
		if argument != nil {
			a.checkNumericLiteralTree(argument.Value)
		}
	}
	if d.Name == "auth" {
		a.checkAuthArguments(d)
	}
	if d.Name == "visible" {
		a.checkVisibleBody(d)
	}
	if d.Name == "mask" {
		a.checkMaskPattern(d)
	}
	if d.Name == "rateLimit" {
		a.checkRateLimit(d)
	}
	if d.Name == "paginate" {
		a.checkPaginateDefault(d)
	}
	if d.Name == "cache" {
		a.checkCacheDirective(d)
	}
	if (d.Name == "index" || d.Name == "unique") && ctx == OnField && len(d.Args) == 1 {
		a.addError(d.Pos, "declare a composite @%[1]s on a model, use bare @%[1]s on a field / 联合声明写在模型上，字段上的 @%[1]s 不接参数", d.Name)
	}
	if d.Name == "unique" && ctx == OnModel && len(d.Args) <= 1 && len(d.IndexFields()) < 2 {
		a.addError(d.Pos, "model @unique needs at least two fields, e.g. @unique(fields: [accountId, teamId]) / 联合唯一约束至少需要两个字段，单列请在字段上写 @unique")
	}
	if d.Name == "by" {
		a.checkByArguments(d)
	}
	if d.Name == "via" {
		if root, _ := d.ViaFields(); root == "" {
			a.addError(d.Pos, "@via expects a two-field path, e.g. @via(memberships.team) / @via 需要两段关系路径，例如 @via(memberships.team)")
		}
	}
	if d.Name == "decimal" {
		if _, _, err := ParseDecimalDirectiveArguments(d.Args); err != nil {
			a.addError(d.Pos, "%v", err)
		}
	}
}

// ParseDecimalDirectiveArguments binds and validates decimal precision and scale.
// Zero precision means unconstrained. An omitted scale defaults to zero.
func ParseDecimalDirectiveArguments(args []*ast.NamedArg) (precision, scale int, err error) {
	names := [2]string{"precision", "scale"}
	var values [2]ast.Expr
	if len(args) > len(names) {
		return 0, 0, fmt.Errorf("@decimal expects at most two parameters")
	}
	for position, arg := range args {
		if arg == nil || arg.Value == nil {
			return 0, 0, fmt.Errorf("missing @decimal argument")
		}
		switch arg.Name {
		case "":
		case "precision":
			position = 0
		case "scale":
			position = 1
		default:
			return 0, 0, fmt.Errorf("unknown @decimal parameter '%s'", arg.Name)
		}
		if values[position] != nil {
			return 0, 0, fmt.Errorf("duplicate @decimal parameter '%s'", names[position])
		}
		values[position] = arg.Value
	}
	return validateDecimalDirectiveArguments(values[0], values[1])
}

func validateDecimalDirectiveArguments(precisionArg, scaleArg ast.Expr) (int, int, error) {
	if precisionArg == nil {
		if scaleArg != nil {
			return 0, 0, fmt.Errorf("@decimal scale requires precision")
		}
		return 0, 0, nil
	}
	precision, ok := decimalDirectiveInteger(precisionArg)
	if !ok || precision < 1 || precision > 1000 {
		return 0, 0, fmt.Errorf("@decimal precision must be an integer between 1 and 1000")
	}
	if scaleArg == nil {
		return precision, 0, nil
	}
	scale, ok := decimalDirectiveInteger(scaleArg)
	if !ok || scale < -1000 || scale > 1000 {
		return 0, 0, fmt.Errorf("@decimal scale must be an integer between -1000 and 1000")
	}
	return precision, scale, nil
}

func decimalDirectiveInteger(expression ast.Expr) (int, bool) {
	sign := 1
	if unary, ok := expression.(*ast.UnaryExpr); ok && unary != nil && unary.Op == "-" {
		sign = -1
		expression = unary.Value
	}
	literal, ok := expression.(*ast.Literal)
	if !ok || literal == nil || literal.Kind != token.Int {
		return 0, false
	}
	value, err := strconv.ParseUint(literal.Value, 10, 16)
	return sign * int(value), err == nil
}

func (a *Analyzer) checkByArguments(d *ast.Directive) {
	if local, _ := d.ByFields(); local == nil {
		a.addError(d.Pos, "expected exactly one field mapping in @by(localField -> targetField) / @by 只接受一个从本地字段到目标字段的映射")
	}
}

func (a *Analyzer) checkVisibleBody(d *ast.Directive) {
	if d.SingleExpression() != nil {
		return
	}
	a.addError(d.Pos, "@visible requires exactly one condition expression / @visible 必须包含一个条件表达式")
}

func (a *Analyzer) checkAuthArguments(d *ast.Directive) {
	seen := uint8(0)
	for _, arg := range d.Args {
		literal, text := arg.Value.(*ast.Literal)
		text = text && literal.Kind == token.String && literal.Value != ""
		_, identifier := arg.Value.(*ast.Ident)
		_, lambda := arg.Value.(*ast.LambdaExpr)
		valid := false
		bit := uint8(0)
		switch arg.Name {
		case "":
			valid = identifier
		case "role":
			valid = text
			bit = 1
		case "own":
			valid = text || identifier
			bit = 2
		case "subject":
			valid = identifier
			bit = 8
		case "permission":
			valid = lambda
			bit = 4
		}
		if seen&bit != 0 {
			a.addError(d.Pos, "duplicate @auth argument '%s' / @auth 参数 '%s' 不能重复声明", arg.Name, arg.Name)
		}
		seen |= bit
		if !valid {
			a.addError(d.Pos, "invalid @auth argument '%s': use role string, own parameter, permission lambda or positional role name / @auth 参数 '%s' 无效：使用角色字符串、归属参数、权限 lambda 或位置角色名", arg.Name, arg.Name)
		}
	}
}

func (a *Analyzer) checkAuthOwnership(directives []*ast.Directive, params []*ast.ParamDecl) {
	for _, directive := range directives {
		if directive.Name != "auth" {
			continue
		}
		for _, arg := range directive.Args {
			if arg.Name != "own" {
				continue
			}
			name := authOwnershipName(arg.Value)
			if name == "" {
				continue // Invalid argument forms are reported by checkAuthArguments.
			}
			valid := false
			for _, param := range params {
				if param.Name == name && param.Type != nil {
					valid = param.Type.Name == "Int" && !param.Type.IsList
					break
				}
			}
			if !valid {
				a.addError(directive.Pos, "@auth own must reference a declared scalar Int parameter: '%s' / @auth own 必须引用已声明的标量 Int 参数：'%s'", name, name)
			}
		}
	}
}

func authOwnershipName(expr ast.Expr) string {
	switch value := expr.(type) {
	case *ast.Ident:
		return value.Name
	case *ast.Literal:
		if value.Kind == token.String {
			return value.Value
		}
	}
	return ""
}

func (a *Analyzer) checkModelAuthOwnership(model *ast.ModelDecl) {
	for _, directive := range model.Directives {
		if directive.Name != "auth" {
			continue
		}
		for _, arg := range directive.Args {
			if arg.Name != "own" {
				continue
			}
			name := authOwnershipName(arg.Value)
			if name == "" {
				continue // Invalid argument forms are reported by checkAuthArguments.
			}
			field := findModelField(model, name)
			if field != nil && a.columnChecks&checkEncryptedColumns != 0 && hasModelDirective(field.Directives, "encrypt") {
				a.addError(directive.Pos, "@auth own cannot use @encrypt field '%s' / @auth own 不能使用 @encrypt 字段 '%s'", name, name)
				continue
			}
			if field == nil || field.Type == nil || field.Computed != nil || field.Type.Name != "Int" || field.Type.IsList {
				a.addError(directive.Pos, "model @auth own must reference a stored scalar Int field: '%s' / 模型 @auth own 必须引用存储的标量 Int 字段：'%s'", name, name)
			}
		}
	}
}

func (a *Analyzer) checkRateLimit(d *ast.Directive) {
	maxArg := findDirectiveArg(d.Args, "max", 0)
	maxLiteral, ok := directiveLiteral(maxArg)
	if !ok || maxLiteral.Kind != token.Int || !isPositiveInteger(maxLiteral.Value) {
		a.addError(d.Pos, "@rateLimit max must be a positive integer / @rateLimit 的 max 必须是正整数")
	}

	windowArg := findDirectiveArg(d.Args, "window", 1)
	windowLiteral, ok := directiveLiteral(windowArg)
	if !ok || windowLiteral.Kind != token.Duration || !isPositiveDuration(windowLiteral.Value) {
		a.addError(d.Pos, "@rateLimit window must be a positive duration / @rateLimit 的 window 必须是正时长")
	}
}

func (a *Analyzer) checkPaginateDefault(d *ast.Directive) {
	arg := findDirectiveArg(d.Args, "defaultPageSize", 0)
	if arg == nil {
		return
	}
	literal, ok := directiveLiteral(arg)
	if !ok || literal.Kind != token.Int || !isPositiveInteger(literal.Value) {
		a.addError(d.Pos, "@paginate defaultPageSize must be a positive integer / @paginate 的 defaultPageSize 必须是正整数")
		return
	}
	value, _ := strconv.Atoi(literal.Value)
	if value > 100 {
		a.addError(d.Pos, "@paginate defaultPageSize must be at most 100 / @paginate 的 defaultPageSize 最大为 100")
	}
}

func findDirectiveArg(args []*ast.NamedArg, name string, position int) *ast.NamedArg {
	for _, arg := range args {
		if arg.Name == name {
			return arg
		}
	}
	if position >= 0 && position < len(args) && args[position].Name == "" {
		return args[position]
	}
	return nil
}

func directiveLiteral(arg *ast.NamedArg) (*ast.Literal, bool) {
	if arg == nil {
		return nil, false
	}
	literal, ok := arg.Value.(*ast.Literal)
	return literal, ok
}

func isPositiveInteger(value string) bool {
	n, err := strconv.ParseUint(value, 10, 64)
	return err == nil && n > 0
}

func isPositiveDuration(value string) bool {
	number := strings.TrimSuffix(value, "ms")
	if number == value && len(value) > 0 {
		number = value[:len(value)-1]
	}
	return isPositiveInteger(number)
}

func (a *Analyzer) checkMaskPattern(d *ast.Directive) {
	if len(d.Args) == 0 {
		return
	}
	valid := len(d.Args) == 1
	if valid {
		literal, ok := d.Args[0].Value.(*ast.Literal)
		valid = ok && literal.Kind == token.String && literal.Value != "" && isMaskPattern(literal.Value)
	}
	if !valid {
		a.addError(d.Pos, "@mask pattern must be a non-empty string containing only '#' and '*' / @mask 模式必须是仅包含 '#' 和 '*' 的非空字符串")
	}
}

func isMaskPattern(pattern string) bool {
	for i := range len(pattern) {
		if pattern[i] != '#' && pattern[i] != '*' {
			return false
		}
	}
	return true
}

// errorUnknownDirective reports an unknown directive as a compile error with typo suggestion.
func (a *Analyzer) errorUnknownDirective(d *ast.Directive) {
	closest := findClosestString(d.Name, AllDirectiveNames())
	if closest != "" {
		a.addError(d.Pos, "unknown directive '@%s', did you mean '@%s'? / 未知指令 '@%s'，你是不是想写 '@%s'？", d.Name, closest, d.Name, closest)
	} else {
		a.addError(d.Pos, "unknown directive '@%s' / 未知指令 '@%s'", d.Name, d.Name)
	}
}

// checkDirectiveArgs validates argument count and required params.
func (a *Analyzer) checkDirectiveArgs(d *ast.Directive, def *DirectiveDef) {
	maxArgs := def.MaxArgs
	if maxArgs == 0 {
		maxArgs = len(def.Params)
	}
	if maxArgs >= 0 && len(d.Args) > maxArgs {
		a.addError(d.Pos, "@%s expects at most %d argument(s), got %d / @%s 最多接受 %d 个参数，得到 %d 个",
			d.Name, maxArgs, len(d.Args), d.Name, maxArgs, len(d.Args))
	}
	for _, p := range def.Params {
		if !p.Required {
			continue
		}
		if !hasNamedArg(d.Args, p.Name) {
			a.addError(d.Pos, "@%s requires parameter '%s' / @%s 需要参数 '%s'",
				d.Name, p.Name, d.Name, p.Name)
		}
	}
}

// hasNamedArg checks if a named argument exists in the argument list.
func hasNamedArg(args []*ast.NamedArg, name string) bool {
	for _, arg := range args {
		if arg.Name == name {
			return true
		}
	}
	return false
}

// checkDirectiveType validates type constraints for field directives.
func (a *Analyzer) checkDirectiveType(d *ast.Directive, def *DirectiveDef, fieldTypeName string) {
	if fieldTypeName == "" {
		return
	}
	if len(def.TypeConstraint) > 0 && !stringInSlice(fieldTypeName, def.TypeConstraint) {
		a.addError(d.Pos, "@%s can only be used on %s fields, got '%s' / @%s 只能用在 %s 字段上，得到 '%s'",
			d.Name, def.TypeConstraint[0], fieldTypeName,
			d.Name, def.TypeConstraint[0], fieldTypeName)
	}
}

func (a *Analyzer) checkResolvedTransform(field *ast.FieldDecl) {
	for _, directive := range field.Directives {
		if directive.Name == "transform" {
			a.checkTransformDirective(field, a.resolveTypeRef(field.Type, field.Pos))
			return
		}
	}
}

func (a *Analyzer) checkTransformDirective(field *ast.FieldDecl, fieldType *ResolvedType) {
	seen := false
	for _, directive := range field.Directives {
		if directive.Name != "transform" {
			continue
		}
		if seen {
			a.addError(directive.Pos, "duplicate @transform directive / 不允许重复 @transform 注解")
		}
		seen = true
		if directive.Body == nil || len(directive.Body.Stmts) != 1 || len(directive.Args) != 0 {
			a.addError(directive.Pos, "@transform requires exactly one expression / @transform 必须且只能包含一个表达式")
			continue
		}
		expression, ok := directive.Body.Stmts[0].(*ast.ExprStmt)
		if !ok || expression.Expr == nil {
			a.addError(directive.Pos, "@transform requires exactly one expression / @transform 必须且只能包含一个表达式")
			continue
		}
		if fieldType == nil {
			continue
		}
		valueType := *fieldType
		valueType.Nullable = false
		scope := a.scope.Child()
		scope.Define(&Symbol{Name: "it", Kind: SymVariable, Type: &valueType})
		resultType := a.checkExpr(expression.Expr, scope)
		if !sameTransformType(&valueType, resultType) {
			a.addError(directive.Pos,
				"@transform result type '%s' does not match field type '%s' / @transform 结果类型 '%s' 与字段类型 '%s' 不匹配",
				typeDisplayName(resultType), typeDisplayName(&valueType),
				typeDisplayName(resultType), typeDisplayName(&valueType))
		}
	}
}

// Type resolution returns a non-nil Unknown even for unresolved names on normal analysis paths.
// Retain the nil-result guard rather than assuming inconsistent metadata is safe.
func (a *Analyzer) checkBeforeSaveDirective(field *ast.FieldDecl) {
	for _, directive := range field.Directives {
		if directive.Name != "beforeSave" {
			continue
		}
		if directive.Body == nil || len(directive.Body.Stmts) == 0 || len(directive.Args) != 0 {
			a.addError(directive.Pos, "@beforeSave requires a non-empty conversion body / @beforeSave 必须包含非空转换正文")
			continue
		}
		fieldType := a.resolveTypeRef(field.Type, field.Pos)
		if fieldType == nil {
			continue
		}
		valueType := *fieldType
		valueType.Nullable = false
		scope := a.scope.Child()
		scope.Define(&Symbol{Name: "it", Kind: SymVariable, Type: &valueType, Mutable: true})
		for _, statement := range directive.Body.Stmts {
			expression := beforeSaveExpression(statement)
			if expression == nil {
				a.addError(directive.Pos, "@beforeSave only accepts conversion expressions or assignments to it / @beforeSave 仅允许转换表达式或对 it 赋值")
				continue
			}
			previous := len(a.errors)
			result := a.checkExpr(expression, scope)
			if len(a.errors) != previous || result == nil || result.Nullable || !sameTransformType(&valueType, result) {
				a.addError(directive.Pos, "@beforeSave result must match the field type / @beforeSave 结果必须匹配字段类型")
			}
		}
	}
}

func beforeSaveExpression(statement ast.Stmt) ast.Expr {
	switch value := statement.(type) {
	case *ast.ExprStmt:
		return value.Expr
	case *ast.AssignStmt:
		target, ok := value.Target.(*ast.Ident)
		if !ok || target.Name != "it" || value.Value == nil {
			return nil
		}
		switch value.Op {
		case "=":
			return value.Value
		case "+=", "-=", "*=", "/=", "%=":
			return &ast.BinaryExpr{Pos: value.Pos, Left: value.Target, Op: strings.TrimSuffix(value.Op, "="), Right: value.Value}
		}
	}
	return nil
}

func sameTransformType(fieldType, resultType *ResolvedType) bool {
	if fieldType == nil || resultType == nil || resultType.Kind == TypeUnknown {
		return true
	}
	return fieldType.Name == resultType.Name && fieldType.IsList == resultType.IsList && fieldType.Nullable == resultType.Nullable
}

func typeDisplayName(resolved *ResolvedType) string {
	if resolved == nil {
		return "unknown"
	}
	return formatResolvedType(resolved)
}

// stringInSlice checks if a string exists in a slice.
func stringInSlice(s string, list []string) bool {
	for _, v := range list {
		if s == v {
			return true
		}
	}
	return false
}
