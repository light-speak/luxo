package ast

import (
	"strings"

	"github.com/light-speak/luxo/pkg/token"
)

// File represents a parsed .luxo file.
type File struct {
	Name        string
	Models      []*ModelDecl
	Interfaces  []*InterfaceDecl
	Enums       []*EnumDecl
	Sealeds     []*SealedDecl
	Types       []*TypeDecl
	APIs        []*ApiDecl
	Functions   []*FnDecl
	Errors      []*ErrorDecl
	Extends     []*ExtendDecl
	Uses        []*UseDecl
	Middlewares []*MiddlewareDecl
	Events      []*EventDecl
	Listeners   []*OnDecl
	Imports     []*ImportDecl
	Globals     []*ValStmt // top-level val/var declarations
}

// ImportDecl: use http (stdlib import)
type ImportDecl struct {
	Pos    token.Position
	Module string
}

// ========== Top-level Declarations ==========

// ModelDecl: model User : Base, Searchable { ... }
type ModelDecl struct {
	Pos        token.Position
	Doc        string
	Name       string
	Parents    []string // inheritance: ["Base", "Searchable"]
	Fields     []*FieldDecl
	Scopes     []*ScopeDecl
	Directives []*Directive
}

// InterfaceDecl: interface Searchable { ... }
type InterfaceDecl struct {
	Pos     token.Position
	Doc     string
	Name    string
	Fields  []*FieldDecl
	Methods []*FnDecl
}

// EnumDecl: enum Role { USER, ADMIN }
type EnumDecl struct {
	Pos    token.Position
	Doc    string
	Name   string
	Values []string
}

// SealedDecl: sealed PayResult { Success(...), Failed(...) }
type SealedDecl struct {
	Pos      token.Position
	Doc      string
	Name     string
	Variants []*SealedVariant
}

type SealedVariant struct {
	Name   string
	Fields []*ParamDecl
}

// TypeDecl: type Page<T> { ... }
type TypeDecl struct {
	Pos        token.Position
	Doc        string
	Name       string
	TypeParams []string // generic params: <T>
	Fields     []*FieldDecl
}

// ApiDecl: api getUser(id: Int): User @auth { ... }
type ApiDecl struct {
	Pos        token.Position
	Doc        string
	Override   bool // override api ...
	Name       string
	Params     []*ParamDecl
	ReturnType *TypeRef
	Directives []*Directive
	Body       *Block // nil = auto-generate or @native
}

// FnDecl: fn encrypt(value: String): String @native
type FnDecl struct {
	Pos        token.Position
	Doc        string
	Name       string
	Params     []*ParamDecl
	ReturnType *TypeRef
	Directives []*Directive
	Body       *Block // nil = @native
}

// ErrorDecl: error NotFound(resource: String, id: Int) { code: 404, ... }
type ErrorDecl struct {
	Pos      token.Position
	Doc      string
	Name     string
	Fields   []*ParamDecl
	Code     int
	Message  string
	Internal bool
}

// ExtendDecl: extend User { posts: [Post] }
type ExtendDecl struct {
	Pos    token.Position
	Name   string
	Fields []*FieldDecl
}

// UseDecl: use common.{ Base, Searchable }
type UseDecl struct {
	Pos    token.Position
	Module string
	Names  []string
}

// MiddlewareDecl: middleware requestLogger { ... }
type MiddlewareDecl struct {
	Pos        token.Position
	Doc        string
	Name       string
	Directives []*Directive
	Body       *Block
}

// EventDecl: event UserCreated(user: User)
type EventDecl struct {
	Pos    token.Position
	Name   string
	Params []*ParamDecl
}

// OnDecl: on UserCreated { ... }
type OnDecl struct {
	Pos       token.Position
	EventName string
	Params    []string // lambda-style params: on Event { user -> ... }
	Body      *Block   // nil if @native
	Native    bool
	Broadcast bool // @broadcast — all instances receive (default: queue per module)
}

// ScopeDecl: scope published = where(status == PostStatus.PUBLISHED)
// ScopeDecl: scope recent(days: Int) = where(createdAt > now() - days.days)
type ScopeDecl struct {
	Pos    token.Position
	Name   string
	Params []*ParamDecl // optional parameters
	Expr   Expr         // where(...).orderBy(...) chain expression
}

// ========== Fields & Params ==========

// FieldDecl: name: String @varchar(100) = "default"
type FieldDecl struct {
	Pos        token.Position
	Doc        string
	Name       string
	Type       *TypeRef
	Default    Expr
	Directives []*Directive
	Computed   *ComputedField // val get @count/@sum/@avg/@min/@max
}

// ComputedField describes a response-only aggregate field.
type ComputedField struct {
	Body       *Block       // retained for parser diagnostics; aggregate fields cannot have a body
	Directives []*Directive // exactly one aggregate directive
}

// ParamDecl: id: Int = 0
type ParamDecl struct {
	Pos     token.Position
	Doc     string
	Name    string
	Type    *TypeRef
	Default Expr
	Spread  bool // ...messages: String
}

// BindingType describes the local variable, leaving the caller's element type intact.
func (p *ParamDecl) BindingType() *TypeRef {
	if !p.Spread || p.Type == nil {
		return p.Type
	}
	list := *p.Type
	list.IsList = true
	return &list
}

// TypeRef: String, String?, [Post], Page<User>, (Post, Video, Product)
type TypeRef struct {
	Pos      token.Position
	Name     string // type name, empty for tuple types
	Nullable bool   // ?
	IsList   bool   // [xxx]

	// LegacyModelChannel preserves a native resolver's Go value element ABI.
	// It is supplied by semantic analysis, not by the type syntax.
	LegacyModelChannel bool `json:"-"`

	TypeArgs []*TypeRef // generic args: Page<User>
	Tuple    []*TypeRef // polymorphic: (Post, Video, Product)
}

// Directive: @cache(policy: "preview"), @hidden, @transform { ... }
type Directive struct {
	// AuthSubject is resolved by semantic analysis, never inferred from JWT fields.
	AuthSubject string
	Pos         token.Position
	Name        string
	Args        []*NamedArg
	Body        *Block // @transform { ... }, @beforeSave { ... }
}

// IndexFields returns the fields of a model-level @index or @unique.
// Keep their source positions for diagnostics and preserve the declared order.
func (d *Directive) IndexFields() []Expr {
	if d == nil || (d.Name != "index" && d.Name != "unique") || len(d.Args) != 1 || d.Args[0] == nil || d.Args[0].Name != "fields" {
		return nil
	}
	list, _ := d.Args[0].Value.(*ListExpr)
	if list == nil {
		return nil
	}
	return list.Items
}

// IndexFieldName accepts both identifiers and literal schema field names.
func IndexFieldName(item Expr) string {
	switch value := item.(type) {
	case *Ident:
		if value != nil {
			return value.Name
		}
	case *Literal:
		if value != nil && value.Kind == token.String {
			return value.Value
		}
	}
	return ""
}

// ByFields returns the local and target identifiers in @by(local -> target).
// A missing or invalid mapping returns two nil identifiers.
func (d *Directive) ByFields() (local, target *Ident) {
	if d == nil || d.Name != "by" || d.Body != nil || len(d.Args) != 2 {
		return nil, nil
	}
	local, target = byField(d.Args[0]), byField(d.Args[1])
	if local == nil || target == nil {
		return nil, nil
	}
	return local, target
}

func byField(argument *NamedArg) *Ident {
	if argument == nil || argument.Name != "" {
		return nil
	}
	identifier, _ := argument.Value.(*Ident)
	if identifier == nil || identifier.Name == "" {
		return nil
	}
	return identifier
}

// ViaFields returns the two relation fields in @via(collection.item).
// The path is resolved at compile time, never evaluated as a business expression.
func (d *Directive) ViaFields() (collection, item string) {
	if d == nil || d.Name != "via" || d.Body != nil || len(d.Args) != 1 || d.Args[0] == nil || d.Args[0].Name != "" {
		return "", ""
	}
	leaf, ok := d.Args[0].Value.(*MemberExpr)
	if !ok || leaf == nil || leaf.SafeCall || leaf.Field == "" {
		return "", ""
	}
	root, ok := leaf.Object.(*Ident)
	if !ok || root == nil || root.Name == "" {
		return "", ""
	}
	return root.Name, leaf.Field
}

// SingleExpression returns an unambiguous positional or expression-body value.
func (d *Directive) SingleExpression() Expr {
	if d == nil {
		return nil
	}
	if d.Body == nil {
		if len(d.Args) == 1 && d.Args[0] != nil && d.Args[0].Name == "" {
			return d.Args[0].Value
		}
		return nil
	}
	if len(d.Args) != 0 || len(d.Body.Stmts) != 1 {
		return nil
	}
	if statement, ok := d.Body.Stmts[0].(*ExprStmt); ok {
		return statement.Expr
	}
	return nil
}

// ========== Expressions ==========

type Expr interface {
	exprNode()
	GetPos() token.Position
	GetTypeTag() string
	SetTypeTag(string)
	IsNullable() bool
	SetNullable(bool)
	IsListType() bool
	SetListType(bool)
	IsModelType() bool
	SetModelType(bool)
	IsQueryBuilderType() bool
	SetQueryBuilderTypeMetadata(name string, nullable, list bool)
	IsEnumType() bool
	SetEnumType(bool)
	SetTypeMetadata(name string, nullable, list, model, enum bool)
}

// TypeTagged provides type tag storage for all Expr nodes via embedding.
// Semantic analyzer writes the tag; codegen reads it. O(1) access, zero allocation.
type TypeTagged struct {
	TypeTag             string
	NullableTag         bool
	ListTypeTag         bool
	ModelTypeTag        bool
	EnumTypeTag         bool
	NarrowedTag         bool // Identifier read narrowed from a nullable lexical binding.
	ResultValueNullable bool // Result<T> payload nullability before '?' lifts a nullable call.
	NoAwaitResult       bool // An intrinsic Void await, distinct from a business type named Void.
	QueryBuilderTypeTag bool // ModelTypeTag also includes builders whose nominal names can match models.
}

func (t *TypeTagged) GetTypeTag() string  { return t.TypeTag }
func (t *TypeTagged) SetTypeTag(s string) { t.TypeTag = s }
func (t *TypeTagged) IsNullable() bool    { return t.NullableTag }
func (t *TypeTagged) SetNullable(v bool)  { t.NullableTag = v }
func (t *TypeTagged) IsListType() bool    { return t.ListTypeTag }
func (t *TypeTagged) SetListType(v bool)  { t.ListTypeTag = v }
func (t *TypeTagged) IsModelType() bool   { return t.ModelTypeTag }
func (t *TypeTagged) SetModelType(v bool) { t.ModelTypeTag = v }
func (t *TypeTagged) IsEnumType() bool    { return t.EnumTypeTag }
func (t *TypeTagged) SetEnumType(v bool)  { t.EnumTypeTag = v }

func (t *TypeTagged) IsQueryBuilderType() bool { return t.QueryBuilderTypeTag }

func (t *TypeTagged) SetQueryBuilderTypeMetadata(name string, nullable, list bool) {
	t.SetTypeMetadata(name, nullable, list, true, false)
	t.QueryBuilderTypeTag = true
}

// SetTypeMetadata stores the inferred type while preserving flow-specific tags.
func (t *TypeTagged) SetTypeMetadata(name string, nullable, list, model, enum bool) {
	t.TypeTag = name
	t.NullableTag = nullable
	t.ListTypeTag = list
	t.ModelTypeTag = model
	t.EnumTypeTag = enum
	t.QueryBuilderTypeTag = false
}

// QueryBuilderTypeSuffix is appended to the underlying model name.
const QueryBuilderTypeSuffix = "QueryBuilder"

// QueryReceiverModelName returns the model name of a typed model or query builder receiver.
func QueryReceiverModelName(receiver Expr) string {
	if receiver == nil || !receiver.IsModelType() || receiver.IsListType() {
		return ""
	}
	name := receiver.GetTypeTag()
	if receiver.IsQueryBuilderType() {
		name, ok := strings.CutSuffix(name, QueryBuilderTypeSuffix)
		if !ok {
			return ""
		}
		return name
	}
	return name
}

// Literal: 42, 3.14, "hello", true, false, null, 7d
type Literal struct {
	TypeTagged
	Pos   token.Position
	Kind  token.Type // Int, Float, String, Duration, True, False, Null
	Value string
}

// Ident: user, currentUser, Role.ADMIN
type Ident struct {
	TypeTagged
	Pos  token.Position
	Name string
}

// MemberExpr: user.name, user?.address?.city
type MemberExpr struct {
	TypeTagged
	Pos               token.Position
	Object            Expr
	Field             string
	SafeCall          bool // ?.
	ValueNullable     bool // Declared result before safe access lifts it to nullable.
	EnumConstant      bool // Semantic analysis resolved an enum declaration member.
	SealedConstructor bool // Semantic analysis resolved a sealed declaration variant constructor.
	DeclaredField     bool // An instance field takes precedence over a builtin property.
}

// CallExpr: find(User, id: 1), encrypt(password)
type CallExpr struct {
	TypeTagged
	Pos              token.Position
	Func             Expr
	TypeArgs         []*TypeRef // Explicit constructor arguments; nil means none were written.
	ConstructorType  *TypeRef   // Semantically checked concrete constructor; never set by the parser.
	Args             []*NamedArg
	Group            *GroupProjection // Set only after semantic validation of a grouped query.
	ErrorConstructor *ErrorDecl       // Declaration used to validate and lower typed error arguments.
}

// GroupProjection is a backend-independent, statically checked query result.
type GroupProjection struct {
	Input   Expr
	Model   string
	Result  string
	Keys    []string
	Columns []GroupColumn
	Having  []*GroupCondition
}

// GroupCondition is a checked comparison or Boolean composition for HAVING.
// Value is row-independent; columns and operators are never supplied by clients.
type GroupCondition struct {
	Operator string
	Column   GroupColumn
	Value    Expr
	Left     *GroupCondition
	Right    *GroupCondition
}

// GroupColumn maps a result field to a grouping key or a supported aggregate.
type GroupColumn struct {
	Field     string
	Source    string
	Aggregate string // Empty for a grouping key; count has no source column.
	Type      string
	Nullable  bool
}

// NamedArg: name: value or positional value
type NamedArg struct {
	Name         string // empty = positional
	Value        Expr
	ExpectedType *TypeRef // analyzed destination type, distinct from the value type
}

// BinaryExpr: a + b, a == b, a && b, a in 1..10
type BinaryExpr struct {
	TypeTagged
	Pos   token.Position
	Left  Expr
	Op    string
	Right Expr
}

// UnaryExpr: !a, -b
type UnaryExpr struct {
	TypeTagged
	Pos   token.Position
	Op    string
	Value Expr
}

// ElvisExpr: expr ?: fallback
type ElvisExpr struct {
	TypeTagged
	Pos   token.Position
	Left  Expr
	Right Expr
}

// WhenExpr: when(x) { in 90..100 -> "A", else -> "D" }
type WhenExpr struct {
	TypeTagged
	Pos      token.Position
	Subject  Expr // when(x), nil for when { }
	Branches []*WhenBranch
	Else     Expr
}

type WhenBranch struct {
	Condition Expr
	IsType    string // is User, is Post
	Body      Expr
}

// LambdaExpr: { it.name } or { x -> x.name } or { a, b -> a + b }
type LambdaExpr struct {
	TypeTagged
	Pos    token.Position
	Params []string // named params: { x -> ... }, nil = use implicit 'it'
	Body   *Block
}

// SingleExpression returns a query lambda's expression and row binding.
// Executable statements and multiple bindings are not a single SQL expression.
func (e *LambdaExpr) SingleExpression() (Expr, string) {
	if e == nil || e.Body == nil || len(e.Body.Stmts) != 1 || len(e.Params) > 1 {
		return nil, ""
	}
	statement, ok := e.Body.Stmts[0].(*ExprStmt)
	if !ok || statement.Expr == nil {
		return nil, ""
	}
	parameter := "it"
	if len(e.Params) == 1 {
		parameter = e.Params[0]
	}
	return statement.Expr, parameter
}

// ListExpr: [1, 2, 3]
type ListExpr struct {
	TypeTagged
	Pos   token.Position
	Items []Expr
}

// ObjectExpr: { name: "lin", age: 18 } or TypeName { name: "lin", age: 18 }
type ObjectExpr struct {
	TypeTagged
	Pos      token.Position
	TypeName string // set when constructed with TypeName { ... }, e.g. AuthPayload { ... }
	Fields   []*NamedArg
}

// TemplateString: "hello ${user.name}, age ${user.age}"
type TemplateString struct {
	TypeTagged
	Pos   token.Position
	Parts []Expr // alternating StringLiteral and expressions
}

// RangeExpr: 1..10
type RangeExpr struct {
	TypeTagged
	Pos   token.Position
	Start Expr
	End   Expr
}

// TransactionExpr: transaction { ... }
type TransactionExpr struct {
	TypeTagged
	Pos  token.Position
	Body *Block
}

// YieldExpr: yield expr
type YieldExpr struct {
	TypeTagged
	Pos   token.Position
	Value Expr
}

// AsyncExpr: async { ... }
type AsyncExpr struct {
	TypeTagged
	Pos  token.Position
	Body *Block
}

// AwaitExpr: await { ... }
type AwaitExpr struct {
	TypeTagged
	Pos  token.Position
	Body *Block
}

// ========== Statements ==========

type Stmt interface {
	stmtNode()
	GetPos() token.Position
}

// ValStmt: val x = expr (immutable), var x = expr (mutable)
type ValStmt struct {
	Pos     token.Position
	NamePos token.Position // position of the variable name identifier
	Name    string         // single name: val x = ...
	Names   []string       // destructure: val (a, b, c) = ...
	Type    *TypeRef       // optional, usually inferred
	Value   Expr
	Mutable bool // true for var, false for val
}

// IfStmt: if condition { ... } — single branch only, use when for multi-branch
type IfStmt struct {
	Pos       token.Position
	Condition Expr
	Then      *Block
}

// ForStmt: for item in collection { ... }
type ForStmt struct {
	TypeTagged
	Pos        token.Position
	VarName    string
	Collection Expr
	Body       *Block
}

// ReturnStmt: return expr
type ReturnStmt struct {
	Pos   token.Position
	Value Expr
}

// ThrowStmt: throw error.not_found
type ThrowStmt struct {
	Pos   token.Position
	Error Expr
}

// EmitStmt: emit UserCreated(user: currentUser)
type EmitStmt struct {
	Pos       token.Position
	EventName string
	Args      []*NamedArg
}

// AssignStmt: x = 2, x += 1
type AssignStmt struct {
	Pos    token.Position
	Target Expr   // variable being assigned
	Op     string // "=", "+=", "-=", "*=", "/=", "%="
	Value  Expr
	Atomic bool // set by semantic analysis: field += n on model → SQL SET field = field + n
}

// BreakStmt: break
type BreakStmt struct {
	Pos token.Position
}

// ContinueStmt: continue
type ContinueStmt struct {
	Pos token.Position
}

// ExprStmt: expression used as statement (function call, assignment, etc.)
type ExprStmt struct {
	Pos  token.Position
	Expr Expr
}

// Block: a sequence of statements
type Block struct {
	Pos    token.Position
	EndPos token.Position // position of closing }
	Stmts  []Stmt
}

// ========== Interface implementations ==========

func (n *Literal) exprNode()         {}
func (n *Ident) exprNode()           {}
func (n *MemberExpr) exprNode()      {}
func (n *CallExpr) exprNode()        {}
func (n *BinaryExpr) exprNode()      {}
func (n *UnaryExpr) exprNode()       {}
func (n *ElvisExpr) exprNode()       {}
func (n *WhenExpr) exprNode()        {}
func (n *LambdaExpr) exprNode()      {}
func (n *ListExpr) exprNode()        {}
func (n *ObjectExpr) exprNode()      {}
func (n *TemplateString) exprNode()  {}
func (n *RangeExpr) exprNode()       {}
func (n *TransactionExpr) exprNode() {}
func (n *YieldExpr) exprNode()       {}
func (n *AsyncExpr) exprNode()       {}
func (n *AwaitExpr) exprNode()       {}
func (n *ForStmt) exprNode()         {} // for can be used as expression

func (n *ValStmt) stmtNode()      {}
func (n *IfStmt) stmtNode()       {}
func (n *ForStmt) stmtNode()      {}
func (n *ReturnStmt) stmtNode()   {}
func (n *ThrowStmt) stmtNode()    {}
func (n *EmitStmt) stmtNode()     {}
func (n *AssignStmt) stmtNode()   {}
func (n *BreakStmt) stmtNode()    {}
func (n *ContinueStmt) stmtNode() {}
func (n *ExprStmt) stmtNode()     {}
func (n *OnDecl) stmtNode()       {}

func (n *Literal) GetPos() token.Position         { return n.Pos }
func (n *Ident) GetPos() token.Position           { return n.Pos }
func (n *MemberExpr) GetPos() token.Position      { return n.Pos }
func (n *CallExpr) GetPos() token.Position        { return n.Pos }
func (n *BinaryExpr) GetPos() token.Position      { return n.Pos }
func (n *UnaryExpr) GetPos() token.Position       { return n.Pos }
func (n *ElvisExpr) GetPos() token.Position       { return n.Pos }
func (n *WhenExpr) GetPos() token.Position        { return n.Pos }
func (n *LambdaExpr) GetPos() token.Position      { return n.Pos }
func (n *ListExpr) GetPos() token.Position        { return n.Pos }
func (n *ObjectExpr) GetPos() token.Position      { return n.Pos }
func (n *TemplateString) GetPos() token.Position  { return n.Pos }
func (n *RangeExpr) GetPos() token.Position       { return n.Pos }
func (n *TransactionExpr) GetPos() token.Position { return n.Pos }
func (n *YieldExpr) GetPos() token.Position       { return n.Pos }
func (n *AsyncExpr) GetPos() token.Position       { return n.Pos }
func (n *AwaitExpr) GetPos() token.Position       { return n.Pos }

func (n *ValStmt) GetPos() token.Position      { return n.Pos }
func (n *IfStmt) GetPos() token.Position       { return n.Pos }
func (n *ForStmt) GetPos() token.Position      { return n.Pos }
func (n *ReturnStmt) GetPos() token.Position   { return n.Pos }
func (n *ThrowStmt) GetPos() token.Position    { return n.Pos }
func (n *EmitStmt) GetPos() token.Position     { return n.Pos }
func (n *AssignStmt) GetPos() token.Position   { return n.Pos }
func (n *BreakStmt) GetPos() token.Position    { return n.Pos }
func (n *ContinueStmt) GetPos() token.Position { return n.Pos }
func (n *ExprStmt) GetPos() token.Position     { return n.Pos }
func (n *EventDecl) GetPos() token.Position    { return n.Pos }
func (n *OnDecl) GetPos() token.Position       { return n.Pos }

// WalkExprs calls fn for every Expr node in the block (recursive).
func WalkExprs(block *Block, fn func(Expr)) {
	Walk(block, Visitor{Expr: fn})
}

// WalkExpr visits an expression and its descendants without a temporary block.
func WalkExpr(expression Expr, fn func(Expr)) {
	Visitor{Expr: fn}.WalkExpr(expression)
}

// Visitor observes statements and expressions before their children.
// Either callback may be nil. Traversal does not modify the tree.
type Visitor struct {
	Stmt               func(Stmt)
	Expr               func(Expr)
	skipForExpressions bool
}

// WalkExpr visits an expression and the statements in any nested blocks.
func (visitor Visitor) WalkExpr(expression Expr) {
	visitor.walkExpr(expression)
}

// WalkYields visits yields owned by the enclosing for expression.
// Ordinary for statements do not introduce a new yield scope.
func WalkYields(block *Block, fn func(*YieldExpr)) {
	Walk(block, yieldVisitor(fn))
}

// WalkExpressionYields excludes nested for expressions from yield ownership.
func WalkExpressionYields(expression Expr, fn func(*YieldExpr)) {
	yieldVisitor(fn).walkExpr(expression)
}

func yieldVisitor(fn func(*YieldExpr)) Visitor {
	return Visitor{skipForExpressions: true, Expr: func(expr Expr) {
		if value, ok := expr.(*YieldExpr); ok {
			fn(value)
		}
	}}
}

// Walk traverses all statements and expressions in a block, including closures.
func Walk(block *Block, visitor Visitor) {
	if block == nil {
		return
	}
	for _, stmt := range block.Stmts {
		visitor.walkStmt(stmt)
	}
}

func (v Visitor) walkStmt(stmt Stmt) {
	if stmt == nil {
		return
	}
	if v.Stmt != nil {
		v.Stmt(stmt)
	}
	switch s := stmt.(type) {
	case *ValStmt:
		v.walkExpr(s.Value)
	case *AssignStmt:
		v.walkExpr(s.Target)
		v.walkExpr(s.Value)
	case *ReturnStmt:
		v.walkExpr(s.Value)
	case *ThrowStmt:
		v.walkExpr(s.Error)
	case *ExprStmt:
		v.walkExpr(s.Expr)
	case *IfStmt:
		v.walkExpr(s.Condition)
		Walk(s.Then, v)
	case *ForStmt:
		v.walkExpr(s.Collection)
		Walk(s.Body, v)
	case *EmitStmt:
		for _, a := range s.Args {
			v.walkExpr(a.Value)
		}
	}
}

func (visitor Visitor) walkExpr(e Expr) {
	if e == nil {
		return
	}
	if visitor.Expr != nil {
		visitor.Expr(e)
	}
	switch v := e.(type) {
	case *MemberExpr:
		visitor.walkExpr(v.Object)
	case *CallExpr:
		visitor.walkExpr(v.Func)
		for _, a := range v.Args {
			visitor.walkExpr(a.Value)
		}
	case *BinaryExpr:
		visitor.walkExpr(v.Left)
		visitor.walkExpr(v.Right)
	case *UnaryExpr:
		visitor.walkExpr(v.Value)
	case *ElvisExpr:
		visitor.walkExpr(v.Left)
		visitor.walkExpr(v.Right)
	case *LambdaExpr:
		Walk(v.Body, visitor)
	case *ListExpr:
		for _, item := range v.Items {
			visitor.walkExpr(item)
		}
	case *ObjectExpr:
		visitor.walkObjectFields(v.Fields)
	case *WhenExpr:
		visitor.walkExpr(v.Subject)
		for _, b := range v.Branches {
			visitor.walkExpr(b.Condition)
			visitor.walkExpr(b.Body)
		}
		visitor.walkExpr(v.Else)
	case *TemplateString:
		for _, p := range v.Parts {
			visitor.walkExpr(p)
		}
	case *RangeExpr:
		visitor.walkExpr(v.Start)
		visitor.walkExpr(v.End)
	case *TransactionExpr:
		Walk(v.Body, visitor)
	case *YieldExpr:
		visitor.walkExpr(v.Value)
	case *AsyncExpr:
		Walk(v.Body, visitor)
	case *AwaitExpr:
		Walk(v.Body, visitor)
	case *ForStmt:
		visitor.walkForExpression(v)
	}
}

func (visitor Visitor) walkObjectFields(fields []*NamedArg) {
	for _, field := range fields {
		if field != nil {
			visitor.walkExpr(field.Value)
		}
	}
}

func (visitor Visitor) walkForExpression(loop *ForStmt) {
	if !visitor.skipForExpressions {
		visitor.walkStmt(loop)
	}
}
